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
use crate::proto::clockwise::worktime::v1::{DayMeasures, EmploymentResult, Issue, PeriodMeasures};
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
           RETURNING id, persons, attempts,
                     lower(range) AS "start!: jiff_sqlx::Date",
                     upper(range) AS "end_exclusive!: jiff_sqlx::Date""#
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
    }))
}

pub async fn finish(pool: &PgPool, id: Uuid, url: &str) -> sqlx::Result<()> {
    sqlx::query!(
        "UPDATE report_jobs SET status = 'done', result_url = $2, error = NULL, finished_at = now()
         WHERE id = $1",
        id,
        url
    )
    .execute(pool)
    .await?;
    Ok(())
}

pub async fn fail(pool: &PgPool, id: Uuid, error: &str) -> sqlx::Result<()> {
    sqlx::query!(
        "UPDATE report_jobs
         SET status = CASE WHEN attempts >= $3 THEN 'failed' ELSE 'queued' END,
             error = $2,
             finished_at = CASE WHEN attempts >= $3 THEN now() END
         WHERE id = $1",
        id,
        error,
        MAX_ATTEMPTS,
    )
    .execute(pool)
    .await?;
    Ok(())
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
    match run(pool, store, threads, &job, BATCH).await {
        Ok(url) => finish(pool, job.id, &url).await?,
        Err(e) => {
            tracing::error!(job = %job.id, error = %e, "report failed");
            fail(pool, job.id, &e.to_string()).await?;
        }
    }
    Ok(Some(job.id))
}

pub async fn run(
    pool: &PgPool,
    store: &Arc<AmazonS3>,
    threads: &Arc<ThreadPool>,
    job: &Job,
    batch: usize,
) -> Result<String, ReportError> {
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
        tokio::spawn(async move { crate::load(&pool, &batch, range).await })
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
        let (loaded, messages) = tokio::task::spawn_blocking(move || {
            let messages = encode_batch(&threads, &loaded, range);
            (loaded, messages)
        })
        .await
        .map_err(|e| ReportError::Task(e.to_string()))?;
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
    Ok(url.to_string())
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

fn encode_batch(threads: &ThreadPool, loaded: &[Loaded], range: DateRange) -> Vec<Vec<u8>> {
    threads.install(|| {
        loaded
            .par_iter()
            .map(|l| {
                let mut buf = Vec::new();
                for message in to_proto(l.person, &l.calculate(range, None)) {
                    message
                        .encode_length_delimited(&mut buf)
                        .unwrap_or_default();
                }
                buf
            })
            .collect()
    })
}

pub fn to_proto(person: PersonId, calculation: &Calculation) -> Vec<EmploymentResult> {
    let mut by_employment: BTreeMap<EmploymentId, EmploymentResult> = BTreeMap::new();
    for day in &calculation.days {
        entry(&mut by_employment, person, day.employment)
            .days
            .push(DayMeasures {
                date: Some(date(day.date)),
                measures: measures(&day.measures),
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
