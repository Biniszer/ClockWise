use std::collections::BTreeMap;
use std::io::Write;
use std::sync::Arc;
use std::time::Duration;

use engine::{Calculation, DateRange, EmploymentId, PersonId};
use jiff::ToSpan;
use jiff::civil;
use jiff_sqlx::ToSqlx;
use object_store::ObjectStore;
use object_store::aws::{AmazonS3, AmazonS3Builder};
use object_store::buffered::BufWriter;
use object_store::path::Path;
use object_store::signer::Signer;
use prost::Message;
use rayon::ThreadPool;
use rayon::prelude::*;
use sqlx::PgPool;
use tokio::io::AsyncWriteExt;
use uuid::Uuid;

use crate::proto::clockwise::common::v1::Date;
use crate::proto::clockwise::reports::v1::ReportRequest;
use crate::proto::clockwise::worktime::v1::{
    DayMeasures, EmploymentResult, Issue, PeriodMeasures, ReportState,
};
use crate::report_requests::{self, Shape};
use crate::{LoadError, Loaded};

pub const MAX_ATTEMPTS: i32 = 3;
pub const BATCH: usize = 1_000;
const ZSTD_THREADS: u32 = 4;
pub const URL_VALIDITY: Duration = Duration::from_secs(24 * 60 * 60);

#[derive(Debug, Clone)]
pub struct Job {
    pub id: Uuid,
    pub persons: Vec<PersonId>,
    pub range: DateRange,
    pub attempts: i32,
    pub request: Option<Vec<u8>>,
}

