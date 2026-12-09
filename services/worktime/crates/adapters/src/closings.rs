use std::collections::{BTreeMap, HashMap};
use std::sync::OnceLock;

use engine::{DateRange, Measure, PersonId};
use infra::events::Event;
use jiff::civil::Date;
use jiff_sqlx::ToSqlx;
use prost::Message;
use serde::{Deserialize, Serialize};
use sqlx::types::Json;
use sqlx::{PgConnection, PgPool};
use utoipa::ToSchema;
use uuid::Uuid;

use crate::approvals::{self, Blocking, PERMISSION_CLOSE, PeriodView, SettlementState};
use crate::load::{LoadError, load};
use crate::proto::clockwise::common::v1::Date as ProtoDate;
use crate::proto::clockwise::worktime::v1::{Closing, ClosingState};

pub const TOPIC_CLOSINGS: &str = "worktime.closings";
const EVENT_TYPE: &str = "clockwise.worktime.closing.v1";
const SOURCE: &str = "worktime";

static BROKERS: OnceLock<String> = OnceLock::new();

pub fn set_brokers(brokers: &str) {
    let _ = BROKERS.set(brokers.to_owned());
}

#[derive(Debug, thiserror::Error)]
pub enum Error {
    #[error(transparent)]
    Load(#[from] LoadError),
    #[error(transparent)]
    Db(#[from] sqlx::Error),
    #[error(transparent)]
    Approvals(#[from] approvals::Error),
    #[error("{0}")]
    Other(String),
}

type Snapshot = BTreeMap<String, BTreeMap<i32, i64>>;

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub struct Rejected {
    pub employment_id: Uuid,
    pub code: String,
    pub blocking: Vec<Blocking>,
}

#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub struct JobResult {
    pub closed: Vec<Uuid>,
    pub rejected: Vec<Rejected>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub struct Job {
    pub id: Uuid,
    pub done: bool,
    pub waiting_for_copies: bool,
    pub result: Option<JobResult>,
}

async fn snapshot() -> Result<Snapshot, Error> {
    let Some(brokers) = BROKERS.get().cloned() else {
        return Ok(Snapshot::new());
    };
    tokio::task::spawn_blocking(move || {
        let mut out = Snapshot::new();
        for topic in crate::consumers::CONSUMED {
            let ends = infra::events::end_offsets(&brokers, topic)
                .map_err(|e| Error::Other(e.to_string()))?;
            out.insert((*topic).to_owned(), ends);
        }
        Ok(out)
    })
    .await
    .map_err(|e| Error::Other(e.to_string()))?
}

pub async fn request(
    pool: &PgPool,
    actor: Uuid,
    employments: &[Uuid],
    period_containing: Date,
    via_approval: bool,
) -> Result<Uuid, Error> {
    let snapshot = snapshot().await?;
    let id = Uuid::now_v7();
    sqlx::query!(
        "INSERT INTO closing_jobs (id, requested_by, via_approval, employments, period_containing, snapshot, state)
         VALUES ($1, $2, $3, $4, $5, $6, 'pending')",
        id,
        actor,
        via_approval,
        employments,
        period_containing.to_sqlx() as _,
        Json(&snapshot) as _,
    )
    .execute(pool)
    .await?;
    sqlx::query!("SELECT pg_notify('dirty_persons', '')")
        .execute(pool)
        .await?;
    Ok(id)
}

pub async fn job(pool: &PgPool, id: Uuid) -> Result<Option<(Uuid, Job)>, Error> {
    let row = sqlx::query!(
        r#"SELECT requested_by, state, snapshot AS "snapshot: Json<Snapshot>", result AS "result: Json<JobResult>"
           FROM closing_jobs WHERE id = $1"#,
        id
    )
    .fetch_optional(pool)
    .await?;
    let Some(row) = row else {
        return Ok(None);
    };
    let done = row.state == "done";
    let waiting = !done && !reached(pool, &row.snapshot.0).await?;
    Ok(Some((
        row.requested_by,
        Job {
            id,
            done,
            waiting_for_copies: waiting,
            result: row.result.map(|r| r.0),
        },
    )))
}

async fn reached(pool: &PgPool, snapshot: &Snapshot) -> sqlx::Result<bool> {
    let stored: HashMap<(String, i32), i64> =
        sqlx::query!("SELECT topic, partition, next_offset FROM consumer_offsets")
            .fetch_all(pool)
            .await?
            .into_iter()
            .map(|r| ((r.topic, r.partition), r.next_offset))
            .collect();
    Ok(snapshot.iter().all(|(topic, partitions)| {
        partitions
            .iter()
            .all(|(p, end)| *end == 0 || stored.get(&(topic.clone(), *p)).is_some_and(|n| n >= end))
    }))
}

pub async fn process_jobs(pool: &PgPool, today: Date) -> Result<usize, Error> {
    let pending = sqlx::query!(
        r#"SELECT id, requested_by, via_approval, employments,
                  period_containing AS "day: jiff_sqlx::Date", snapshot AS "snapshot: Json<Snapshot>"
           FROM closing_jobs WHERE state = 'pending' ORDER BY requested_at"#
    )
    .fetch_all(pool)
    .await?;
    let mut done = 0;
    for job in pending {
        if !reached(pool, &job.snapshot.0).await? {
            continue;
        }
        let result = execute(
            pool,
            job.requested_by,
            job.via_approval,
            &job.employments,
            job.day.to_jiff(),
            job.id,
            today,
        )
        .await?;
        sqlx::query!(
            "UPDATE closing_jobs SET state = 'done', result = $2, done_at = now() WHERE id = $1",
            job.id,
            Json(&result) as _,
        )
        .execute(pool)
        .await?;
        done += 1;
    }
    Ok(done)
}

async fn execute(
    pool: &PgPool,
    actor: Uuid,
    via_approval: bool,
    employments: &[Uuid],
    day: Date,
    job: Uuid,
    today: Date,
) -> Result<JobResult, Error> {
    let items: Vec<(Uuid, Date)> = employments.iter().map(|e| (*e, day)).collect();
    let views = approvals::views(pool, &items, today).await?;
    let persons: Vec<Uuid> = views.iter().map(|v| v.person_id).collect();
    let model = crate::access::model(pool, actor, &persons).await?;
    let closed: HashMap<(Uuid, Date), String> = sqlx::query!(
        r#"SELECT employment_id, period_start AS "period_start: jiff_sqlx::Date", state
           FROM closings WHERE employment_id = ANY($1)"#,
        employments
    )
    .fetch_all(pool)
    .await?
    .into_iter()
    .map(|r| ((r.employment_id, r.period_start.to_jiff()), r.state))
    .collect();
    let mut result = JobResult::default();
    for e in employments {
        let refuse = |code: &str, blocking: Vec<Blocking>| Rejected {
            employment_id: *e,
            code: code.to_owned(),
            blocking,
        };
        let Some(v) = views.iter().find(|v| v.employment_id == *e) else {
            result.rejected.push(refuse("unknown_period", Vec::new()));
            continue;
        };
        let refusal = if v.person_id == actor {
            Some(refuse("own_settlement", Vec::new()))
        } else if !via_approval && !model.covers_day(actor, PERMISSION_CLOSE, *e, v.period_end) {
            Some(refuse("forbidden", Vec::new()))
        } else if v.period_end >= today {
            Some(refuse("period_not_ended", Vec::new()))
        } else if closed
            .get(&(*e, v.period_start))
            .is_some_and(|s| s != "reopened")
        {
            Some(refuse("already_closed", Vec::new()))
        } else if let Some(first) = v.blocking.first() {
            Some(refuse(&first.code, v.blocking.clone()))
        } else if via_approval && v.state == SettlementState::AwaitingHr {
            Some(refuse("awaiting_hr", Vec::new()))
        } else if via_approval && v.state != SettlementState::Accepted {
            Some(refuse("not_accepted", Vec::new()))
        } else {
            None
        };
        if let Some(r) = refusal {
            result.rejected.push(r);
            continue;
        }
        close(pool, v, actor, job).await?;
        result.closed.push(*e);
    }
    Ok(result)
}

async fn close(pool: &PgPool, v: &PeriodView, actor: Uuid, job: Uuid) -> Result<(), Error> {
    let range = DateRange {
        start: v.period_start,
        end: v.period_end,
    };
    let loaded = load(pool, &[PersonId(v.person_id)], range).await?;
    let Some(person) = loaded.first() else {
        return Err(Error::Other(format!("person {} not loaded", v.person_id)));
    };
    let opening = person
        .input
        .employments
        .iter()
        .find(|e| e.id.0 == v.employment_id)
        .map_or(0, |e| e.time_bank_opening.0);
    let calculation = person.calculate(range, None);
    let Some(period) = calculation
        .periods
        .iter()
        .find(|p| p.employment.0 == v.employment_id && p.period.start == v.period_start)
    else {
        return Err(Error::Other(format!(
            "period of {} not calculated",
            v.employment_id
        )));
    };
    let full = crate::reports::to_proto(PersonId(v.person_id), &calculation)
        .into_iter()
        .find(|r| r.employment_id == v.employment_id.to_string())
        .unwrap_or_default()
        .encode_to_vec();
    let compressed =
        zstd::encode_all(full.as_slice(), 3).map_err(|e| Error::Other(e.to_string()))?;
    let measures = approvals::measures_of(&period.measures);
    let balance = period.measures.get(Measure::TimeBankBalance).0;
    let payout = period.measures.get(Measure::TimeBankPayout).0;
    let mut tx = pool.begin().await?;
    let policy = policy_version(&mut tx, v.employment_id, v.period_end).await?;
    let version = sqlx::query_scalar!(
        "INSERT INTO closings (employment_id, period_start, period_end, person_id, state, job_id, closed_by,
                               policy_version, result, measures, bank_opening, bank_balance, bank_payout, version)
         VALUES ($1, $2, $3, $4, 'closed', $5, $6, $7, $8, $9, $10, $11, $12, 1)
         ON CONFLICT (employment_id, period_start) DO UPDATE
         SET period_end = EXCLUDED.period_end, state = 'closed', job_id = EXCLUDED.job_id,
             closed_by = EXCLUDED.closed_by, closed_at = now(), policy_version = EXCLUDED.policy_version,
             result = EXCLUDED.result, measures = EXCLUDED.measures, bank_opening = EXCLUDED.bank_opening,
             bank_balance = EXCLUDED.bank_balance, bank_payout = EXCLUDED.bank_payout,
             version = closings.version + 1, changed_at = now()
         WHERE closings.state = 'reopened'
         RETURNING version",
        v.employment_id,
        v.period_start.to_sqlx() as _,
        v.period_end.to_sqlx() as _,
        v.person_id,
        job,
        actor,
        policy,
        compressed,
        approvals::encode(range, period.partial, &measures),
        opening,
        balance,
        payout,
    )
    .fetch_optional(&mut *tx)
    .await?;
    let Some(version) = version else {
        return Ok(());
    };
    sqlx::query!(
        "UPDATE verification_requests SET resolved_at = now()
         WHERE employment_id = $1 AND period_start = $2 AND resolved_at IS NULL",
        v.employment_id,
        v.period_start.to_sqlx() as _,
    )
    .execute(&mut *tx)
    .await?;
    let stored = Stored {
        employment: v.employment_id,
        person: v.person_id,
        start: v.period_start,
        end: v.period_end,
        state: ClosingState::Closed,
        policy_version: policy.unwrap_or_default(),
        closed_at: jiff::Timestamp::now(),
        closed_by: actor,
        measures,
        balance,
        payout,
        version,
    };
    infra::events::enqueue(&mut tx, &event(&stored)).await?;
    crate::copies::notify_persons(&mut *tx, &[v.person_id]).await?;
    tx.commit().await?;
    Ok(())
}

async fn policy_version(
    conn: &mut PgConnection,
    employment: Uuid,
    day: Date,
) -> sqlx::Result<Option<String>> {
    let row = sqlx::query!(
        r#"WITH e AS (
               SELECT (v->>'value')::uuid AS department
               FROM employments_copy, jsonb_array_elements(data->'department') v
               WHERE id = $1 AND (v->>'from')::date <= $2
                 AND (v->>'until' IS NULL OR (v->>'until')::date >= $2)),
           a AS (
               SELECT policy_id, 1 AS prio FROM policy_assignments
               WHERE target_kind = 'employment' AND target_id = $1 AND during @> $2::date AND policy_id IS NOT NULL
               UNION ALL
               SELECT policy_id, 2 FROM policy_assignments, e
               WHERE target_kind = 'department' AND target_id = e.department AND during @> $2::date)
           SELECT v.policy_id, v.valid_from AS "valid_from: jiff_sqlx::Date"
           FROM (SELECT policy_id FROM a ORDER BY prio LIMIT 1) p
           JOIN policy_versions v ON v.policy_id = p.policy_id AND v.valid_from <= $2
           ORDER BY v.valid_from DESC LIMIT 1"#,
        employment,
        day.to_sqlx() as _,
    )
    .fetch_optional(conn)
    .await?;
    Ok(row.map(|r| format!("{}@{}", r.policy_id, r.valid_from.to_jiff())))
}

pub struct Stored {
    pub employment: Uuid,
    pub person: Uuid,
    pub start: Date,
    pub end: Date,
    pub state: ClosingState,
    pub policy_version: String,
    pub closed_at: jiff::Timestamp,
    pub closed_by: Uuid,
    pub measures: BTreeMap<String, i64>,
    pub balance: i64,
    pub payout: i64,
    pub version: i64,
}

pub fn key(employment: Uuid, start: Date) -> Vec<u8> {
    format!("{employment}:{start}").into_bytes()
}

pub fn event(s: &Stored) -> Event {
    let payload = Closing {
        employment_id: s.employment.to_string(),
        person_id: s.person.to_string(),
        period_from: Some(proto_date(s.start)),
        period_to: Some(proto_date(s.end)),
        state: s.state.into(),
        policy_version_id: s.policy_version.clone(),
        closed_at: Some(prost_types::Timestamp {
            seconds: s.closed_at.as_second(),
            nanos: s.closed_at.subsec_nanosecond(),
        }),
        closed_by: s.closed_by.to_string(),
        measures: s.measures.iter().map(|(k, v)| (k.clone(), *v)).collect(),
        bank_balance_minutes: s.balance - s.payout,
        bank_payout_minutes: s.payout,
        version: s.version,
    };
    Event {
        topic: TOPIC_CLOSINGS.to_owned(),
        event_type: EVENT_TYPE.to_owned(),
        source: SOURCE.to_owned(),
        key: key(s.employment, s.start),
        id: Uuid::now_v7(),
        payload: Some(payload.encode_to_vec()),
    }
}

fn proto_date(d: Date) -> ProtoDate {
    ProtoDate {
        year: i32::from(d.year()),
        month: i32::from(d.month()),
        day: i32::from(d.day()),
    }
}

pub async fn forget(
    conn: &mut PgConnection,
    persons: &[Uuid],
    employments: &[Uuid],
) -> sqlx::Result<()> {
    let removed = sqlx::query!(
        r#"DELETE FROM closings WHERE person_id = ANY($1) OR employment_id = ANY($2)
           RETURNING employment_id, period_start AS "period_start: jiff_sqlx::Date""#,
        persons,
        employments
    )
    .fetch_all(&mut *conn)
    .await?;
    sqlx::query!(
        "DELETE FROM closing_diffs WHERE employment_id = ANY($1) OR employment_id IN (SELECT id FROM employments_copy WHERE person_id = ANY($2))",
        employments,
        persons
    )
    .execute(&mut *conn)
    .await?;
    for r in removed {
        infra::events::enqueue(
            &mut *conn,
            &Event {
                topic: TOPIC_CLOSINGS.to_owned(),
                event_type: EVENT_TYPE.to_owned(),
                source: SOURCE.to_owned(),
                key: key(r.employment_id, r.period_start.to_jiff()),
                id: Uuid::now_v7(),
                payload: None,
            },
        )
        .await?;
    }
    Ok(())
}

pub fn state_of(code: &str) -> ClosingState {
    match code {
        "changed_after_close" => ClosingState::ChangedAfterClose,
        "reopened" => ClosingState::Reopened,
        _ => ClosingState::Closed,
    }
}

pub const SOURCE_CLOSINGS: infra::events::Source = infra::events::Source {
    topic: TOPIC_CLOSINGS,
    tables: &["closings"],
    page: closings_page,
};

type Paged = Result<(Vec<Event>, Option<String>), infra::events::Error>;

fn closings_page<'c>(
    conn: &'c mut PgConnection,
    since: Option<jiff::Timestamp>,
    after: Option<String>,
    limit: i64,
) -> std::pin::Pin<Box<dyn Future<Output = Paged> + Send + 'c>> {
    Box::pin(async move {
        let (employment, start) = match after.as_deref().and_then(|a| a.split_once(':')) {
            Some((e, s)) => (
                Uuid::parse_str(e).map_err(|e| -> infra::events::Error { Box::new(e) })?,
                s.parse::<Date>()
                    .map_err(|e| -> infra::events::Error { Box::new(e) })?,
            ),
            None => (Uuid::nil(), Date::MIN),
        };
        let since = since.unwrap_or(jiff::Timestamp::UNIX_EPOCH);
        let rows = sqlx::query!(
            r#"SELECT employment_id, period_start AS "period_start: jiff_sqlx::Date",
                      period_end AS "period_end: jiff_sqlx::Date", person_id, state, policy_version,
                      closed_at AS "closed_at: jiff_sqlx::Timestamp", closed_by, measures, bank_balance,
                      bank_payout, version
               FROM closings
               WHERE changed_at >= $1 AND (employment_id, period_start) > ($2, $3)
               ORDER BY employment_id, period_start LIMIT $4"#,
            since.to_sqlx() as _,
            employment,
            start.to_sqlx() as _,
            limit
        )
        .fetch_all(&mut *conn)
        .await?;
        let last = rows
            .last()
            .map(|r| format!("{}:{}", r.employment_id, r.period_start.to_jiff()));
        let mut page = Vec::with_capacity(rows.len());
        for r in rows {
            let measures = crate::proto::clockwise::worktime::v1::PeriodMeasures::decode(
                r.measures.as_slice(),
            )
            .map_err(|e| -> infra::events::Error { Box::new(e) })?
            .measures
            .into_iter()
            .collect();
            page.push(event(&Stored {
                employment: r.employment_id,
                person: r.person_id,
                start: r.period_start.to_jiff(),
                end: r.period_end.to_jiff(),
                state: state_of(&r.state),
                policy_version: r.policy_version.unwrap_or_default(),
                closed_at: r.closed_at.to_jiff(),
                closed_by: r.closed_by,
                measures,
                balance: r.bank_balance,
                payout: r.bank_payout,
                version: r.version,
            }));
        }
        Ok((page, last))
    })
}
