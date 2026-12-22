use std::collections::{BTreeMap, BTreeSet};

use engine::DateRange;
use infra::events::Event;
use jiff::ToSpan;
use jiff::civil;
use jiff_sqlx::ToSqlx;
use prost::Message;
use sqlx::{PgConnection, PgExecutor};
use uuid::Uuid;

use crate::proto::clockwise::worktime::v1::PeriodNorm;

pub const TOPIC_PERIOD_NORMS: &str = "worktime.period-norms";
const EVENT_TYPE: &str = "clockwise.worktime.period_norm.v1";
const SOURCE: &str = "worktime";
const MONTHS_AHEAD: i32 = 3;

struct Norm {
    employment: Uuid,
    person: Uuid,
    period: DateRange,
    minutes: i32,
}

pub(crate) async fn save(
    conn: &mut PgConnection,
    loaded: &[crate::Loaded],
    today: civil::Date,
) -> sqlx::Result<()> {
    let horizon = DateRange {
        start: today,
        end: today.saturating_add(MONTHS_AHEAD.months()),
    };
    let periods: Vec<_> = loaded
        .iter()
        .flat_map(|p| p.input.employments.iter().map(|e| (p.person.0, e)))
        .flat_map(|(person, e)| {
            engine::settlement_periods(e, horizon)
                .into_iter()
                .map(move |period| (person, e, period))
        })
        .collect();
    let holidays = holidays(&mut *conn, periods.iter().map(|(_, _, p)| *p)).await?;
    let years: BTreeSet<i16> = holidays.iter().map(|d| d.year()).collect();
    let norms: Vec<Norm> = periods
        .into_iter()
        .filter(|(_, _, p)| (p.start.year()..=p.end.year()).all(|y| years.contains(&y)))
        .map(|(person, e, period)| Norm {
            employment: e.id.0,
            person,
            period,
            minutes: i32::try_from(engine::period_norm(e, period, &holidays).0).unwrap_or(i32::MAX),
        })
        .collect();
    remove_stale(&mut *conn, loaded, &norms, today).await?;
    let changed = sqlx::query!(
        r#"INSERT INTO period_norms (employment_id, period_start, period_end, person_id, minutes, version)
           SELECT n.*, 1 FROM unnest($1::uuid[], $2::date[], $3::date[], $4::uuid[], $5::integer[]) AS n
           ON CONFLICT (employment_id, period_start) DO UPDATE
           SET period_end = EXCLUDED.period_end, person_id = EXCLUDED.person_id, minutes = EXCLUDED.minutes,
               version = period_norms.version + 1, changed_at = now()
           WHERE (period_norms.period_end, period_norms.person_id, period_norms.minutes)
                 IS DISTINCT FROM (EXCLUDED.period_end, EXCLUDED.person_id, EXCLUDED.minutes)
           RETURNING employment_id, period_start AS "period_start: jiff_sqlx::Date",
                     period_end AS "period_end: jiff_sqlx::Date", person_id, minutes, version"#,
        &norms.iter().map(|n| n.employment).collect::<Vec<_>>(),
        &norms.iter().map(|n| n.period.start.to_sqlx()).collect::<Vec<_>>() as _,
        &norms.iter().map(|n| n.period.end.to_sqlx()).collect::<Vec<_>>() as _,
        &norms.iter().map(|n| n.person).collect::<Vec<_>>(),
        &norms.iter().map(|n| n.minutes).collect::<Vec<_>>(),
    )
    .fetch_all(&mut *conn)
    .await?;
    for r in changed {
        let norm = Norm {
            employment: r.employment_id,
            person: r.person_id,
            period: DateRange {
                start: r.period_start.to_jiff(),
                end: r.period_end.to_jiff(),
            },
            minutes: r.minutes,
        };
        infra::events::enqueue(&mut *conn, &event(&norm, r.version)).await?;
    }
    Ok(())
}

async fn holidays(
    ex: impl PgExecutor<'_>,
    periods: impl Iterator<Item = DateRange> + Clone,
) -> sqlx::Result<Vec<civil::Date>> {
    let (Some(start), Some(end)) = (
        periods.clone().map(|p| p.start).min(),
        periods.map(|p| p.end).max(),
    ) else {
        return Ok(Vec::new());
    };
    let rows = sqlx::query_scalar!(
        r#"SELECT date AS "date: jiff_sqlx::Date" FROM holidays_copy WHERE date BETWEEN $1 AND $2 ORDER BY date"#,
        start.first_of_year().to_sqlx() as _,
        end.last_of_year().to_sqlx() as _,
    )
    .fetch_all(ex)
    .await?;
    Ok(rows.into_iter().map(|d| d.to_jiff()).collect())
}

