#![allow(clippy::unwrap_used, reason = "integration test")]

#[allow(dead_code, reason = "helpers shared by several test binaries")]
mod common;

use adapters::copies::{self, EmploymentAbsence, PlanMonth};
use adapters::proto::clockwise::worktime::v1::PeriodNorm;
use adapters::{norms, settlement};
use common::*;
use engine::{
    Absence, AbsenceBehaviour, AbsenceId, AbsenceSpan, DayPlan, DayType, EmploymentId, PersonId,
    Shift,
};
use jiff::civil::{Date, date};
use prost::Message;
use sqlx::PgPool;

const ANNA: u128 = 1;
const ANNA_JOB: u128 = 11;
const ROOT: u128 = 100;
const POLICY: u128 = 200;
const TODAY: Date = date(2026, 5, 15);

type Sent = (String, Option<(String, i32, i64)>);

async fn anna(pool: &PgPool) {
    department(pool, id(ROOT), None, Some("Europe/Warsaw")).await;
    policy(pool, id(POLICY), &sample_policy(true)).await;
    assign(pool, "department", id(ROOT), Some(id(POLICY)), "2000-01-01").await;
    employment(pool, PersonId(id(ANNA)), id(ANNA_JOB), id(ROOT)).await;
    let days = [
        date(2026, 5, 1),
        date(2026, 5, 3),
        date(2026, 6, 4),
        date(2026, 8, 15),
        date(2026, 11, 11),
        date(2026, 12, 25),
    ];
    copies::upsert_holidays(pool, &days.map(v)).await.unwrap();
}

async fn recalculate(pool: &PgPool, today: Date) -> Vec<Sent> {
    sqlx::query("DELETE FROM outbox")
        .execute(pool)
        .await
        .unwrap();
    copies::persons_changed(pool, &[id(ANNA)], copies::ChangeSource::Organization)
        .await
        .unwrap();
    settlement::process_next(pool, today).await.unwrap();
    sent(pool).await
}

async fn sent(pool: &PgPool) -> Vec<Sent> {
    sqlx::query_as::<_, (Vec<u8>, Option<Vec<u8>>)>(
        "SELECT key, payload FROM outbox WHERE topic = $1 ORDER BY id",
    )
    .bind(norms::TOPIC_PERIOD_NORMS)
    .fetch_all(pool)
    .await
    .unwrap()
    .into_iter()
    .map(|(key, payload)| described(&key, payload.as_deref()))
    .collect()
}

fn described(key: &[u8], payload: Option<&[u8]>) -> Sent {
    let key = String::from_utf8(key.to_vec()).unwrap();
    let start = key
        .strip_prefix(&format!("{}:", id(ANNA_JOB)))
        .unwrap()
        .to_owned();
    let norm = payload.map(|p| {
        let n = PeriodNorm::decode(p).unwrap();
        let to = n.to.unwrap();
        assert_eq!(n.person_id, id(ANNA).to_string());
        (
            format!("{}-{:02}-{:02}", to.year, to.month, to.day),
            n.norm_minutes,
            n.version,
        )
    });
    (start, norm)
}

fn norm(start: &str, end: &str, hours: i32, version: i64) -> Sent {
    (
        start.to_owned(),
        Some((end.to_owned(), hours * 60, version)),
    )
}

fn gone(start: &str) -> Sent {
    (start.to_owned(), None)
}

fn initial() -> [Sent; 4] {
    [
        norm("2026-05-01", "2026-05-31", 160, 1),
        norm("2026-06-01", "2026-06-30", 168, 1),
        norm("2026-07-01", "2026-07-31", 184, 1),
        norm("2026-08-01", "2026-08-31", 160, 1),
    ]
}

#[tokio::test]
async fn norms_cover_three_months_ahead_and_only_changes_are_sent() {
    let (_pg, pool) = db().await;
    anna(&pool).await;
    assert_eq!(recalculate(&pool, TODAY).await, initial());
    assert_eq!(recalculate(&pool, TODAY).await, []);

    copies::upsert_holidays(&pool, &[v(date(2026, 6, 5))])
        .await
        .unwrap();
    assert_eq!(
        recalculate(&pool, TODAY).await,
        [norm("2026-06-01", "2026-06-30", 160, 2)]
    );

    let mut conn = pool.acquire().await.unwrap();
    let (first, last) = (norms::SOURCE_PERIOD_NORMS.page)(&mut conn, None, None, 3)
        .await
        .unwrap();
    let (rest, _) = (norms::SOURCE_PERIOD_NORMS.page)(&mut conn, None, last, 3)
        .await
        .unwrap();
    let paged: Vec<Sent> = first
        .iter()
        .chain(&rest)
        .map(|e| described(&e.key, e.payload.as_deref()))
        .collect();
    let mut expected = initial();
    expected[1] = norm("2026-06-01", "2026-06-30", 160, 2);
    assert_eq!(paged, expected);
}

