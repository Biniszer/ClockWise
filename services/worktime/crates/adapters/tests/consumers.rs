#![allow(clippy::unwrap_used, reason = "integration test")]

#[allow(dead_code, reason = "shared test helpers, only policies used here")]
#[path = "common/mod.rs"]
mod helpers;

use std::time::Duration;

use adapters::consumers::{
    self, ATTENDANCE_EVENTS, DEPARTMENTS, EMPLOYMENTS, HOLIDAYS, IDENTITIES, PERSONS,
    ROLE_ASSIGNMENTS, ROLES,
};
use adapters::proto::clockwise::attendance::v1 as att;
use adapters::proto::clockwise::common::v1 as common;
use adapters::proto::clockwise::organization::v1 as org;
use axum::Router;
use axum::body::Body;
use axum::http::{Request, StatusCode};
use engine::{DateRange, PersonId};
use infra::auth::Resolved;
use infra::events::{self, Event, Relay};
use jiff::civil::{Date, date};
use prost::Message;
use sqlx::PgPool;
use sqlx::postgres::PgPoolOptions;
use testcontainers_modules::postgres::Postgres;
use testcontainers_modules::testcontainers::core::{IntoContainerPort, WaitFor};
use testcontainers_modules::testcontainers::runners::AsyncRunner;
use testcontainers_modules::testcontainers::{ContainerAsync, GenericImage, ImageExt};
use tower::ServiceExt;
use uuid::Uuid;

struct Env {
    pg: ContainerAsync<Postgres>,
    redpanda: ContainerAsync<GenericImage>,
    brokers: events::Kafka,
}

async fn env() -> Env {
    let port = std::net::TcpListener::bind("127.0.0.1:0")
        .unwrap()
        .local_addr()
        .unwrap()
        .port();
    let redpanda = GenericImage::new("redpandadata/redpanda", "v26.2.6")
        .with_wait_for(WaitFor::message_on_stderr("Successfully started Redpanda"))
        .with_mapped_port(port, 9092.tcp())
        .with_cmd([
            "redpanda".to_owned(),
            "start".to_owned(),
            "--mode=dev-container".to_owned(),
            "--smp=1".to_owned(),
            "--kafka-addr=0.0.0.0:9092".to_owned(),
            format!("--advertise-kafka-addr=127.0.0.1:{port}"),
        ])
        .start()
        .await
        .unwrap();
    let pg = Postgres::default().with_tag("18.6").start().await.unwrap();
    Env {
        pg,
        redpanda,
        brokers: events::Kafka::without_password(&format!("127.0.0.1:{port}")),
    }
}

impl Env {
    async fn database(&self, name: &str) -> PgPool {
        let port = self.pg.get_host_port_ipv4(5432).await.unwrap();
        let url = |db: &str| format!("postgres://postgres:postgres@127.0.0.1:{port}/{db}");
        let admin = PgPool::connect(&url("postgres")).await.unwrap();
        sqlx::raw_sql(sqlx::AssertSqlSafe(format!("CREATE DATABASE {name}")))
            .execute(&admin)
            .await
            .unwrap();
        let pool = PgPoolOptions::new().connect(&url(name)).await.unwrap();
        adapters::MIGRATOR.run(&pool).await.unwrap();
        sqlx::raw_sql(events::SCHEMA).execute(&pool).await.unwrap();
        pool
    }
}

fn pb(d: Date) -> Option<common::Date> {
    Some(common::Date {
        year: i32::from(d.year()),
        month: i32::from(d.month()),
        day: i32::from(d.day()),
    })
}

async fn publish(pool: &PgPool, topic: &str, key: &str, payload: Option<Vec<u8>>) {
    let mut tx = pool.begin().await.unwrap();
    let e = Event {
        topic: topic.to_owned(),
        event_type: "clockwise.organization.test.v1".to_owned(),
        source: "test".to_owned(),
        key: key.as_bytes().to_vec(),
        id: Uuid::now_v7(),
        payload,
    };
    events::enqueue(&mut tx, &e).await.unwrap();
    tx.commit().await.unwrap();
}

async fn relay_all(pool: &PgPool, brokers: &events::Kafka) {
    let relay = Relay {
        pool: pool.clone(),
        producer: events::producer(brokers).unwrap(),
    };
    let (stop, stopped) = tokio::sync::oneshot::channel::<()>();
    let task = tokio::spawn(async move {
        relay
            .run(async {
                let _ = stopped.await;
            })
            .await;
    });
    eventually("an empty outbox", async || {
        sqlx::query_scalar::<_, i64>("SELECT count(*) FROM outbox")
            .fetch_one(pool)
            .await
            .unwrap()
            == 0
    })
    .await;
    let _ = stop.send(());
    task.await.unwrap();
}

async fn eventually(what: &str, mut ok: impl AsyncFnMut() -> bool) {
    let deadline = tokio::time::Instant::now() + Duration::from_secs(30);
    while tokio::time::Instant::now() < deadline {
        if ok().await {
            return;
        }
        tokio::time::sleep(Duration::from_millis(50)).await;
    }
    panic!("timed out waiting for {what}");
}

struct Organization {
    person: Uuid,
    employment: Uuid,
    root: Uuid,
    production: Uuid,
    warehouse: Uuid,
}

const ORG: Organization = Organization {
    person: Uuid::from_u128(1),
    employment: Uuid::from_u128(2),
    root: Uuid::from_u128(10),
    production: Uuid::from_u128(11),
    warehouse: Uuid::from_u128(12),
};