#[derive(Debug, thiserror::Error)]
pub enum ReportError {
    #[error(transparent)]
    Db(#[from] sqlx::Error),
    #[error(transparent)]
    Load(#[from] LoadError),
    #[error(transparent)]
    Store(#[from] object_store::Error),
    #[error(transparent)]
    Io(#[from] std::io::Error),
    #[error("calculation task: {0}")]
    Task(String),
    #[error("report request: {0}")]
    Request(String),
}

pub fn store(bucket: &str) -> Result<AmazonS3, object_store::Error> {
    AmazonS3Builder::from_env().with_bucket_name(bucket).build()
}

pub const JOBS_CHANNEL: &str = "report_jobs";

pub async fn listen(pool: &PgPool) -> sqlx::Result<sqlx::postgres::PgListener> {
    let mut jobs = sqlx::postgres::PgListener::connect_with(pool).await?;
    jobs.listen(JOBS_CHANNEL).await?;
    Ok(jobs)
}

pub async fn enqueue(
    pool: &PgPool,
    id: Uuid,
    persons: &[PersonId],
    range: DateRange,
) -> sqlx::Result<bool> {
    let ids: Vec<Uuid> = persons.iter().map(|p| p.0).collect();
    let inserted = sqlx::query!(
        "INSERT INTO report_jobs (id, persons, range) VALUES ($1, $2, daterange($3, $4, '[]'))
         ON CONFLICT (id) DO NOTHING",
        id,
        &ids,
        range.start.to_sqlx() as _,
        range.end.to_sqlx() as _,
    )
    .execute(pool)
    .await?
    .rows_affected();
    if inserted == 1 {
        sqlx::query("SELECT pg_notify($1, '')")
            .bind(JOBS_CHANNEL)
            .execute(pool)
            .await?;
    }
    Ok(inserted == 1)
}

pub async fn requeue_stale(pool: &PgPool, older_than: Duration) -> sqlx::Result<u64> {
    Ok(sqlx::query!(
        "UPDATE report_jobs
         SET status = CASE WHEN attempts >= $2 THEN 'failed' ELSE 'queued' END,
             error = CASE WHEN attempts >= $2 THEN 'the worker stopped before finishing' ELSE error END,
             finished_at = CASE WHEN attempts >= $2 THEN now() END
         WHERE status = 'running' AND started_at < now() - make_interval(secs => $1)",
        older_than.as_secs_f64(),
        MAX_ATTEMPTS,
    )
    .execute(pool)
    .await?
    .rows_affected())
}

pub async fn claim(pool: &PgPool) -> sqlx::Result<Option<Job>> {
    let row = sqlx::query!(
        r#"UPDATE report_jobs SET status = 'running', attempts = attempts + 1, started_at = now()
           WHERE id = (
               SELECT id FROM report_jobs WHERE status = 'queued'
               ORDER BY created_at FOR UPDATE SKIP LOCKED LIMIT 1
           )
           RETURNING id, persons, attempts, request,
                     COALESCE(lower(range), DATE 'epoch') AS "start!: jiff_sqlx::Date",
                     COALESCE(upper(range), DATE 'epoch' + 1) AS "end_exclusive!: jiff_sqlx::Date""#
    )
    .fetch_optional(pool)
    .await?;
    Ok(row.map(|r| Job {
        id: r.id,
        persons: r.persons.into_iter().map(PersonId).collect(),
        range: DateRange {
            start: r.start.to_jiff(),
            end: r.end_exclusive.to_jiff().saturating_sub(1.day()),
        },
        attempts: r.attempts,
        request: r.request,
    }))
}

pub async fn finish(pool: &PgPool, job: &Job, url: &str, rows: i64) -> sqlx::Result<()> {
    let mut tx = pool.begin().await?;
    sqlx::query!(
        "UPDATE report_jobs SET status = 'done', result_url = $2, error = NULL, finished_at = now()
         WHERE id = $1",
        job.id,
        url
    )
    .execute(&mut *tx)
    .await?;
    if job.request.is_some() {
        let path = object_path(job.id).to_string();
        infra::events::enqueue(
            &mut tx,
            &report_requests::outcome(job.id, ReportState::Done, &path, rows, ""),
        )
        .await?;
    }
    tx.commit().await
}

pub async fn fail(pool: &PgPool, job: &Job, error: &str) -> sqlx::Result<()> {
    let mut tx = pool.begin().await?;
    let status = sqlx::query_scalar!(
        "UPDATE report_jobs
         SET status = CASE WHEN attempts >= $3 THEN 'failed' ELSE 'queued' END,
             error = $2,
             finished_at = CASE WHEN attempts >= $3 THEN now() END
         WHERE id = $1
         RETURNING status",
        job.id,
        error,
        MAX_ATTEMPTS,
    )
    .fetch_one(&mut *tx)
    .await?;
    if status == "failed" && job.request.is_some() {
        infra::events::enqueue(
            &mut tx,
            &report_requests::outcome(job.id, ReportState::Failed, "", 0, error),
        )
        .await?;
    }
    tx.commit().await
}

pub fn object_path(job: Uuid) -> Path {
    Path::from(format!("report-results/{job}.pb.zst"))
}

pub async fn process_next(
    pool: &PgPool,
    store: &Arc<AmazonS3>,
    threads: &Arc<ThreadPool>,
) -> sqlx::Result<Option<Uuid>> {
    let Some(job) = claim(pool).await? else {
        return Ok(None);
    };
    match shaped(pool, store, threads, &job).await {
        Ok((url, rows)) => finish(pool, &job, &url, rows).await?,
        Err(e) => {
            tracing::error!(job = %job.id, error = %e, "report failed");
            fail(pool, &job, &e.to_string()).await?;
        }
    }
    Ok(Some(job.id))
}

async fn shaped(
    pool: &PgPool,
    store: &Arc<AmazonS3>,
    threads: &Arc<ThreadPool>,
    job: &Job,
) -> Result<(String, i64), ReportError> {
    let Some(raw) = &job.request else {
        return run(pool, store, threads, job, BATCH, None).await;
    };
    let request =
        ReportRequest::decode(raw.as_slice()).map_err(|e| ReportError::Request(e.to_string()))?;
    let today = crate::access::today();
    let prepared = report_requests::prepare(pool, store.as_ref(), &request, today).await?;
    let job = Job {
        persons: prepared.persons,
        range: prepared.range,
        ..job.clone()
    };
    run(pool, store, threads, &job, BATCH, Some(&prepared.shape)).await
}

pub async fn run(
    pool: &PgPool,
    store: &Arc<AmazonS3>,
    threads: &Arc<ThreadPool>,
    job: &Job,
    batch: usize,
    shape: Option<&Shape>,
) -> Result<(String, i64), ReportError> {
    let shape = shape.cloned().map(Arc::new);
    let mut rows: u64 = 0;
    let path = object_path(job.id);
    let object: Arc<dyn ObjectStore> = store.clone();
    let mut writer = BufWriter::new(object, path.clone());
    let mut encoder = zstd::Encoder::new(Vec::new(), 3)?;
    encoder.multithread(ZSTD_THREADS)?;
    let range = job.range;
    let batches: Vec<Vec<PersonId>> = job
        .persons
        .chunks(batch.max(1))
        .map(<[_]>::to_vec)
        .collect();
    let load = |batch: Vec<PersonId>| {
        let pool = pool.clone();
        tokio::spawn(async move {
            let loaded = crate::load(&pool, &batch, range).await?;
            let frozen = frozen_results(&pool, &batch, range).await?;
            Ok::<_, LoadError>((loaded, frozen))
        })
    };
    let ahead = (pool.options().get_max_connections() as usize)
        .saturating_sub(1)
        .max(1);
    let mut pending = batches.into_iter();
    let mut loading: std::collections::VecDeque<_> =
        pending.by_ref().take(ahead).map(load).collect();
    let mut compressing: Compressed =
        tokio::task::spawn_blocking(move || Ok((encoder, Vec::new())));
    while let Some(next) = loading.pop_front() {
        let loaded = next.await.map_err(|e| ReportError::Task(e.to_string()))??;
        loading.extend(pending.next().map(load));
        let threads = threads.clone();
        let batch_shape = shape.clone();
        let (loaded, messages, counted) = tokio::task::spawn_blocking(move || {
            let (messages, counted) = encode_batch(
                &threads,
                &loaded.0,
                &loaded.1,
                range,
                batch_shape.as_deref(),
            );
            (loaded, messages, counted)
        })
        .await
        .map_err(|e| ReportError::Task(e.to_string()))?;
        rows += counted;
        let encoder = write_compressed(&mut writer, compressing).await?;
        compressing = tokio::task::spawn_blocking(move || {
            drop(loaded);
            compress(encoder, &messages)
        });
    }
    let encoder = write_compressed(&mut writer, compressing).await?;
    writer.write_all(&encoder.finish()?).await?;
    writer.shutdown().await?;
    let url = store
        .signed_url(axum::http::Method::GET, &path, URL_VALIDITY)
        .await?;
    Ok((url.to_string(), i64::try_from(rows).unwrap_or(i64::MAX)))
}

type Encoder = zstd::Encoder<'static, Vec<u8>>;

type Compressed = tokio::task::JoinHandle<std::io::Result<(Encoder, Vec<u8>)>>;

async fn write_compressed(
    writer: &mut BufWriter,
    compressed: Compressed,
) -> Result<Encoder, ReportError> {
    let (encoder, bytes) = compressed
        .await
        .map_err(|e| ReportError::Task(e.to_string()))??;
    writer.write_all(&bytes).await?;
    Ok(encoder)
}

fn compress(mut encoder: Encoder, messages: &[Vec<u8>]) -> std::io::Result<(Encoder, Vec<u8>)> {
    for m in messages {
        encoder.write_all(m)?;
    }
    encoder.flush()?;
    let bytes = std::mem::take(encoder.get_mut());
    Ok((encoder, bytes))
}

fn encode_batch(
    threads: &ThreadPool,
    loaded: &[Loaded],
    frozen: &Frozen,
    range: DateRange,
    shape: Option<&Shape>,
) -> (Vec<Vec<u8>>, u64) {
    let encoded: Vec<(Vec<u8>, u64)> = threads.install(|| {
        loaded
            .par_iter()
            .map(|l| {
                let mut buf = Vec::new();
                let mut rows = 0;
                for mut message in person_results(
                    l,
                    frozen.get(&l.person.0).map_or(&[][..], Vec::as_slice),
                    range,
                ) {
                    rows += match shape {
                        Some(s) => s.apply(&mut message),
                        None => u64::try_from(message.days.len() + message.periods.len())
                            .unwrap_or(u64::MAX),
                    };
                    message
                        .encode_length_delimited(&mut buf)
                        .unwrap_or_default();
                }
                (buf, rows)
            })
            .collect()
    });
    let rows = encoded.iter().map(|(_, r)| r).sum();
    (encoded.into_iter().map(|(b, _)| b).collect(), rows)
}

pub fn to_proto(person: PersonId, calculation: &Calculation) -> Vec<EmploymentResult> {
    let mut by_employment: BTreeMap<EmploymentId, EmploymentResult> = BTreeMap::new();
    for day in &calculation.days {
        entry(&mut by_employment, person, day.employment)
            .days
            .push(DayMeasures {
                date: Some(date(day.date)),
                measures: measures(&day.measures),
                values: Default::default(),
            });
    }
    for period in &calculation.periods {
        entry(&mut by_employment, person, period.employment)
            .periods
            .push(PeriodMeasures {
                start: Some(date(period.period.start)),
                end: Some(date(period.period.end)),
                partial: period.partial,
                measures: measures(&period.measures),
                values: Default::default(),
            });
    }
    for issue in calculation
        .issues
        .iter()
        .filter_map(|i| i.employment.map(|e| (e, i)))
    {
        let (e, issue) = issue;
        entry(&mut by_employment, person, e)
            .issues
            .push(proto_issue(issue));
    }
    let person_wide: Vec<Issue> = calculation
        .issues
        .iter()
        .filter(|i| i.employment.is_none())
        .map(proto_issue)
        .collect();
    by_employment
        .into_values()
        .map(|mut r| {
            r.issues.extend(person_wide.iter().cloned());
            r
        })
        .collect()
}

fn entry(
    map: &mut BTreeMap<EmploymentId, EmploymentResult>,
    person: PersonId,
    e: EmploymentId,
) -> &mut EmploymentResult {
    map.entry(e).or_insert_with(|| EmploymentResult {
        employment_id: e.0.to_string(),
        person_id: person.0.to_string(),
        ..EmploymentResult::default()
    })
}

fn proto_issue(issue: &engine::Issue) -> Issue {
    let code = serde_json::to_value(&issue.kind)
        .ok()
        .and_then(|v| v.get("code").and_then(|c| c.as_str()).map(str::to_owned))
        .unwrap_or_default();
    Issue {
        code,
        date: Some(date(issue.date)),
        blocks_closing: issue.blocks_closing,
    }
}

fn measures(m: &engine::Measures) -> std::collections::HashMap<String, i64> {
    m.0.iter()
        .map(|(k, v)| (k.code().to_owned(), v.0))
        .collect()
}

fn date(d: civil::Date) -> Date {
    Date {
        year: i32::from(d.year()),
        month: i32::from(d.month()),
        day: i32::from(d.day()),
    }
}

pub struct FrozenPeriod {
    pub employment: Uuid,
    pub start: civil::Date,
    pub end: civil::Date,
    pub carried: i64,
    pub result: EmploymentResult,
}

pub type Frozen = std::collections::HashMap<Uuid, Vec<FrozenPeriod>>;

pub async fn frozen_results(
    pool: &PgPool,
    persons: &[PersonId],
    range: DateRange,
) -> Result<Frozen, LoadError> {
    let ids: Vec<Uuid> = persons.iter().map(|p| p.0).collect();
    let rows = sqlx::query!(
        r#"SELECT employment_id, person_id, period_start AS "period_start: jiff_sqlx::Date",
                  period_end AS "period_end: jiff_sqlx::Date", result, bank_balance, bank_payout
           FROM closings
           WHERE person_id = ANY($1) AND state <> 'reopened' AND period_end >= $2 AND period_start <= $3
           ORDER BY period_start"#,
        &ids,
        range.start.to_sqlx() as _,
        range.end.to_sqlx() as _,
    )
    .fetch_all(pool)
    .await?;
    let mut out = Frozen::new();
    for r in rows {
        let raw =
            zstd::decode_all(r.result.as_slice()).map_err(|e| LoadError::Data(e.to_string()))?;
        let result =
            EmploymentResult::decode(raw.as_slice()).map_err(|e| LoadError::Data(e.to_string()))?;
        out.entry(r.person_id).or_default().push(FrozenPeriod {
            employment: r.employment_id,
            start: r.period_start.to_jiff(),
            end: r.period_end.to_jiff(),
            carried: r.bank_balance - r.bank_payout,
            result,
        });
    }
    Ok(out)
}

fn civil_of(d: Option<&Date>) -> Option<civil::Date> {
    let d = d?;
    civil::Date::new(
        i16::try_from(d.year).ok()?,
        i8::try_from(d.month).ok()?,
        i8::try_from(d.day).ok()?,
    )
    .ok()
}

pub fn person_results(
    l: &Loaded,
    frozen: &[FrozenPeriod],
    range: DateRange,
) -> Vec<EmploymentResult> {
    if frozen.is_empty() {
        return to_proto(l.person, &l.calculate(range, None));
    }
    let covered = |e: EmploymentId, day: civil::Date| {
        frozen
            .iter()
            .any(|f| f.employment == e.0 && f.start <= day && day <= f.end)
    };
    let mut start = range.start;
    while start <= range.end
        && !l.input.employments.is_empty()
        && l.input.employments.iter().all(|e| covered(e.id, start))
    {
        let next = frozen
            .iter()
            .filter(|f| f.start <= start && start <= f.end)
            .map(|f| f.end)
            .min()
            .unwrap_or(start);
        start = next.saturating_add(1.day());
    }
    let mut by_employment: BTreeMap<String, EmploymentResult> = BTreeMap::new();
    if start <= range.end {
        let open = DateRange {
            start,
            end: range.end,
        };
        let mut person = l.clone();
        for e in &mut person.input.employments {
            let first = engine::settlement_periods(e, open).first().map(|p| p.start);
            if let Some(f) = first.and_then(|first| {
                frozen
                    .iter()
                    .find(|f| f.employment == e.id.0 && f.end.saturating_add(1.day()) == first)
            }) {
                e.time_bank_opening = engine::Minutes(f.carried);
            }
        }
        for r in to_proto(l.person, &person.calculate(open, None)) {
            by_employment.insert(r.employment_id.clone(), r);
        }
    }
    for f in frozen {
        let key = f.employment.to_string();
        let target = by_employment
            .entry(key.clone())
            .or_insert_with(|| EmploymentResult {
                employment_id: key,
                person_id: l.person.0.to_string(),
                ..EmploymentResult::default()
            });
        let inside = |d: Option<&Date>| civil_of(d).is_some_and(|d| f.start <= d && d <= f.end);
        let in_range =
            |d: Option<&Date>| civil_of(d).is_some_and(|d| range.start <= d && d <= range.end);
        target.days.retain(|d| !inside(d.date.as_ref()));
        target
            .periods
            .retain(|p| civil_of(p.start.as_ref()) != Some(f.start));
        target.issues.retain(|i| !inside(i.date.as_ref()));
        target.days.extend(
            f.result
                .days
                .iter()
                .filter(|d| in_range(d.date.as_ref()))
                .cloned(),
        );
        target.periods.extend(
            f.result
                .periods
                .iter()
                .filter(|p| civil_of(p.start.as_ref()) == Some(f.start))
                .cloned(),
        );
        target.issues.extend(
            f.result
                .issues
                .iter()
                .filter(|i| in_range(i.date.as_ref()) && inside(i.date.as_ref()))
                .cloned(),
        );
    }
    for r in by_employment.values_mut() {
        r.days.sort_by_key(|d| civil_of(d.date.as_ref()));
        r.periods.sort_by_key(|p| civil_of(p.start.as_ref()));
        r.issues.sort_by_key(|i| civil_of(i.date.as_ref()));
    }
    by_employment.into_values().collect()
}
