#![allow(clippy::unwrap_used, reason = "integration test")]

use adapters::copies::{
    self, Department, DepartmentData, Employment, EmploymentData, PlanMonth, Versioned,
};
use engine::{
    AttendanceEvent, AttendanceEventId, AttendanceEventKind, DateRange, DayPlan, DayType,
    EmploymentId, Fte, FullTimeNorm, IssueKind, Minutes, PersonId, PolicyVersion, Shift, Temporal,
};
use jiff::civil::{self, date};
use jiff::tz::TimeZone;
use sqlx::PgPool;
use sqlx::postgres::PgPoolOptions;
use testcontainers_modules::postgres::Postgres;
use testcontainers_modules::testcontainers::runners::AsyncRunner;
use testcontainers_modules::testcontainers::{ContainerAsync, ImageExt};
use uuid::Uuid;

const YEAR: i16 = 2026;

async fn db() -> (ContainerAsync<Postgres>, PgPool) {
    let pg = Postgres::default().with_tag("18.6").start().await.unwrap();
    let port = pg.get_host_port_ipv4(5432).await.unwrap();
    let pool = PgPoolOptions::new()
        .connect(&format!(
            "postgres://postgres:postgres@127.0.0.1:{port}/postgres"
        ))
        .await
        .unwrap();
    adapters::MIGRATOR.run(&pool).await.unwrap();
    (pg, pool)
}

fn id(n: u128) -> Uuid {
    Uuid::from_u128(n)
}

fn v<T>(value: T) -> Versioned<T> {
    Versioned { version: 1, value }
}

/// A policy from the generator, so the test does not restate every parameter.
fn sample_policy(monthly: bool) -> PolicyVersion {
    (0..)
        .flat_map(|i| synth::generate(synth::DEFAULT_SEED, i, YEAR).employments)
        .map(|e| e.policy.0[0].value.clone())
        .find(|p| (p.period.months == 1) == monthly)
        .unwrap()
}

async fn department(pool: &PgPool, id: Uuid, parent: Option<Uuid>, zone: Option<&str>) {
    let from = date(2000, 1, 1);
    let d = Department {
        id,
        data: DepartmentData {
            parent: Temporal::from(from, parent),
            time_zone: Temporal::from(from, zone.map(str::to_owned)),
        },
    };
    copies::upsert_departments(pool, &[v(d)]).await.unwrap();
}

async fn employment(pool: &PgPool, person: PersonId, employment: Uuid, department: Uuid) {
    let from = date(2020, 1, 1);
    copies::upsert_persons(pool, &[v(person)]).await.unwrap();
    let e = Employment {
        id: EmploymentId(employment),
        person,
        data: EmploymentData {
            department: Temporal::from(from, department),
            fte: Temporal::from(from, Fte::FULL),
            full_time_norm: Temporal::from(from, FullTimeNorm::default()),
            additional_hours_threshold: Temporal::from(from, Minutes(0)),
        },
    };
    copies::upsert_employments(pool, &[v(e)]).await.unwrap();
}

async fn policy(pool: &PgPool, policy: Uuid, content: &PolicyVersion) {
    sqlx::query("INSERT INTO policies (id, name, status) VALUES ($1, 'p', 'active')")
        .bind(policy)
        .execute(pool)
        .await
        .unwrap();
    sqlx::query(
        "INSERT INTO policy_versions (policy_id, valid_from, content) VALUES ($1, '2000-01-01', $2)",
    )
    .bind(policy)
    .bind(serde_json::to_value(content).unwrap())
    .execute(pool)
    .await
    .unwrap();
}

async fn assign(pool: &PgPool, kind: &str, target: Uuid, policy: Option<Uuid>, from: &str) {
    sqlx::query(
        "INSERT INTO policy_assignments (id, target_kind, target_id, policy_id, during)
         VALUES (gen_random_uuid(), $1, $2, $3, daterange($4::date, NULL))",
    )
    .bind(kind)
    .bind(target)
    .bind(policy)
    .bind(from)
    .execute(pool)
    .await
    .unwrap();
}

fn range(start: civil::Date, end: civil::Date) -> DateRange {
    DateRange { start, end }
}

#[tokio::test]
async fn older_version_never_overwrites_newer() {
    let (_pg, pool) = db().await;
    let person = PersonId(id(1));
    let at = |h| {
        date(2026, 3, 2)
            .at(h, 0, 0, 0)
            .to_zoned(TimeZone::UTC)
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
    let at = |h| day.at(h, 0, 0, 0).to_zoned(tz.clone()).unwrap().timestamp();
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
    let result = engine::calculate(&loaded[0].input, range(day, day));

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
                at: d.at(h, 0, 0, 0).to_zoned(tz.clone()).unwrap().timestamp(),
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

/// Brief 10: the database changes nothing — 1 000 people × year calculate as when generated in memory.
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
            engine::calculate(&l.input, year),
            engine::calculate(generated, year),
            "person {person:?}"
        );
    }
}