fn department(id: Uuid, parent: Option<Uuid>, zone: Option<&str>) -> Vec<u8> {
    org::Department {
        id: id.to_string(),
        name: id.to_string(),
        start_date: pb(date(2025, 1, 1)),
        parent: vec![org::ParentEntry {
            from: pb(date(2025, 1, 1)),
            parent_id: parent.map(|p| p.to_string()),
        }],
        time_zone: vec![org::TimeZoneEntry {
            from: pb(date(2025, 1, 1)),
            time_zone: zone.map(str::to_owned),
        }],
        version: 1,
    }
    .encode_to_vec()
}

fn employment(version: i64, moved: bool) -> Vec<u8> {
    let mut departments = vec![org::DepartmentEntry {
        from: pb(date(2026, 1, 1)),
        department_id: ORG.production.to_string(),
    }];
    if moved {
        departments.push(org::DepartmentEntry {
            from: pb(date(2026, 2, 15)),
            department_id: ORG.warehouse.to_string(),
        });
    }
    org::Employment {
        id: ORG.employment.to_string(),
        person_id: ORG.person.to_string(),
        start_date: pb(date(2026, 1, 1)),
        end_date: pb(date(2026, 12, 31)),
        department: departments,
        fte: vec![org::FteEntry {
            from: pb(date(2026, 1, 1)),
            fte: Some(common::Fte {
                numerator: 1,
                denominator: 1,
            }),
        }],
        full_time_norm: vec![org::FullTimeNormEntry {
            from: pb(date(2026, 1, 1)),
            daily_minutes: 480,
            weekly_minutes: 2400,
        }],
        additional_hours_threshold: vec![org::ThresholdEntry {
            from: pb(date(2026, 1, 1)),
            minutes: None,
        }],
        version,
    }
    .encode_to_vec()
}

fn holidays(year: i16, version: i64, days: &[Date]) -> Vec<u8> {
    org::Holidays {
        year: i32::from(year),
        days: days
            .iter()
            .map(|d| org::Holiday {
                date: pb(*d),
                name: "x".to_owned(),
                ..Default::default()
            })
            .collect(),
        version,
    }
    .encode_to_vec()
}

fn holidays_2026() -> Vec<Date> {
    [
        (1, 1),
        (1, 6),
        (4, 5),
        (4, 6),
        (5, 1),
        (5, 3),
        (5, 24),
        (6, 4),
        (8, 15),
        (11, 1),
        (11, 11),
        (12, 24),
        (12, 25),
        (12, 26),
    ]
    .into_iter()
    .map(|(m, d)| date(2026, m, d))
    .collect()
}

async fn publish_organization(pool: &PgPool) {
    publish(pool, ATTENDANCE_EVENTS, &Uuid::nil().to_string(), None).await;
    let person = org::Person {
        id: ORG.person.to_string(),
        first_name: "Anna".to_owned(),
        last_name: "Nowak".to_owned(),
        version: 1,
        ..Default::default()
    };
    publish(
        pool,
        PERSONS,
        &ORG.person.to_string(),
        Some(person.encode_to_vec()),
    )
    .await;
    for (id, parent, zone) in [
        (ORG.root, None, Some("Europe/Warsaw")),
        (ORG.production, Some(ORG.root), None),
        (ORG.warehouse, Some(ORG.root), None),
    ] {
        publish(
            pool,
            DEPARTMENTS,
            &id.to_string(),
            Some(department(id, parent, zone)),
        )
        .await;
    }
    let key = ORG.employment.to_string();
    publish(pool, EMPLOYMENTS, &key, Some(employment(1, false))).await;
    publish(pool, EMPLOYMENTS, &key, Some(employment(3, true))).await;
    publish(pool, EMPLOYMENTS, &key, Some(employment(2, false))).await;
    let past = [date(2025, 1, 1)];
    publish(pool, HOLIDAYS, "2025", Some(holidays(2025, 1, &past))).await;
    let full = holidays_2026();
    let without_eve: Vec<_> = full
        .iter()
        .copied()
        .filter(|d| *d != date(2026, 12, 24))
        .collect();
    publish(pool, HOLIDAYS, "2026", Some(holidays(2026, 1, &full))).await;
    publish(
        pool,
        HOLIDAYS,
        "2026",
        Some(holidays(2026, 2, &without_eve)),
    )
    .await;
    publish(pool, HOLIDAYS, "2026", Some(holidays(2026, 1, &full))).await;
    for (version, subject) in [(2, "sub-new"), (1, "sub-old")] {
        let identities = org::Identities {
            person_id: ORG.person.to_string(),
            subjects: vec![subject.to_owned()],
            version,
            blocked: false,
        };
        publish(
            pool,
            IDENTITIES,
            &ORG.person.to_string(),
            Some(identities.encode_to_vec()),
        )
        .await;
    }
}

async fn status(router: &Router, uri: &str) -> StatusCode {
    router
        .clone()
        .oneshot(Request::get(uri).body(Body::empty()).unwrap())
        .await
        .unwrap()
        .status()
}

fn api(pool: &PgPool, checks: Vec<infra::health::Check>) -> Router {
    let mut all = vec![infra::health::database(pool.clone())];
    all.extend(checks);
    infra::health::router(all).merge(adapters::http::trusted_router(pool.clone()))
}

