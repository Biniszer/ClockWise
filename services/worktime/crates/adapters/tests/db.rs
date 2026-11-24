#![allow(clippy::unwrap_used, reason = "integration test")]

#[allow(dead_code, reason = "helpers shared by several test binaries")]
mod common;

use adapters::copies::{self, PlanMonth, Versioned};
use common::*;
use engine::{
    AttendanceEvent, AttendanceEventId, AttendanceEventKind, DayPlan, DayType, EmploymentId,
    IssueKind, PersonId, Shift,
};
use jiff::civil::{self, date};
use jiff::tz::TimeZone;

#[tokio::test]
async fn older_version_never_overwrites_newer() {
    let (_pg, pool) = db().await;
    let person = PersonId(id(1));
    let at = |h| {
        date(2026, 3, 2)
            .at(h, 0, 0, 0)
            .to_zoned_datetime(TimeZone::UTC)
            .unwrap()
            .timestamp()
    };
    let event = |h| AttendanceEvent {
        id: AttendanceEventId(id(10)),
        at: at(h),
        kind: AttendanceEventKind::In,
        uncertain: false,
        remote: false,
    };
    let row = |version, h| Versioned {
        version,
        value: (person, event(h)),
    };
    let stored = || async {
        sqlx::query_scalar::<_, i64>("SELECT version FROM attendance_events_copy")
            .fetch_one(&pool)
            .await
            .unwrap()
    };

    copies::upsert_attendance_events(&pool, &[row(3, 6)])
        .await
        .unwrap();
    copies::upsert_attendance_events(&pool, &[row(2, 7)])
        .await
        .unwrap();
    assert_eq!(stored().await, 3);
    copies::upsert_attendance_events(&pool, &[row(4, 8)])
        .await
        .unwrap();
    assert_eq!(stored().await, 4);
}

#[tokio::test]
async fn employment_override_wins_and_department_without_policy_is_a_gap() {
    let (_pg, pool) = db().await;
    let (root, assigned, bare) = (id(100), id(101), id(102));
    department(&pool, root, None, Some("Europe/Warsaw")).await;
    department(&pool, assigned, Some(root), None).await;
    department(&pool, bare, Some(root), None).await;
    let (monthly, quarterly) = (sample_policy(true), sample_policy(false));
    policy(&pool, id(200), &monthly).await;
    policy(&pool, id(201), &quarterly).await;
    assign(&pool, "department", assigned, Some(id(200)), "2000-01-01").await;
    let (alice, bob) = (PersonId(id(1)), PersonId(id(2)));
    employment(&pool, alice, id(11), assigned).await;
    employment(&pool, bob, id(21), bare).await;
    assign(&pool, "employment", id(11), Some(id(201)), "2026-04-01").await;

    let loaded = adapters::load(
        &pool,
        &[alice, bob],
        range(date(2026, 3, 1), date(2026, 4, 30)),
    )
    .await
    .unwrap();

    let policy = &loaded[0].input.employments[0].policy;
    assert_eq!(policy.at(date(2026, 3, 31)), Some(&monthly));
    assert_eq!(policy.at(date(2026, 4, 1)), Some(&quarterly));
    assert!(loaded[1].input.employments[0].policy.0.is_empty());
}

#[tokio::test]
async fn department_without_policy_gives_no_policy_issue() {
    let (_pg, pool) = db().await;
    let (root, bare) = (id(100), id(102));
    department(&pool, root, None, Some("Europe/Warsaw")).await;
    department(&pool, bare, Some(root), None).await;
    let person = PersonId(id(1));
    employment(&pool, person, id(11), bare).await;
    let day = date(2026, 3, 2);
    let tz = TimeZone::get("Europe/Warsaw").unwrap();
    let at = |h| {
        day.at(h, 0, 0, 0)
            .to_zoned_datetime(tz.clone())
            .unwrap()
            .timestamp()
    };
    let plan = PlanMonth {
        employment: EmploymentId(id(11)),
        person,
        month: day.first_of_month(),
        days: vec![DayPlan {
            date: day,
            day_type: DayType::Work,
            shifts: vec![Shift {
                start: at(6),
                end: at(14),
                break_minutes: None,
            }],
        }],
    };
    copies::upsert_plans(&pool, &[v(plan)]).await.unwrap();

    let loaded = adapters::load(&pool, &[person], range(day, day))
        .await
        .unwrap();
    let result = engine::calculate(&loaded[0].input, range(day, day), None);

    assert!(
        result
            .issues
            .iter()
            .any(|i| i.kind == IssueKind::NoPolicy && i.blocks_closing)
    );
}