#[tokio::test]
async fn planned_absence_does_not_lower_the_published_norm() {
    let (_pg, pool) = db().await;
    anna(&pool).await;
    let day = date(2026, 5, 20);
    let plan = PlanMonth {
        employment: EmploymentId(id(ANNA_JOB)),
        person: PersonId(id(ANNA)),
        month: date(2026, 5, 1),
        days: vec![DayPlan {
            date: day,
            day_type: DayType::Work,
            shifts: vec![Shift {
                start: "2026-05-20T06:00:00Z".parse().unwrap(),
                end: "2026-05-20T14:00:00Z".parse().unwrap(),
                break_minutes: None,
            }],
        }],
    };
    copies::upsert_plans(&pool, &[v(plan)]).await.unwrap();
    let absence = EmploymentAbsence {
        employment: EmploymentId(id(ANNA_JOB)),
        person: PersonId(id(ANNA)),
        absence: Absence {
            id: AbsenceId(id(900)),
            behaviour: AbsenceBehaviour::AnnualLeave,
            span: AbsenceSpan::Days(range(day, day)),
        },
    };
    copies::upsert_absences(&pool, &[v(absence)]).await.unwrap();
    assert_eq!(recalculate(&pool, TODAY).await, initial());

    let may = range(date(2026, 5, 1), date(2026, 5, 31));
    let loaded = adapters::load(&pool, &[PersonId(id(ANNA))], may)
        .await
        .unwrap();
    let measured = loaded[0].calculate(may, None).periods[0]
        .measures
        .get(engine::Measure::PeriodNorm)
        .0;
    assert_eq!(measured, 152 * 60);
}

#[tokio::test]
async fn longer_period_replaces_future_norms_and_keeps_finished_ones() {
    let (_pg, pool) = db().await;
    anna(&pool).await;
    recalculate(&pool, TODAY).await;
    let mut content = sample_policy(true);
    content.period.months = 3;
    content.period.anchor_month = 1;
    let version = adapters::policies::Version {
        valid_from: date(2026, 6, 1),
        content,
    };
    adapters::policies::add_version(&pool, id(POLICY), &version)
        .await
        .unwrap()
        .unwrap();
    assert_eq!(
        recalculate(&pool, date(2026, 6, 2)).await,
        [
            gone("2026-08-01"),
            norm("2026-07-01", "2026-09-30", 184 + 160 + 176, 2)
        ]
    );
    let starts: Vec<String> =
        sqlx::query_scalar("SELECT period_start::text FROM period_norms ORDER BY 1")
            .fetch_all(&pool)
            .await
            .unwrap();
    assert_eq!(starts, ["2026-05-01", "2026-06-01", "2026-07-01"]);
}

#[tokio::test]
async fn deleted_person_leaves_tombstones() {
    let (_pg, pool) = db().await;
    anna(&pool).await;
    recalculate(&pool, TODAY).await;
    sqlx::query("DELETE FROM outbox")
        .execute(&pool)
        .await
        .unwrap();
    let mut conn = pool.acquire().await.unwrap();
    copies::forget_persons(&mut conn, &[id(ANNA)])
        .await
        .unwrap();
    let mut removed = sent(&pool).await;
    removed.sort();
    assert_eq!(
        removed,
        ["2026-05-01", "2026-06-01", "2026-07-01", "2026-08-01"].map(gone)
    );
}

#[tokio::test]
async fn period_without_a_holiday_calendar_is_skipped() {
    let (_pg, pool) = db().await;
    anna(&pool).await;
    let starts: Vec<String> = recalculate(&pool, date(2026, 11, 15))
        .await
        .into_iter()
        .map(|(start, _)| start)
        .collect();
    assert_eq!(starts, ["2026-11-01", "2026-12-01"]);
}

#[tokio::test]
async fn starting_worker_queues_only_persons_without_current_results() {
    let (_pg, pool) = db().await;
    anna(&pool).await;
    let queued = async |today: Date| -> i64 {
        copies::outdated_persons_changed(&pool, today)
            .await
            .unwrap();
        sqlx::query_scalar("SELECT count(*) FROM dirty_persons")
            .fetch_one(&pool)
            .await
            .unwrap()
    };
    recalculate(&pool, TODAY).await;
    assert_eq!(queued(TODAY).await, 0);
    assert_eq!(queued(date(2026, 5, 16)).await, 1, "missed midnight");
    recalculate(&pool, TODAY).await;
    sqlx::query("DELETE FROM period_norms")
        .execute(&pool)
        .await
        .unwrap();
    assert_eq!(queued(TODAY).await, 1, "queue drained by an older version");
}