async fn copies(pool: &PgPool) -> Vec<String> {
    sqlx::query_scalar(
        "SELECT x FROM (
            SELECT 'p ' || id || ' ' || version AS x FROM persons_copy
            UNION ALL SELECT 'd ' || id || ' ' || version || ' ' || data FROM departments_copy
            UNION ALL SELECT 'e ' || id || ' ' || person_id || ' ' || version || ' ' || data FROM employments_copy
            UNION ALL SELECT 'h ' || date || ' ' || version FROM holidays_copy
            UNION ALL SELECT 'i ' || person_id || ' ' || version || ' ' || subjects::text FROM identities_copy
            UNION ALL SELECT 'r ' || id || ' ' || version || ' ' || permissions::text FROM roles_copy
            UNION ALL SELECT 'a ' || id || ' ' || version || ' ' || scope::text FROM role_assignments_copy
         ) t ORDER BY x",
    )
    .fetch_all(pool)
    .await
    .unwrap()
}

async fn caught_up(pool: &PgPool, brokers: &events::Kafka) -> Vec<String> {
    let (stop_tx, stop) = tokio::sync::watch::channel(false);
    let (checks, tasks) = consumers::start(pool, brokers, &stop);
    let router = api(pool, checks);
    eventually("caught up copies", async || {
        status(&router, "/readyz").await == StatusCode::OK
    })
    .await;
    let snapshot = copies(pool).await;
    let _ = stop_tx.send(true);
    for t in tasks {
        t.await.unwrap();
    }
    snapshot
}

#[tokio::test]
async fn organization_events_build_the_copies() {
    let env = env().await;
    let pool = env.database("live").await;
    let router = api(&pool, vec![]);
    let calculation = format!(
        "/v1/persons/{}/calculation?from=2026-01-01&to=2026-01-31",
        ORG.person
    );
    assert_eq!(status(&router, &calculation).await, StatusCode::NOT_FOUND);

    publish_organization(&pool).await;
    relay_all(&pool, &env.brokers).await;
    caught_up(&pool, &env.brokers).await;

    assert_eq!(status(&router, &calculation).await, StatusCode::OK);
    let (version, data): (i64, serde_json::Value) =
        sqlx::query_as("SELECT version, data FROM employments_copy WHERE id = $1")
            .bind(ORG.employment)
            .fetch_one(&pool)
            .await
            .unwrap();
    assert_eq!(version, 3);
    assert_eq!(
        data["department"],
        serde_json::json!([
            {"from": "2026-01-01", "until": "2026-02-14", "value": ORG.production},
            {"from": "2026-02-15", "until": "2026-12-31", "value": ORG.warehouse},
        ])
    );
    assert_eq!(
        data["additionalHoursThreshold"][0]["value"],
        serde_json::Value::Null
    );

    let range = DateRange {
        start: date(2026, 1, 1),
        end: date(2026, 1, 31),
    };
    let loaded = adapters::load(&pool, &[PersonId(ORG.person)], range)
        .await
        .unwrap();
    assert_eq!(loaded[0].input.time_zone.iana_name(), Some("Europe/Warsaw"));

    let days: Vec<Date> =
        sqlx::query_scalar::<_, jiff_sqlx::Date>("SELECT date FROM holidays_copy ORDER BY date")
            .fetch_all(&pool)
            .await
            .unwrap()
            .into_iter()
            .map(jiff_sqlx::Date::to_jiff)
            .collect();
    assert_eq!(days.len(), 14);
    assert!(days.contains(&date(2025, 1, 1)));
    assert!(!days.contains(&date(2026, 12, 24)));

    let persons: i64 = sqlx::query_scalar("SELECT count(*) FROM persons_copy")
        .fetch_one(&pool)
        .await
        .unwrap();
    assert_eq!(persons, 1);

    assert_eq!(
        adapters::copies::resolve_subject(&pool, "sub-new")
            .await
            .unwrap(),
        Resolved::Person(ORG.person)
    );
    assert_eq!(
        adapters::copies::resolve_subject(&pool, "sub-old")
            .await
            .unwrap(),
        Resolved::Unknown
    );
    let mut conn = pool.acquire().await.unwrap();
    adapters::copies::upsert_identities(
        &mut conn,
        &[adapters::copies::Versioned {
            version: 3,
            value: adapters::copies::Identities {
                person: PersonId(ORG.person),
                subjects: vec!["sub-new".to_owned()],
                blocked: true,
            },
        }],
    )
    .await
    .unwrap();
    drop(conn);
    assert_eq!(
        adapters::copies::resolve_subject(&pool, "sub-new")
            .await
            .unwrap(),
        Resolved::Blocked
    );

    let (kept, dropped, assignment) = (
        Uuid::from_u128(30),
        Uuid::from_u128(31),
        Uuid::from_u128(32),
    );
    for role in [kept, dropped] {
        let r = org::Role {
            id: role.to_string(),
            name: "r".to_owned(),
            permissions: vec!["measures.read".to_owned()],
            version: 1,
        };
        publish(&pool, ROLES, &role.to_string(), Some(r.encode_to_vec())).await;
    }
    let a = org::RoleAssignment {
        id: assignment.to_string(),
        employment_id: ORG.employment.to_string(),
        person_id: Some(ORG.person.to_string()),
        role_id: kept.to_string(),
        scope: Some(org::Scope {
            kind: Some(org::scope::Kind::Organization(org::OrganizationScope {})),
        }),
        version: 1,
    };
    publish(
        &pool,
        ROLE_ASSIGNMENTS,
        &assignment.to_string(),
        Some(a.encode_to_vec()),
    )
    .await;
    publish(&pool, ROLES, &dropped.to_string(), None).await;
    publish(&pool, ROLE_ASSIGNMENTS, &assignment.to_string(), None).await;
    publish(&pool, EMPLOYMENTS, &ORG.employment.to_string(), None).await;
    publish(&pool, IDENTITIES, &ORG.person.to_string(), None).await;
    publish(&pool, PERSONS, &ORG.person.to_string(), None).await;
    relay_all(&pool, &env.brokers).await;
    let incremental = caught_up(&pool, &env.brokers).await;
    for (table, left) in [
        ("persons_copy", 0),
        ("employments_copy", 0),
        ("identities_copy", 0),
        ("role_assignments_copy", 0),
        ("roles_copy", 1),
    ] {
        let n: i64 =
            sqlx::query_scalar(sqlx::AssertSqlSafe(format!("SELECT count(*) FROM {table}")))
                .fetch_one(&pool)
                .await
                .unwrap();
        assert_eq!(n, left, "{table}");
    }

    let replayed = env.database("replayed").await;
    assert_eq!(caught_up(&replayed, &env.brokers).await, incremental);
}