#[tokio::test]
async fn employments_in_different_zones_conflict() {
    let (_pg, pool) = db().await;
    let (warsaw, london) = (id(100), id(101));
    department(&pool, warsaw, None, Some("Europe/Warsaw")).await;
    department(&pool, london, None, Some("Europe/London")).await;
    let person = PersonId(id(1));
    employment(&pool, person, id(11), warsaw).await;
    employment(&pool, person, id(12), london).await;
    let r = range(date(2026, 3, 1), date(2026, 3, 31));

    let loaded = adapters::load(&pool, &[person], r).await.unwrap();

    assert_eq!(loaded[0].input.time_zone.iana_name(), Some("Europe/Warsaw"));
    assert_eq!(loaded[0].issues.len(), 1);
    assert_eq!(loaded[0].issues[0].kind, IssueKind::TimeZoneConflict);
    assert!(loaded[0].issues[0].blocks_closing);
}

#[tokio::test]
async fn night_shift_from_the_day_before_the_range_is_loaded() {
    let (_pg, pool) = db().await;
    department(&pool, id(100), None, Some("Europe/Warsaw")).await;
    let person = PersonId(id(1));
    employment(&pool, person, id(11), id(100)).await;
    let tz = TimeZone::get("Europe/Warsaw").unwrap();
    let event = |n, d: civil::Date, h, kind| {
        v((
            person,
            AttendanceEvent {
                id: AttendanceEventId(id(n)),
                at: d
                    .at(h, 0, 0, 0)
                    .to_zoned_datetime(tz.clone())
                    .unwrap()
                    .timestamp(),
                kind,
                uncertain: false,
                remote: false,
            },
        ))
    };
    let rows = [
        event(1, date(2025, 12, 31), 22, AttendanceEventKind::In),
        event(2, date(2026, 1, 1), 6, AttendanceEventKind::Out),
    ];
    copies::upsert_attendance_events(&pool, &rows)
        .await
        .unwrap();

    let loaded = adapters::load(&pool, &[person], range(date(2026, 1, 1), date(2026, 1, 31)))
        .await
        .unwrap();

    assert_eq!(loaded[0].input.attendance_events.len(), 2);
}

#[tokio::test]
async fn unknown_person_is_skipped() {
    let (_pg, pool) = db().await;
    let loaded = adapters::load(
        &pool,
        &[PersonId(id(9))],
        range(date(2026, 1, 1), date(2026, 1, 1)),
    )
    .await
    .unwrap();
    assert!(loaded.is_empty());
}

#[tokio::test]
async fn thousand_people_round_trip_through_the_database() {
    let (_pg, pool) = db().await;
    let people: Vec<_> = (0..1_000)
        .map(|i| {
            (
                synth::person_id(i),
                synth::generate(synth::DEFAULT_SEED, i, YEAR),
            )
        })
        .collect();
    let mut tx = pool.begin().await.unwrap();
    let refs: Vec<_> = people.iter().map(|(p, input)| (*p, input)).collect();
    adapters::fixtures::insert(&mut tx, &refs).await.unwrap();
    tx.commit().await.unwrap();
    let year = range(date(YEAR, 1, 1), date(YEAR, 12, 31));

    let ids: Vec<PersonId> = people.iter().map(|(p, _)| *p).collect();
    let loaded = adapters::load(&pool, &ids, year).await.unwrap();

    assert_eq!(loaded.len(), people.len());
    for ((person, generated), l) in people.iter().zip(&loaded) {
        assert_eq!(l.person, *person);
        assert!(l.issues.is_empty());
        assert_eq!(
            engine::calculate(&l.input, year, None),
            engine::calculate(generated, year, None),
            "person {person:?}"
        );
    }
}
