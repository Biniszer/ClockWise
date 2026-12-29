#![allow(clippy::unwrap_used, reason = "integration test")]

#[allow(dead_code, reason = "helpers shared by several test binaries")]
mod common;

use adapters::copies::{self, Employment, EmploymentData, Role, RoleAssignment, Versioned};
use axum::Router;
use axum::body::Body;
use axum::http::{Request, StatusCode, header};
use common::{assign, db, department, id, policy, sample_policy, v};
use engine::{
    AttendanceEvent, AttendanceEventId, AttendanceEventKind, EmploymentId, Fte, FullTimeNorm,
    PersonId, Temporal, Validity,
};
use infra::scope::{DepartmentScope, Scope};
use jiff::civil::{Date, date};
use jiff::tz::TimeZone;
use serde_json::{Value, json};
use sqlx::PgPool;
use tower::ServiceExt;

const ROOT: u128 = 100;
const PRODUCTION: u128 = 101;
const WAREHOUSE: u128 = 102;
const ANNA: u128 = 1;
const PIOTR: u128 = 2;
const OLA: u128 = 3;
const STRANGER: u128 = 4;
const ADMIN: u128 = 5;

async fn employment(pool: &PgPool, person: u128, emp: u128, axis: Vec<(Date, Option<Date>, u128)>) {
    copies::upsert_persons(pool, &[v(PersonId(id(person)))])
        .await
        .unwrap();
    let start = axis[0].0;
    let department = Temporal(
        axis.into_iter()
            .map(|(from, until, d)| Validity {
                from,
                until,
                value: id(d),
            })
            .collect(),
    );
    let e = Employment {
        id: EmploymentId(id(emp)),
        person: PersonId(id(person)),
        data: EmploymentData {
            department,
            fte: Temporal::from(start, Fte::FULL),
            full_time_norm: Temporal::from(start, FullTimeNorm::default()),
            additional_hours_threshold: Temporal::from(start, None),
        },
    };
    copies::upsert_employments(pool, &[v(e)]).await.unwrap();
}

async fn grant(pool: &PgPool, assignment: u128, emp: u128, role: u128, scope: Scope) {
    let mut conn = pool.acquire().await.unwrap();
    let person = sqlx::query_scalar("SELECT person_id FROM employments_copy WHERE id = $1")
        .bind(id(emp))
        .fetch_optional(pool)
        .await
        .unwrap();
    copies::upsert_role_assignments(
        &mut conn,
        &[Versioned {
            version: 1,
            value: RoleAssignment {
                id: id(assignment),
                employment: id(emp),
                person,
                role: id(role),
                scope,
            },
        }],
    )
    .await
    .unwrap();
}

fn departments(ids: &[u128]) -> Scope {
    Scope::Departments {
        departments: ids
            .iter()
            .map(|d| DepartmentScope {
                department: id(*d),
                include_subtree: false,
            })
            .collect(),
    }
}

async fn setup() -> (impl Drop, PgPool) {
    let (pg, pool) = db().await;
    department(&pool, id(ROOT), None, Some("Europe/Warsaw")).await;
    department(&pool, id(PRODUCTION), Some(id(ROOT)), None).await;
    department(&pool, id(WAREHOUSE), Some(id(ROOT)), None).await;
    policy(&pool, id(200), &sample_policy(true)).await;
    for d in [PRODUCTION, WAREHOUSE] {
        assign(&pool, "department", id(d), Some(id(200)), "2000-01-01").await;
    }
    employment(
        &pool,
        ANNA,
        11,
        vec![
            (date(2026, 1, 1), Some(date(2026, 2, 14)), PRODUCTION),
            (date(2026, 2, 15), None, WAREHOUSE),
        ],
    )
    .await;
    employment(&pool, PIOTR, 12, vec![(date(2020, 1, 1), None, PRODUCTION)]).await;
    employment(&pool, OLA, 13, vec![(date(2020, 1, 1), None, WAREHOUSE)]).await;
    employment(
        &pool,
        STRANGER,
        14,
        vec![(date(2020, 1, 1), None, PRODUCTION)],
    )
    .await;
    employment(&pool, ADMIN, 15, vec![(date(2020, 1, 1), None, ROOT)]).await;
    let mut conn = pool.acquire().await.unwrap();
    copies::upsert_roles(
        &mut conn,
        &[
            v(Role {
                id: id(300),
                permissions: vec!["measures.read".to_owned()],
            }),
            v(Role {
                id: id(301),
                permissions: vec!["policy.configure".to_owned()],
            }),
        ],
    )
    .await
    .unwrap();
    drop(conn);
    grant(&pool, 400, 12, 300, departments(&[PRODUCTION])).await;
    grant(&pool, 401, 13, 300, departments(&[WAREHOUSE])).await;
    grant(&pool, 402, 15, 301, Scope::Organization).await;
    let tz = TimeZone::get("Europe/Warsaw").unwrap();
    let events: Vec<_> = [(10, 6, 1000), (10, 14, 1001), (20, 6, 1002), (20, 14, 1003)]
        .into_iter()
        .map(|(day, hour, n)| {
            let at = date(2026, 2, day)
                .at(hour, 0, 0, 0)
                .to_zoned_datetime(tz.clone())
                .unwrap()
                .timestamp();
            let kind = if hour == 6 {
                AttendanceEventKind::In
            } else {
                AttendanceEventKind::Out
            };
            v((
                PersonId(id(ANNA)),
                AttendanceEvent {
                    id: AttendanceEventId(id(n)),
                    at,
                    kind,
                    uncertain: false,
                    remote: false,
                },
            ))
        })
        .collect();
    copies::upsert_attendance_events(&pool, &events)
        .await
        .unwrap();
    (pg, pool)
}