#[tokio::test]
async fn readiness_waits_for_copies_and_survives_broker_loss() {
    let env = env().await;
    let pool = env.database("ready").await;
    publish_organization(&pool).await;
    relay_all(&pool, &env.brokers).await;

    let (_stop_tx, stop) = tokio::sync::watch::channel(false);
    let (checks, _tasks) = consumers::start(&pool, &env.brokers, &stop);
    let router = api(&pool, checks);
    assert_eq!(
        status(&router, "/readyz").await,
        StatusCode::SERVICE_UNAVAILABLE
    );
    eventually("readiness", async || {
        status(&router, "/readyz").await == StatusCode::OK
    })
    .await;

    env.redpanda.stop().await.unwrap();
    let calculation = format!(
        "/v1/persons/{}/calculation?from=2026-01-01&to=2026-01-31",
        ORG.person
    );
    assert_eq!(status(&router, "/readyz").await, StatusCode::OK);
    assert_eq!(status(&router, &calculation).await, StatusCode::OK);
}

fn punch(
    id: Uuid,
    at: jiff::Timestamp,
    kind: att::AttendanceEventKind,
    flags: &[att::AttendanceFlag],
    version: i64,
) -> Vec<u8> {
    att::AttendanceEvent {
        id: id.to_string(),
        person_id: ORG.person.to_string(),
        kind: kind as i32,
        at: Some(prost_types::Timestamp {
            seconds: at.as_second(),
            nanos: 0,
        }),
        received_at: Some(prost_types::Timestamp {
            seconds: at.as_second(),
            nanos: 0,
        }),
        source: att::AttendanceSource::Kiosk as i32,
        flags: flags.iter().map(|f| *f as i32).collect(),
        version,
        ..Default::default()
    }
    .encode_to_vec()
}

async fn attendance_copy(pool: &PgPool) -> Vec<String> {
    sqlx::query_scalar(
        "SELECT id || ' ' || at || ' ' || kind || ' ' || uncertain || ' ' || remote || ' ' || version
         FROM attendance_events_copy ORDER BY id",
    )
    .fetch_all(pool)
    .await
    .unwrap()
}

#[tokio::test]
async fn attendance_events_build_the_attendance_copy() {
    use att::{AttendanceEventKind as K, AttendanceFlag as F};
    let env = env().await;
    let pool = env.database("punches").await;
    publish_organization(&pool).await;
    let ts = |s: &str| s.parse::<jiff::Timestamp>().unwrap();
    let [arrival, departure, revoked, gone, broken] =
        std::array::from_fn(|i| Uuid::from_u128(100 + i as u128));
    let events = [
        (
            arrival,
            punch(arrival, ts("2026-01-12T07:00:00Z"), K::In, &[], 1),
        ),
        (
            departure,
            punch(
                departure,
                ts("2026-01-12T15:00:00Z"),
                K::Out,
                &[F::Drift, F::MultiDevice],
                1,
            ),
        ),
        (
            revoked,
            punch(
                revoked,
                ts("2026-01-13T07:00:00Z"),
                K::In,
                &[F::BadgeRevoked],
                2,
            ),
        ),
        (
            revoked,
            punch(revoked, ts("2026-01-13T07:00:00Z"), K::In, &[], 1),
        ),
        (gone, punch(gone, ts("2026-01-14T07:00:00Z"), K::In, &[], 1)),
        (
            broken,
            punch(broken, ts("2026-01-15T07:00:00Z"), K::Unspecified, &[], 1),
        ),
    ];
    for (id, payload) in events {
        publish(&pool, ATTENDANCE_EVENTS, &id.to_string(), Some(payload)).await;
    }
    publish(&pool, ATTENDANCE_EVENTS, &gone.to_string(), None).await;
    relay_all(&pool, &env.brokers).await;
    caught_up(&pool, &env.brokers).await;

    let copy = attendance_copy(&pool).await;
    assert_eq!(copy.len(), 3, "{copy:?}");
    assert!(
        copy[0].starts_with(&format!(
            "{arrival} 2026-01-12 07:00:00+00 in false false 1"
        )),
        "{copy:?}"
    );
    assert!(copy[1].ends_with("out false false 1"), "{copy:?}");
    assert!(copy[2].ends_with("in true false 2"), "{copy:?}");

    let range = DateRange {
        start: date(2026, 1, 12),
        end: date(2026, 1, 12),
    };
    let loaded = adapters::load(&pool, &[PersonId(ORG.person)], range)
        .await
        .unwrap();
    let day = loaded[0].calculate(range, None);
    let ids: Vec<Uuid> = loaded[0]
        .input
        .attendance_events
        .iter()
        .map(|e| e.id.0)
        .collect();
    assert!(
        ids.contains(&arrival) && ids.contains(&departure) && !ids.contains(&gone),
        "{ids:?}"
    );
    assert!(!day.segments.is_empty(), "{day:?}");

    let replayed = env.database("punches_replayed").await;
    caught_up(&replayed, &env.brokers).await;
    assert_eq!(attendance_copy(&replayed).await, copy);
}