async fn remove_stale(
    conn: &mut PgConnection,
    loaded: &[crate::Loaded],
    norms: &[Norm],
    today: civil::Date,
) -> sqlx::Result<()> {
    let mut current: BTreeMap<Uuid, BTreeSet<civil::Date>> = BTreeMap::new();
    for n in norms {
        current
            .entry(n.employment)
            .or_default()
            .insert(n.period.start);
    }
    let persons: Vec<Uuid> = loaded.iter().map(|p| p.person.0).collect();
    let stored = sqlx::query!(
        r#"SELECT employment_id, period_start AS "period_start: jiff_sqlx::Date",
                  period_end AS "period_end: jiff_sqlx::Date"
           FROM period_norms WHERE person_id = ANY($1)"#,
        &persons
    )
    .fetch_all(&mut *conn)
    .await?;
    for row in stored {
        let (start, end) = (row.period_start.to_jiff(), row.period_end.to_jiff());
        let kept = current.get(&row.employment_id);
        let cutoff = kept
            .and_then(BTreeSet::first)
            .map_or(today, |first| today.min(*first));
        if end < cutoff || kept.is_some_and(|starts| starts.contains(&start)) {
            continue;
        }
        sqlx::query!(
            "DELETE FROM period_norms WHERE employment_id = $1 AND period_start = $2",
            row.employment_id,
            start.to_sqlx() as _,
        )
        .execute(&mut *conn)
        .await?;
        infra::events::enqueue(&mut *conn, &tombstone(row.employment_id, start)).await?;
    }
    Ok(())
}

pub(crate) async fn forget(
    conn: &mut PgConnection,
    persons: &[Uuid],
    employments: &[Uuid],
) -> sqlx::Result<()> {
    let removed = sqlx::query!(
        r#"DELETE FROM period_norms WHERE person_id = ANY($1) OR employment_id = ANY($2)
           RETURNING employment_id, period_start AS "period_start: jiff_sqlx::Date""#,
        persons,
        employments
    )
    .fetch_all(&mut *conn)
    .await?;
    for r in removed {
        infra::events::enqueue(
            &mut *conn,
            &tombstone(r.employment_id, r.period_start.to_jiff()),
        )
        .await?;
    }
    Ok(())
}

fn event(n: &Norm, version: i64) -> Event {
    let payload = PeriodNorm {
        employment_id: n.employment.to_string(),
        person_id: n.person.to_string(),
        from: Some(crate::settlement::date(n.period.start)),
        to: Some(crate::settlement::date(n.period.end)),
        norm_minutes: n.minutes,
        version,
    };
    Event {
        payload: Some(payload.encode_to_vec()),
        ..tombstone(n.employment, n.period.start)
    }
}

fn tombstone(employment: Uuid, start: civil::Date) -> Event {
    Event {
        topic: TOPIC_PERIOD_NORMS.to_owned(),
        event_type: EVENT_TYPE.to_owned(),
        source: SOURCE.to_owned(),
        key: format!("{employment}:{start}").into_bytes(),
        id: Uuid::now_v7(),
        payload: None,
    }
}

pub const SOURCE_PERIOD_NORMS: infra::events::Source = infra::events::Source {
    topic: TOPIC_PERIOD_NORMS,
    tables: &["period_norms"],
    page,
};

type Paged = Result<(Vec<Event>, Option<String>), infra::events::Error>;

fn page<'c>(
    conn: &'c mut PgConnection,
    since: Option<jiff::Timestamp>,
    after: Option<String>,
    limit: i64,
) -> std::pin::Pin<Box<dyn Future<Output = Paged> + Send + 'c>> {
    Box::pin(async move {
        let (employment, start) = match after.as_deref().and_then(|a| a.split_once(':')) {
            Some((e, s)) => (
                Uuid::parse_str(e).map_err(|e| -> infra::events::Error { Box::new(e) })?,
                s.parse::<civil::Date>()
                    .map_err(|e| -> infra::events::Error { Box::new(e) })?,
            ),
            None => (Uuid::nil(), civil::date(1, 1, 1)),
        };
        let since = since.unwrap_or(jiff::Timestamp::UNIX_EPOCH);
        let rows = sqlx::query!(
            r#"SELECT employment_id, period_start AS "period_start: jiff_sqlx::Date",
                      period_end AS "period_end: jiff_sqlx::Date", person_id, minutes, version
               FROM period_norms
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
        let events = rows
            .into_iter()
            .map(|r| {
                let norm = Norm {
                    employment: r.employment_id,
                    person: r.person_id,
                    period: DateRange {
                        start: r.period_start.to_jiff(),
                        end: r.period_end.to_jiff(),
                    },
                    minutes: r.minutes,
                };
                event(&norm, r.version)
            })
            .collect();
        Ok((events, last))
    })
}