fn as_person(pool: &PgPool, person: u128) -> Router {
    adapters::http::router(pool.clone()).layer(axum::Extension(infra::auth::Person(id(person))))
}

async fn call(
    router: &Router,
    method: &str,
    uri: &str,
    body: Option<Value>,
) -> (StatusCode, Value) {
    let request = Request::builder()
        .method(method)
        .uri(uri)
        .header(header::CONTENT_TYPE, "application/json")
        .body(body.map_or_else(Body::empty, |b| Body::from(b.to_string())))
        .unwrap();
    let response = router.clone().oneshot(request).await.unwrap();
    let status = response.status();
    let bytes = axum::body::to_bytes(response.into_body(), usize::MAX)
        .await
        .unwrap();
    (
        status,
        serde_json::from_slice(&bytes).unwrap_or(Value::Null),
    )
}

fn dates(body: &Value, key: &str, field: &str) -> Vec<String> {
    let mut out: Vec<String> = body[key]
        .as_array()
        .unwrap()
        .iter()
        .map(|x| x[field].as_str().unwrap().to_owned())
        .collect();
    out.sort();
    out.dedup();
    out
}

#[tokio::test]
async fn measures_follow_the_department_of_each_day_and_period() {
    let (_pg, pool) = setup().await;
    let uri = format!(
        "/v1/persons/{}/calculation?from=2026-02-01&to=2026-02-28",
        id(ANNA)
    );

    let (status, own) = call(&as_person(&pool, ANNA), "GET", &uri, None).await;
    assert_eq!(status, StatusCode::OK);
    assert_eq!(
        dates(&own, "segments", "workDate"),
        ["2026-02-10", "2026-02-20"]
    );
    assert_eq!(dates(&own, "periods", "start"), ["2026-02-01"]);

    let (status, old) = call(&as_person(&pool, PIOTR), "GET", &uri, None).await;
    assert_eq!(status, StatusCode::OK);
    assert_eq!(dates(&old, "segments", "workDate"), ["2026-02-10"]);
    assert!(
        dates(&old, "days", "date")
            .iter()
            .all(|d| d.as_str() <= "2026-02-14")
    );
    assert!(dates(&old, "periods", "start").is_empty());

    let (status, new) = call(&as_person(&pool, OLA), "GET", &uri, None).await;
    assert_eq!(status, StatusCode::OK);
    assert_eq!(dates(&new, "segments", "workDate"), ["2026-02-20"]);
    assert_eq!(dates(&new, "periods", "start"), ["2026-02-01"]);

    let (status, body) = call(&as_person(&pool, STRANGER), "GET", &uri, None).await;
    assert_eq!(
        (status, body["code"].clone()),
        (StatusCode::FORBIDDEN, json!("forbidden"))
    );

    let (status, _) = call(&adapters::http::router(pool.clone()), "GET", &uri, None).await;
    assert_eq!(status, StatusCode::UNAUTHORIZED);
}

#[tokio::test]
async fn policy_changes_need_organization_wide_permission() {
    let (_pg, pool) = setup().await;
    let body = json!({ "name": "Nowa", "firstVersion": { "validFrom": "2026-01-01", "content": serde_json::to_value(sample_policy(true)).unwrap() } });
    let (status, _) = call(
        &as_person(&pool, PIOTR),
        "POST",
        "/v1/policies",
        Some(body.clone()),
    )
    .await;
    assert_eq!(status, StatusCode::FORBIDDEN);
    let (status, _) = call(&as_person(&pool, PIOTR), "GET", "/v1/policies", None).await;
    assert_eq!(status, StatusCode::OK);
    let (status, created) =
        call(&as_person(&pool, ADMIN), "POST", "/v1/policies", Some(body)).await;
    assert_eq!(status, StatusCode::CREATED, "{created}");
}

#[tokio::test]
async fn employment_moved_to_another_person_carries_no_grants() {
    let (_pg, pool) = setup().await;
    let body = json!({ "name": "Nowa", "firstVersion": { "validFrom": "2026-01-01", "content": serde_json::to_value(sample_policy(true)).unwrap() } });
    sqlx::query("UPDATE employments_copy SET person_id = $1 WHERE id = $2")
        .bind(id(STRANGER))
        .bind(id(15))
        .execute(&pool)
        .await
        .unwrap();
    for person in [STRANGER, ADMIN] {
        let (status, _) = call(
            &as_person(&pool, person),
            "POST",
            "/v1/policies",
            Some(body.clone()),
        )
        .await;
        assert_eq!(status, StatusCode::FORBIDDEN);
    }
}