async fn publish_punches(pool: &PgPool) -> [Uuid; 2] {
    use att::AttendanceEventKind as K;
    let ts = |s: &str| s.parse::<jiff::Timestamp>().unwrap();
    let [arrival, departure] = std::array::from_fn(|i| Uuid::from_u128(200 + i as u128));
    for (id, at, kind) in [
        (arrival, "2026-01-12T07:00:00Z", K::In),
        (departure, "2026-01-12T15:00:00Z", K::Out),
    ] {
        publish(
            pool,
            ATTENDANCE_EVENTS,
            &id.to_string(),
            Some(punch(id, ts(at), kind, &[], 1)),
        )
        .await;
    }
    [arrival, departure]
}

async fn rebuilding(pool: &PgPool) -> i64 {
    sqlx::query_scalar("SELECT count(*) FROM consumer_rebuilds")
        .fetch_one(pool)
        .await
        .unwrap()
}

#[tokio::test]
async fn reset_after_broker_replacement_rebuilds_copies_and_removes_orphans() {
    let old = env().await;
    let pool = old.database("rebuild").await;
    publish_organization(&pool).await;
    publish_punches(&pool).await;
    relay_all(&pool, &old.brokers).await;
    let organization = caught_up(&pool, &old.brokers).await;
    let punches = attendance_copy(&pool).await;
    let range = DateRange {
        start: date(2026, 1, 12),
        end: date(2026, 1, 12),
    };
    let measured = async |pool: &PgPool| {
        let loaded = adapters::load(pool, &[PersonId(ORG.person)], range)
            .await
            .unwrap();
        format!("{:?}", loaded[0].calculate(range, None))
    };
    let before = measured(&pool).await;
    let orphan = Uuid::from_u128(299);
    sqlx::query(
        "INSERT INTO attendance_events_copy (id, person_id, at, kind, uncertain, remote, version)
         VALUES ($1, $2, '2026-01-12T10:00:00Z', 'out', false, false, 1)",
    )
    .bind(orphan)
    .bind(ORG.person)
    .execute(&pool)
    .await
    .unwrap();

    let new = env().await;
    let owner = new.database("owner").await;
    publish_organization(&owner).await;
    publish_punches(&owner).await;
    relay_all(&owner, &new.brokers).await;
    let replayed = [
        PERSONS,
        DEPARTMENTS,
        EMPLOYMENTS,
        HOLIDAYS,
        IDENTITIES,
        ATTENDANCE_EVENTS,
    ];
    for topic in replayed {
        events::reset_offsets(&pool, &new.brokers, topic, false)
            .await
            .unwrap();
    }
    let (stop_tx, stop) = tokio::sync::watch::channel(false);
    let (checks, tasks) = consumers::start(&pool, &new.brokers, &stop);
    let router = api(&pool, checks);
    eventually("readiness during the rebuild", async || {
        status(&router, "/readyz").await == StatusCode::OK
    })
    .await;
    eventually("finished rebuilds", async || rebuilding(&pool).await == 0).await;
    let _ = stop_tx.send(true);
    for t in tasks {
        t.await.unwrap();
    }

    assert_eq!(copies(&pool).await, organization);
    assert_eq!(attendance_copy(&pool).await, punches);
    assert_eq!(measured(&pool).await, before);
    let stale: i64 = sqlx::query_scalar(
        "SELECT count(*) FROM consumer_offsets WHERE topic = ANY($1) AND next_offset > 100",
    )
    .bind(replayed)
    .fetch_one(&pool)
    .await
    .unwrap();
    assert_eq!(stale, 0);
}

#[tokio::test]
async fn pt05_punch_outside_partitions_goes_to_dlq_and_newer_version_stays_in_place() {
    use att::AttendanceEventKind as K;
    let env = env().await;
    let pool = env.database("punches_window").await;
    publish_organization(&pool).await;
    let ts = |s: &str| s.parse::<jiff::Timestamp>().unwrap();
    let [outside, updated, after] = std::array::from_fn(|i| Uuid::from_u128(200 + i as u128));
    let at = ts("2026-01-12T07:00:00Z");
    let events = [
        (
            outside,
            punch(outside, ts("2031-03-01T07:00:00Z"), K::In, &[], 1),
        ),
        (updated, punch(updated, at, K::In, &[], 1)),
        (updated, punch(updated, at, K::Out, &[], 2)),
        (
            after,
            punch(after, ts("2026-01-12T15:00:00Z"), K::Out, &[], 1),
        ),
    ];
    for (id, payload) in events {
        publish(&pool, ATTENDANCE_EVENTS, &id.to_string(), Some(payload)).await;
    }
    relay_all(&pool, &env.brokers).await;
    caught_up(&pool, &env.brokers).await;

    let copy = attendance_copy(&pool).await;
    assert_eq!(
        copy,
        [
            format!("{updated} 2026-01-12 07:00:00+00 out false false 2"),
            format!("{after} 2026-01-12 15:00:00+00 out false false 1"),
        ],
    );
}

async fn notifications(pool: &PgPool) -> std::sync::Arc<std::sync::Mutex<Vec<String>>> {
    let seen = std::sync::Arc::new(std::sync::Mutex::new(Vec::new()));
    let mut listener = sqlx::postgres::PgListener::connect_with(pool)
        .await
        .unwrap();
    listener.listen("person_changed").await.unwrap();
    let sink = seen.clone();
    tokio::spawn(async move {
        while let Ok(n) = listener.recv().await {
            sink.lock().unwrap().push(n.payload().to_owned());
        }
    });
    seen
}

