use std::collections::BTreeMap;

use engine::{DateRange, Measure, PersonId};
use infra::events::Event;
use jiff::civil;
use jiff_sqlx::ToSqlx;
use prost::Message;
use sqlx::{PgConnection, PgPool};
use uuid::Uuid;

use crate::load::{LoadError, load};
use crate::proto::clockwise::common::v1::Date;
use crate::proto::clockwise::worktime::v1::TimeBank;

pub const CHANNEL: &str = "dirty_persons";
pub const TOPIC_TIME_BANK: &str = "worktime.time-bank";
pub const BATCH: i64 = 200;
const EVENT_TYPE: &str = "clockwise.worktime.time_bank.v1";
const SOURCE: &str = "worktime";

#[derive(Debug, thiserror::Error)]
pub enum Error {
    #[error(transparent)]
    Load(#[from] LoadError),
    #[error(transparent)]
    Db(#[from] sqlx::Error),
    #[error(transparent)]
    Approvals(#[from] crate::approvals::Error),
    #[error("closings: {0}")]
    Closings(String),
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct PeriodBank {
    pub employment: Uuid,
    pub person: Uuid,
    pub start: civil::Date,
    pub end: civil::Date,
    pub balance: i64,
    pub carried: i64,
}

pub async fn process_next(pool: &PgPool, today: civil::Date) -> Result<usize, Error> {
    let claimed = sqlx::query!(
        "SELECT person_id, seq, sources FROM dirty_persons ORDER BY seq LIMIT $1",
        BATCH
    )
    .fetch_all(pool)
    .await?;
    if claimed.is_empty() {
        return Ok(0);
    }
    let persons: Vec<Uuid> = claimed.iter().map(|c| c.person_id).collect();
    let seqs: Vec<i64> = claimed.iter().map(|c| c.seq).collect();
    let start = sqlx::query_scalar!(
        r#"SELECT min((v->>'from')::date) AS "start: jiff_sqlx::Date"
           FROM employments_copy e, jsonb_array_elements(e.data->'department') v
           WHERE e.person_id = ANY($1)"#,
        &persons
    )
    .fetch_one(pool)
    .await?
    .map_or(today, |d| d.to_jiff())
    .min(today);
    let ids: Vec<PersonId> = persons.iter().copied().map(PersonId).collect();
    let range = DateRange { start, end: today };
    let loaded = load(pool, &ids, range).await?;
    let frozen = crate::closings::frozen(pool, &persons)
        .await
        .map_err(|e| Error::Closings(e.to_string()))?;
    let mut banks = Vec::new();
    let mut results = Vec::new();
    let mut checks = Vec::new();
    for person in &loaded {
        for e in &person.input.employments {
            chain(
                person,
                e,
                range,
                &frozen,
                &mut banks,
                &mut results,
                &mut checks,
            );
        }
    }
    let sources: std::collections::HashMap<Uuid, Vec<String>> = claimed
        .iter()
        .map(|c| (c.person_id, c.sources.clone()))
        .collect();
    let mut tx = pool.begin().await?;
    save(&mut tx, &persons, start, &banks, today).await?;
    crate::norms::save(&mut tx, &loaded, today).await?;
    crate::closings::detect(&mut tx, &checks, &sources).await?;
    let expired = crate::approvals::expire_changed(&mut tx, &results).await?;
    sqlx::query!(
        "SELECT count(pg_notify('person_changed', p::text)) FROM (SELECT DISTINCT unnest($1::uuid[]) AS p) persons",
        &expired
    )
    .fetch_one(&mut *tx)
    .await?;
    sqlx::query!(
        "DELETE FROM dirty_persons d USING unnest($1::uuid[], $2::bigint[]) AS c(person_id, seq)
         WHERE d.person_id = c.person_id AND d.seq = c.seq",
        &persons,
        &seqs
    )
    .execute(&mut *tx)
    .await?;
    tx.commit().await?;
    Ok(claimed.len())
}

async fn save(
    conn: &mut PgConnection,
    persons: &[Uuid],
    from: civil::Date,
    banks: &[PeriodBank],
    today: civil::Date,
) -> sqlx::Result<()> {
    sqlx::query!(
        "DELETE FROM time_bank_periods WHERE person_id = ANY($1) AND period_end >= $2",
        persons,
        from.to_sqlx() as _,
    )
    .execute(&mut *conn)
    .await?;
    sqlx::query!(
        "INSERT INTO time_bank_periods (employment_id, period_start, period_end, person_id, balance, carried)
         SELECT * FROM unnest($1::uuid[], $2::date[], $3::date[], $4::uuid[], $5::bigint[], $6::bigint[])
         ON CONFLICT (employment_id, period_start) DO UPDATE
         SET period_end = EXCLUDED.period_end, person_id = EXCLUDED.person_id,
             balance = EXCLUDED.balance, carried = EXCLUDED.carried",
        &banks.iter().map(|b| b.employment).collect::<Vec<_>>(),
        &banks.iter().map(|b| b.start.to_sqlx()).collect::<Vec<_>>() as _,
        &banks.iter().map(|b| b.end.to_sqlx()).collect::<Vec<_>>() as _,
        &banks.iter().map(|b| b.person).collect::<Vec<_>>(),
        &banks.iter().map(|b| b.balance).collect::<Vec<_>>(),
        &banks.iter().map(|b| b.carried).collect::<Vec<_>>(),
    )
    .execute(&mut *conn)
    .await?;
    let mut current: BTreeMap<Uuid, &PeriodBank> = BTreeMap::new();
    for b in banks {
        current.insert(b.employment, b);
    }
    for b in current.values() {
        let as_of = b.end.min(today);
        let changed = sqlx::query_scalar!(
            r#"INSERT INTO time_bank (employment_id, person_id, balance, as_of, version)
               VALUES ($1, $2, $3, $4, 1)
               ON CONFLICT (employment_id) DO UPDATE
               SET person_id = EXCLUDED.person_id, balance = EXCLUDED.balance, as_of = EXCLUDED.as_of,
                   version = time_bank.version + 1, changed_at = now()
               WHERE (time_bank.balance, time_bank.as_of) IS DISTINCT FROM (EXCLUDED.balance, EXCLUDED.as_of)
               RETURNING version"#,
            b.employment,
            b.person,
            b.balance,
            as_of.to_sqlx() as _,
        )
        .fetch_optional(&mut *conn)
        .await?;
        if let Some(version) = changed {
            infra::events::enqueue(
                &mut *conn,
                &event(b.employment, b.person, b.balance, as_of, version),
            )
            .await?;
        }
    }
    Ok(())
}

fn event(employment: Uuid, person: Uuid, balance: i64, as_of: civil::Date, version: i64) -> Event {
    let payload = TimeBank {
        employment_id: employment.to_string(),
        person_id: person.to_string(),
        balance_minutes: balance,
        as_of: Some(date(as_of)),
        version,
    };
    Event {
        topic: TOPIC_TIME_BANK.to_owned(),
        event_type: EVENT_TYPE.to_owned(),
        source: SOURCE.to_owned(),
        key: employment.to_string().into_bytes(),
        id: Uuid::now_v7(),
        payload: Some(payload.encode_to_vec()),
    }
}

pub async fn forget(
    conn: &mut PgConnection,
    persons: &[Uuid],
    employments: &[Uuid],
) -> sqlx::Result<()> {
    crate::norms::forget(&mut *conn, persons, employments).await?;
    let removed = sqlx::query_scalar!(
        "DELETE FROM time_bank WHERE person_id = ANY($1) OR employment_id = ANY($2) RETURNING employment_id",
        persons,
        employments
    )
    .fetch_all(&mut *conn)
    .await?;
    sqlx::query!(
        "DELETE FROM time_bank_periods WHERE person_id = ANY($1) OR employment_id = ANY($2)",
        persons,
        employments
    )
    .execute(&mut *conn)
    .await?;
    sqlx::query!(
        "DELETE FROM dirty_persons WHERE person_id = ANY($1)",
        persons
    )
    .execute(&mut *conn)
    .await?;
    for employment in removed {
        infra::events::enqueue(
            &mut *conn,
            &Event {
                topic: TOPIC_TIME_BANK.to_owned(),
                event_type: EVENT_TYPE.to_owned(),
                source: SOURCE.to_owned(),
                key: employment.to_string().into_bytes(),
                id: Uuid::now_v7(),
                payload: None,
            },
        )
        .await?;
    }
    Ok(())
}

pub async fn openings(
    pool: &PgPool,
    wanted: &[(Uuid, civil::Date)],
) -> sqlx::Result<BTreeMap<Uuid, i64>> {
    let rows = sqlx::query!(
        "SELECT t.employment_id, t.carried
         FROM unnest($1::uuid[], $2::date[]) AS w(employment_id, period_end)
         JOIN time_bank_periods t ON t.employment_id = w.employment_id AND t.period_end = w.period_end",
        &wanted.iter().map(|w| w.0).collect::<Vec<_>>(),
        &wanted.iter().map(|w| w.1.to_sqlx()).collect::<Vec<_>>() as _,
    )
    .fetch_all(pool)
    .await?;
    Ok(rows
        .into_iter()
        .map(|r| (r.employment_id, r.carried))
        .collect())
}

pub(crate) fn date(d: civil::Date) -> Date {
    Date {
        year: i32::from(d.year()),
        month: i32::from(d.month()),
        day: i32::from(d.day()),
    }
}

pub const SOURCE_TIME_BANK: infra::events::Source = infra::events::Source {
    topic: TOPIC_TIME_BANK,
    tables: &["time_bank"],
    page: time_bank_page,
};

type Paged = Result<(Vec<Event>, Option<String>), infra::events::Error>;

fn time_bank_page<'c>(
    conn: &'c mut PgConnection,
    since: Option<jiff::Timestamp>,
    after: Option<String>,
    limit: i64,
) -> std::pin::Pin<Box<dyn Future<Output = Paged> + Send + 'c>> {
    Box::pin(async move {
        let after = after
            .as_deref()
            .map_or(Ok(Uuid::nil()), Uuid::parse_str)
            .map_err(|e| -> infra::events::Error { Box::new(e) })?;
        let since = since.unwrap_or(jiff::Timestamp::UNIX_EPOCH);
        let rows = sqlx::query!(
            r#"SELECT employment_id, person_id, balance, as_of AS "as_of: jiff_sqlx::Date", version
               FROM time_bank WHERE changed_at >= $1 AND employment_id > $2
               ORDER BY employment_id LIMIT $3"#,
            since.to_sqlx() as _,
            after,
            limit
        )
        .fetch_all(&mut *conn)
        .await?;
        let last = rows.last().map(|r| r.employment_id.to_string());
        let page = rows
            .into_iter()
            .map(|r| {
                event(
                    r.employment_id,
                    r.person_id,
                    r.balance,
                    r.as_of.to_jiff(),
                    r.version,
                )
            })
            .collect();
        Ok((page, last))
    })
}

const IDLE_POLL: std::time::Duration = std::time::Duration::from_secs(1);
const LEADER_POLL: std::time::Duration = std::time::Duration::from_secs(5);

pub async fn run(
    pool: &PgPool,
    stop: &mut tokio::sync::watch::Receiver<bool>,
) -> Result<(), Error> {
    let mut lock = pool.acquire().await?.detach();
    loop {
        let locked: bool =
            sqlx::query_scalar("SELECT pg_try_advisory_lock(hashtextextended($1, 0))")
                .bind(CHANNEL)
                .fetch_one(&mut lock)
                .await?;
        if locked {
            break;
        }
        tokio::select! {
            () = tokio::time::sleep(LEADER_POLL) => {}
            _ = stop.changed() => return Ok(()),
        }
    }
    let mut listener = sqlx::postgres::PgListener::connect_with(pool).await?;
    listener.listen(CHANNEL).await?;
    let mut day = jiff::tz::TimeZone::UTC
        .to_datetime(jiff::Timestamp::now())
        .date();
    crate::copies::outdated_persons_changed(pool, day).await?;
    while !*stop.borrow() {
        let today = jiff::tz::TimeZone::UTC
            .to_datetime(jiff::Timestamp::now())
            .date();
        if today != day {
            crate::copies::all_persons_changed(pool, crate::copies::ChangeSource::Absence).await?;
            day = today;
        }
        if let Err(e) = crate::closings::process_jobs(pool, today).await {
            tracing::error!(error = %e, "closing jobs");
        }
        match process_next(pool, today).await {
            Ok(0) => {
                tokio::select! {
                    () = tokio::time::sleep(IDLE_POLL) => {}
                    notified = listener.recv() => { notified?; }
                    _ = stop.changed() => {}
                }
            }
            Ok(n) => tracing::debug!(persons = n, "settlement recalculated"),
            Err(e) => {
                tracing::error!(error = %e, "settlement queue");
                tokio::select! {
                    () = tokio::time::sleep(IDLE_POLL) => {}
                    _ = stop.changed() => {}
                }
            }
        }
    }
    Ok(())
}

fn with_opening(
    person: &crate::Loaded,
    employment: engine::EmploymentId,
    opening: i64,
) -> crate::Loaded {
    let mut out = person.clone();
    for e in &mut out.input.employments {
        if e.id == employment {
            e.time_bank_opening = engine::Minutes(opening);
        }
    }
    out
}

fn chain(
    person: &crate::Loaded,
    e: &engine::Employment,
    range: DateRange,
    frozen: &std::collections::HashMap<(Uuid, civil::Date), crate::closings::Frozen>,
    banks: &mut Vec<PeriodBank>,
    results: &mut Vec<(engine::EmploymentId, DateRange, BTreeMap<String, i64>)>,
    checks: &mut Vec<crate::closings::Check>,
) {
    let periods = engine::settlement_periods(e, range);
    let closed = |p: &DateRange| {
        frozen
            .get(&(e.id.0, p.start))
            .filter(|f| f.state != "reopened")
    };
    let mut carried = e.time_bank_opening.0;
    let mut i = 0;
    while i < periods.len() {
        let p = periods[i];
        if let Some(f) = closed(&p) {
            let calculation = with_opening(person, e.id, carried).calculate(p, None);
            if let Some(r) = calculation
                .periods
                .iter()
                .find(|r| r.employment == e.id && r.period.start == p.start)
            {
                checks.push(crate::closings::Check {
                    employment: e.id.0,
                    person: person.person.0,
                    start: p.start,
                    now: crate::approvals::measures_of(&r.measures),
                    frozen: f.clone(),
                });
            }
            banks.push(PeriodBank {
                employment: e.id.0,
                person: person.person.0,
                start: p.start,
                end: f.end,
                balance: f.balance,
                carried: f.carried,
            });
            carried = f.carried;
            i += 1;
            continue;
        }
        let mut j = i;
        while j < periods.len() && closed(&periods[j]).is_none() {
            j += 1;
        }
        let segment = DateRange {
            start: periods[i].start.max(range.start),
            end: periods[j - 1].end.min(range.end),
        };
        let calculation = with_opening(person, e.id, carried).calculate(segment, None);
        for r in calculation.periods.iter().filter(|r| r.employment == e.id) {
            let balance = r.measures.get(Measure::TimeBankBalance).0;
            let after = balance - r.measures.get(Measure::TimeBankPayout).0;
            banks.push(PeriodBank {
                employment: e.id.0,
                person: person.person.0,
                start: r.period.start,
                end: r.period.end,
                balance,
                carried: after,
            });
            results.push((
                r.employment,
                r.period,
                crate::approvals::measures_of(&r.measures),
            ));
            carried = after;
        }
        i = j;
    }
}
