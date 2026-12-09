#![allow(clippy::unwrap_used, reason = "integration test")]

#[allow(dead_code, reason = "helpers shared by several test binaries")]
mod common;

use adapters::copies::{self, EmploymentAbsence};
use adapters::proto::clockwise::worktime::v1::TimeBank;
use adapters::settlement;
use common::*;
use engine::{
    Absence, AbsenceBehaviour, AbsenceId, AbsenceSpan, BankAtPeriodEnd, EmploymentId, Measure,
    PersonId,
};
use jiff::civil::{Date, date};
use prost::Message;
use sqlx::PgPool;

const ANNA: u128 = 1;
const ANNA_JOB: u128 = 11;
const ROOT: u128 = 100;
const POLICY: u128 = 200;
const TODAY: Date = date(2026, 5, 15);

async fn anna_with_time_off(pool: &PgPool) {
    department(pool, id(ROOT), None, Some("Europe/Warsaw")).await;
    let mut content = sample_policy(true);
    content.bank_at_period_end = BankAtPeriodEnd::CarryOver;
    policy(pool, id(POLICY), &content).await;
    assign(pool, "department", id(ROOT), Some(id(POLICY)), "2000-01-01").await;
    employment(pool, PersonId(id(ANNA)), id(ANNA_JOB), id(ROOT)).await;
    let absence = EmploymentAbsence {
        employment: EmploymentId(id(ANNA_JOB)),
        person: PersonId(id(ANNA)),
        absence: Absence {
            id: AbsenceId(id(900)),
            behaviour: AbsenceBehaviour::TimeOffOvertime1To1,
            span: AbsenceSpan::Hours {
                start: "2026-03-03T09:00:00Z".parse().unwrap(),
                end: "2026-03-03T11:00:00Z".parse().unwrap(),
            },
        },
    };
    copies::upsert_absences(pool, &[v(absence)]).await.unwrap();
    copies::persons_changed(pool, &[id(ANNA)], copies::ChangeSource::Absence)
        .await
        .unwrap();
}

async fn periods(pool: &PgPool) -> Vec<(Date, i64, i64)> {
    sqlx::query_as::<_, (jiff_sqlx::Date, i64, i64)>(
        "SELECT period_start, balance, carried FROM time_bank_periods
         WHERE employment_id = $1 AND period_start >= '2026-02-01' ORDER BY period_start",
    )
    .bind(id(ANNA_JOB))
    .fetch_all(pool)
    .await
    .unwrap()
    .into_iter()
    .map(|(d, b, c)| (d.to_jiff(), b, c))
    .collect()
}

async fn outbox(pool: &PgPool) -> Vec<Option<Vec<u8>>> {
    sqlx::query_scalar("SELECT payload FROM outbox WHERE topic = $1 ORDER BY id")
        .bind(settlement::TOPIC_TIME_BANK)
        .fetch_all(pool)
        .await
        .unwrap()
}

#[tokio::test]
async fn worker_caches_period_balances_and_publishes_the_balance_to_date() {
    let (_pg, pool) = db().await;
    anna_with_time_off(&pool).await;

    assert_eq!(settlement::process_next(&pool, TODAY).await.unwrap(), 1);

    let p = periods(&pool).await;
    let used = -120;
    assert_eq!(
        p,
        [
            (date(2026, 2, 1), 0, 0),
            (date(2026, 3, 1), used, used),
            (date(2026, 4, 1), used, used),
            (date(2026, 5, 1), used, used),
        ]
    );
    let sent = outbox(&pool).await;
    assert_eq!(sent.len(), 1);
    let bank = TimeBank::decode(sent[0].as_deref().unwrap()).unwrap();
    assert_eq!(
        (bank.balance_minutes, bank.version, bank.employment_id),
        (used, 1, id(ANNA_JOB).to_string())
    );
    let dirty: i64 = sqlx::query_scalar("SELECT count(*) FROM dirty_persons")
        .fetch_one(&pool)
        .await
        .unwrap();
    assert_eq!(dirty, 0);

    copies::persons_changed(&pool, &[id(ANNA)], copies::ChangeSource::AttendanceEvent)
        .await
        .unwrap();
    assert_eq!(settlement::process_next(&pool, TODAY).await.unwrap(), 1);
    assert_eq!(
        outbox(&pool).await.len(),
        1,
        "unchanged balance is not republished"
    );
}

#[tokio::test]
async fn live_calculation_opens_the_period_with_the_cached_balance() {
    let (_pg, pool) = db().await;
    anna_with_time_off(&pool).await;
    settlement::process_next(&pool, TODAY).await.unwrap();
    let used = periods(&pool).await[1].1;

    let may = range(date(2026, 5, 1), date(2026, 5, 31));
    let loaded = adapters::load(&pool, &[PersonId(id(ANNA))], may)
        .await
        .unwrap();
    assert_eq!(loaded[0].input.employments[0].time_bank_opening.0, used);
    let r = loaded[0].calculate(may, None);
    assert_eq!(r.periods[0].measures.get(Measure::TimeBankBalance).0, used);
}

#[tokio::test]
async fn deleted_person_leaves_a_time_bank_tombstone() {
    let (_pg, pool) = db().await;
    anna_with_time_off(&pool).await;
    settlement::process_next(&pool, TODAY).await.unwrap();

    let mut conn = pool.acquire().await.unwrap();
    copies::forget_persons(&mut conn, &[id(ANNA)])
        .await
        .unwrap();

    let sent = outbox(&pool).await;
    assert_eq!(sent.len(), 2);
    assert_eq!(sent[1], None);
    let left: i64 = sqlx::query_scalar(
        "SELECT (SELECT count(*) FROM time_bank) + (SELECT count(*) FROM time_bank_periods)",
    )
    .fetch_one(&pool)
    .await
    .unwrap();
    assert_eq!(left, 0);
}

#[tokio::test]
async fn new_policy_version_marks_every_person_for_recalculation() {
    let (_pg, pool) = db().await;
    anna_with_time_off(&pool).await;
    employment(&pool, PersonId(id(2)), id(12), id(ROOT)).await;
    settlement::process_next(&pool, TODAY).await.unwrap();

    let version = adapters::policies::Version {
        valid_from: date(2026, 6, 1),
        content: sample_policy(true),
    };
    adapters::policies::add_version(&pool, id(POLICY), &version)
        .await
        .unwrap()
        .unwrap();
    let dirty: Vec<uuid::Uuid> =
        sqlx::query_scalar("SELECT person_id FROM dirty_persons ORDER BY person_id")
            .fetch_all(&pool)
            .await
            .unwrap();
    assert_eq!(dirty, [id(ANNA), id(2)]);
}