async fn run_until(pool: &PgPool, brokers: &events::Kafka, done: impl AsyncFnMut() -> bool) {
    let (stop_tx, stop) = tokio::sync::watch::channel(false);
    let (checks, tasks) = consumers::start(pool, brokers, &stop);
    let router = api(pool, checks);
    eventually("caught up copies", async || {
        status(&router, "/readyz").await == StatusCode::OK
    })
    .await;
    eventually("the expected state", done).await;
    tokio::time::sleep(Duration::from_millis(300)).await;
    let _ = stop_tx.send(true);
    for t in tasks {
        t.await.unwrap();
    }
}

#[tokio::test]
async fn s01_s04_only_live_batches_notify_person_changes() {
    use att::AttendanceEventKind as K;
    let env = env().await;
    let pool = env.database("changes").await;
    publish_organization(&pool).await;
    publish_punches(&pool).await;
    relay_all(&pool, &env.brokers).await;
    let seen = notifications(&pool).await;

    run_until(&pool, &env.brokers, async || {
        attendance_copy(&pool).await.len() == 2
    })
    .await;
    assert!(seen.lock().unwrap().is_empty(), "replay notified");

    let (stop_tx, stop) = tokio::sync::watch::channel(false);
    let (checks, tasks) = consumers::start(&pool, &env.brokers, &stop);
    let router = api(&pool, checks);
    eventually("caught up copies", async || {
        status(&router, "/readyz").await == StatusCode::OK
    })
    .await;
    let late = Uuid::from_u128(210);
    let at = "2026-01-13T07:00:00Z".parse::<jiff::Timestamp>().unwrap();
    publish(
        &pool,
        ATTENDANCE_EVENTS,
        &late.to_string(),
        Some(punch(late, at, K::In, &[], 1)),
    )
    .await;
    publish(
        &pool,
        EMPLOYMENTS,
        &ORG.employment.to_string(),
        Some(employment(5, false)),
    )
    .await;
    relay_all(&pool, &env.brokers).await;
    eventually("live notifications", async || {
        seen.lock().unwrap().len() >= 2
    })
    .await;
    let _ = stop_tx.send(true);
    for t in tasks {
        t.await.unwrap();
    }
    assert!(
        seen.lock()
            .unwrap()
            .iter()
            .all(|p| *p == ORG.person.to_string())
    );

    seen.lock().unwrap().clear();
    for topic in [ATTENDANCE_EVENTS, EMPLOYMENTS] {
        events::reset_offsets(&pool, &env.brokers, topic, false)
            .await
            .unwrap();
    }
    run_until(&pool, &env.brokers, async || rebuilding(&pool).await == 0).await;
    assert!(seen.lock().unwrap().is_empty(), "rebuild notified");
}

fn plan_may(version: i64, start: &str, end: &str) -> Vec<u8> {
    use adapters::proto::clockwise::schedules::v1 as sch;
    let ts = |s: &str| {
        let t = s.parse::<jiff::Timestamp>().unwrap();
        Some(prost_types::Timestamp {
            seconds: t.as_second(),
            nanos: 0,
        })
    };
    sch::PlanMonth {
        employment_id: ORG.employment.to_string(),
        person_id: ORG.person.to_string(),
        month: pb(date(2026, 5, 1)),
        days: vec![sch::DayPlan {
            date: pb(date(2026, 5, 11)),
            day_type: sch::DayType::Work as i32,
            shifts: vec![sch::Shift {
                start: ts(start),
                end: ts(end),
                break_minutes: Some(15),
            }],
        }],
        version,
    }
    .encode_to_vec()
}

fn absence(
    id: Uuid,
    version: i64,
    state: adapters::proto::clockwise::absences::v1::AbsenceState,
    behaviour: adapters::proto::clockwise::absences::v1::AbsenceBehaviour,
    span: adapters::proto::clockwise::absences::v1::absence::Span,
    for_date: Option<Date>,
) -> Vec<u8> {
    use adapters::proto::clockwise::absences::v1 as abs;
    abs::Absence {
        id: id.to_string(),
        employment_id: ORG.employment.to_string(),
        person_id: ORG.person.to_string(),
        type_id: Uuid::from_u128(400).to_string(),
        behaviour: behaviour as i32,
        span: Some(span),
        for_date: for_date.and_then(pb),
        state: state as i32,
        version,
    }
    .encode_to_vec()
}

async fn plans_and_absences(pool: &PgPool) -> Vec<String> {
    sqlx::query_scalar(
        "SELECT x FROM (
            SELECT 'p ' || employment_id || ' ' || month || ' ' || version || ' ' || encode(days, 'hex') AS x FROM plans_copy
            UNION ALL SELECT 'a ' || id || ' ' || dates || ' ' || version || ' ' || data FROM absences_copy
         ) t ORDER BY x",
    )
    .fetch_all(pool)
    .await
    .unwrap()
}

async fn consumed(pool: &PgPool, topic: &str) -> i64 {
    sqlx::query_scalar(
        "SELECT coalesce(sum(next_offset), 0)::int8 FROM consumer_offsets WHERE topic = $1",
    )
    .bind(topic)
    .fetch_one(pool)
    .await
    .unwrap()
}

#[tokio::test]
async fn pa01_pa09_plans_and_absences_build_the_copies() {
    use adapters::proto::clockwise::absences::v1::{
        AbsenceBehaviour as B, AbsenceState as S, DaySpan, HourSpan, absence::Span,
    };
    use att::AttendanceEventKind as K;
    use consumers::{ABSENCES, PLANS};
    let env = env().await;
    let pool = env.database("plans").await;
    helpers::policy(&pool, Uuid::from_u128(500), &helpers::sample_policy(true)).await;
    helpers::assign(
        &pool,
        "employment",
        ORG.employment,
        Some(Uuid::from_u128(500)),
        "2020-01-01",
    )
    .await;
    publish_organization(&pool).await;
    let ts = |s: &str| s.parse::<jiff::Timestamp>().unwrap();
    for (n, at, kind) in [
        (300, "2026-05-11T06:00:00Z", K::In),
        (301, "2026-05-11T14:00:00Z", K::Out),
    ] {
        let id = Uuid::from_u128(n);
        let payload = punch(id, ts(at), kind, &[], 1);
        publish(&pool, ATTENDANCE_EVENTS, &id.to_string(), Some(payload)).await;
    }
    relay_all(&pool, &env.brokers).await;
    let seen = notifications(&pool).await;
    let (stop_tx, stop) = tokio::sync::watch::channel(false);
    let (checks, tasks) = consumers::start(&pool, &env.brokers, &stop);
    let router = api(&pool, checks);
    eventually("caught up copies", async || {
        status(&router, "/readyz").await == StatusCode::OK
    })
    .await;
    let may = DateRange {
        start: date(2026, 5, 1),
        end: date(2026, 5, 31),
    };
    let measured = async || {
        let loaded = adapters::load(&pool, &[PersonId(ORG.person)], may)
            .await
            .unwrap();
        loaded[0].clone()
    };
    let without = format!("{:?}", measured().await.calculate(may, None));
    let mut published: i64 = 0;
    let send = async |topic: &str, key: &str, payload: Option<Vec<u8>>| {
        publish(&pool, topic, key, payload).await;
    };
    let wait_for = async |topic: &str, n: i64| {
        relay_all(&pool, &env.brokers).await;
        eventually(topic, async || consumed(&pool, topic).await >= n).await;
    };

    let plan_key = format!("{}:2026-05", ORG.employment);
    send(
        PLANS,
        &plan_key,
        Some(plan_may(1, "2026-05-11T06:00:00Z", "2026-05-11T14:00:00Z")),
    )
    .await;
    published += 1;
    wait_for(PLANS, published).await;
    let first = measured().await;
    assert_eq!(first.input.employments[0].plans.len(), 1);
    let planned = format!("{:?}", first.calculate(may, None));
    assert_ne!(planned, without, "PA-01 plan changes the result");

    send(
        PLANS,
        &plan_key,
        Some(plan_may(2, "2026-05-11T04:00:00Z", "2026-05-11T12:00:00Z")),
    )
    .await;
    send(
        PLANS,
        &plan_key,
        Some(plan_may(1, "2026-05-11T06:00:00Z", "2026-05-11T14:00:00Z")),
    )
    .await;
    published += 2;
    wait_for(PLANS, published).await;
    let second = measured().await;
    assert_eq!(
        second.input.employments[0].plans[0].shifts[0].start,
        ts("2026-05-11T04:00:00Z"),
        "PA-02 late version 1 keeps version 2"
    );
    assert_ne!(
        format!("{:?}", second.calculate(may, None)),
        planned,
        "PA-01"
    );

    let leave = Uuid::from_u128(401);
    let day = Span::Days(DaySpan {
        from: pb(date(2026, 5, 12)),
        to: pb(date(2026, 5, 12)),
    });
    send(
        ABSENCES,
        &leave.to_string(),
        Some(absence(leave, 1, S::Submitted, B::AnnualLeave, day, None)),
    )
    .await;
    wait_for(ABSENCES, 1).await;
    assert!(
        plans_and_absences(&pool)
            .await
            .iter()
            .all(|r| !r.starts_with("a ")),
        "PA-04 submitted"
    );
    let before_leave = format!("{:?}", measured().await.calculate(may, None));

    send(
        ABSENCES,
        &leave.to_string(),
        Some(absence(leave, 2, S::Approved, B::AnnualLeave, day, None)),
    )
    .await;
    send(
        ABSENCES,
        &leave.to_string(),
        Some(absence(leave, 1, S::Submitted, B::AnnualLeave, day, None)),
    )
    .await;
    wait_for(ABSENCES, 3).await;
    let approved = measured().await;
    assert_eq!(
        approved.input.employments[0].absences,
        [engine::Absence {
            id: engine::AbsenceId(leave),
            behaviour: engine::AbsenceBehaviour::AnnualLeave,
            span: engine::AbsenceSpan::Days(DateRange {
                start: date(2026, 5, 12),
                end: date(2026, 5, 12),
            }),
        }],
        "PA-04, PA-05"
    );
    assert_ne!(
        format!("{:?}", approved.calculate(may, None)),
        before_leave,
        "PA-04"
    );

    send(
        ABSENCES,
        &leave.to_string(),
        Some(absence(leave, 3, S::Cancelled, B::AnnualLeave, day, None)),
    )
    .await;
    wait_for(ABSENCES, 4).await;
    assert!(
        measured().await.input.employments[0].absences.is_empty(),
        "PA-04 cancelled"
    );
    assert_eq!(
        format!("{:?}", measured().await.calculate(may, None)),
        before_leave
    );

    let (hourly, compensation, broken, after) = (
        Uuid::from_u128(402),
        Uuid::from_u128(403),
        Uuid::from_u128(404),
        Uuid::from_u128(405),
    );
    let hours = Span::Hours(HourSpan {
        start: Some(prost_types::Timestamp {
            seconds: ts("2026-05-11T08:00:00Z").as_second(),
            nanos: 0,
        }),
        end: Some(prost_types::Timestamp {
            seconds: ts("2026-05-11T10:00:00Z").as_second(),
            nanos: 0,
        }),
    });
    let day = |d| {
        Span::Days(DaySpan {
            from: pb(date(2026, 5, d)),
            to: pb(date(2026, 5, d)),
        })
    };
    for (id, payload) in [
        (
            hourly,
            absence(hourly, 1, S::Approved, B::PaidAbsence, hours, None),
        ),
        (
            compensation,
            absence(
                compensation,
                1,
                S::Approved,
                B::DayOffCompensation,
                day(13),
                Some(date(2026, 5, 2)),
            ),
        ),
        (
            broken,
            absence(broken, 1, S::Approved, B::DayOffCompensation, day(14), None),
        ),
        (
            after,
            absence(after, 1, S::Approved, B::Sick, day(15), None),
        ),
    ] {
        send(ABSENCES, &id.to_string(), Some(payload)).await;
    }
    wait_for(ABSENCES, 8).await;
    let dates: String = sqlx::query_scalar("SELECT dates::text FROM absences_copy WHERE id = $1")
        .bind(hourly)
        .fetch_one(&pool)
        .await
        .unwrap();
    assert_eq!(dates, "[2026-05-10,2026-05-13)", "PA-06");
    let absences = measured().await.input.employments[0].absences.clone();
    assert!(
        absences.contains(&engine::Absence {
            id: engine::AbsenceId(hourly),
            behaviour: engine::AbsenceBehaviour::PaidAbsence,
            span: engine::AbsenceSpan::Hours {
                start: ts("2026-05-11T08:00:00Z"),
                end: ts("2026-05-11T10:00:00Z"),
            },
        }),
        "PA-06 {absences:?}"
    );
    assert!(
        absences.iter().any(|a| a.id.0 == compensation
            && a.behaviour
                == engine::AbsenceBehaviour::DayOffCompensation {
                    for_date: date(2026, 5, 2)
                }),
        "PA-07"
    );
    assert!(
        absences.iter().all(|a| a.id.0 != broken),
        "PA-07 without for_date"
    );
    assert!(
        absences.iter().any(|a| a.id.0 == after),
        "PA-07 offset past the broken record"
    );

    let notified = seen.lock().unwrap().len();
    assert!(notified >= 6, "live batches notify: {notified}");
    assert!(
        seen.lock()
            .unwrap()
            .iter()
            .all(|p| *p == ORG.person.to_string())
    );

    let incremental = plans_and_absences(&pool).await;
    send(PLANS, &plan_key, None).await;
    published += 1;
    wait_for(PLANS, published).await;
    let _ = stop_tx.send(true);
    for t in tasks {
        t.await.unwrap();
    }
    assert!(
        measured().await.input.employments[0].plans.is_empty(),
        "PA-03"
    );
    assert!(
        plans_and_absences(&pool)
            .await
            .iter()
            .all(|r| !r.starts_with("p ")),
        "PA-03"
    );

    let replayed = env.database("plans_replayed").await;
    let (stop_tx, stop) = tokio::sync::watch::channel(false);
    let (checks, tasks) = consumers::start(&replayed, &env.brokers, &stop);
    let router = api(&replayed, checks);
    assert_eq!(
        status(&router, "/readyz").await,
        StatusCode::SERVICE_UNAVAILABLE,
        "PA-08"
    );
    eventually("PA-08 readiness", async || {
        status(&router, "/readyz").await == StatusCode::OK
    })
    .await;
    let _ = stop_tx.send(true);
    for t in tasks {
        t.await.unwrap();
    }
    let expected: Vec<String> = incremental
        .into_iter()
        .filter(|r| !r.starts_with("p "))
        .collect();
    assert_eq!(plans_and_absences(&replayed).await, expected, "PA-09");
}

async fn closing_job(pool: &PgPool, id: Uuid) -> adapters::closings::Job {
    adapters::closings::job(pool, id).await.unwrap().unwrap().1
}

#[tokio::test]
async fn d033_closing_waits_until_the_copies_reach_the_offsets_seen_at_request() {
    let env = env().await;
    let pool = env.database("closing").await;
    adapters::closings::set_kafka(&env.brokers);
    publish_organization(&pool).await;
    relay_all(&pool, &env.brokers).await;

    let id = adapters::closings::request(
        &pool,
        Uuid::now_v7(),
        &[ORG.employment],
        date(2026, 1, 15),
        false,
    )
    .await
    .unwrap();
    let persons: i64 = sqlx::query_scalar(
        "SELECT (snapshot -> 'organization.persons' ->> '0')::bigint FROM closing_jobs WHERE id = $1",
    )
    .bind(id)
    .fetch_one(&pool)
    .await
    .unwrap();
    assert!(
        persons > 0,
        "the snapshot holds the end offsets of the consumed topics"
    );
    let job = closing_job(&pool, id).await;
    assert!(job.waiting_for_copies && !job.done, "{job:?}");
    let today = date(2026, 3, 1);
    assert_eq!(
        adapters::closings::process_jobs(&pool, today)
            .await
            .unwrap(),
        0,
        "no closing on stale copies"
    );

    run_until(&pool, &env.brokers, async || {
        !closing_job(&pool, id).await.waiting_for_copies
    })
    .await;
    assert_eq!(
        adapters::closings::process_jobs(&pool, today)
            .await
            .unwrap(),
        1
    );
    let job = closing_job(&pool, id).await;
    assert!(job.done && job.result.is_some(), "{job:?}");
}
