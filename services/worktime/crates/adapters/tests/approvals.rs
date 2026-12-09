#![allow(clippy::unwrap_used, reason = "integration test")]

#[allow(dead_code, reason = "helpers shared by several test binaries")]
mod common;

use adapters::copies::{
    self, Employment, EmploymentData, PlanMonth, Role, RoleAssignment, Versioned,
};
use axum::body::Body;
use axum::http::{Request, StatusCode, header};
use common::{assign, db, department, id, policy, sample_policy, v};
use engine::{
    AttendanceEvent, AttendanceEventId, AttendanceEventKind, DayPlan, DayType, EmploymentId, Fte,
    FullTimeNorm, PersonId, Shift, Temporal, Validity,
};
use infra::scope::{DepartmentScope, Scope};
use jiff::Timestamp;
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
const HR: u128 = 4;
const EWA: u128 = 5;
const ZOE: u128 = 6;
const MANAGER_ROLE: u128 = 300;
const HR_ROLE: u128 = 301;
const APRIL: &str = "2026-04-01";

fn job(person: u128) -> u128 {
    10 + person
}

fn at(day: Date, hour: i8) -> Timestamp {
    day.at(hour, 0, 0, 0)
        .to_zoned_datetime(TimeZone::get("Europe/Warsaw").unwrap())
        .unwrap()
        .timestamp()
}

async fn employment(pool: &PgPool, person: u128, axis: Vec<(Date, Option<Date>, u128)>) {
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
        id: EmploymentId(id(job(person))),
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

async fn grant(pool: &PgPool, assignment: u128, person: u128, role: u128, scope: Scope) {
    let mut conn = pool.acquire().await.unwrap();
    copies::upsert_role_assignments(
        &mut conn,
        &[Versioned {
            version: 1,
            value: RoleAssignment {
                id: id(assignment),
                employment: id(job(person)),
                role: id(role),
                scope,
            },
        }],
    )
    .await
    .unwrap();
}

async fn events(pool: &PgPool, person: u128, list: &[(u128, Date, i8, AttendanceEventKind)]) {
    let rows: Vec<_> = list
        .iter()
        .map(|&(n, day, hour, kind)| {
            v((
                PersonId(id(person)),
                AttendanceEvent {
                    id: AttendanceEventId(id(n)),
                    at: at(day, hour),
                    kind,
                    uncertain: false,
                    remote: false,
                },
            ))
        })
        .collect();
    copies::upsert_attendance_events(pool, &rows).await.unwrap();
}

async fn setup() -> (impl Drop, PgPool) {
    let (pg, pool) = db().await;
    department(&pool, id(ROOT), None, Some("Europe/Warsaw")).await;
    department(&pool, id(PRODUCTION), Some(id(ROOT)), None).await;
    department(&pool, id(WAREHOUSE), Some(id(ROOT)), None).await;
    policy(&pool, id(200), &sample_policy(true)).await;
    for d in [ROOT, PRODUCTION, WAREHOUSE] {
        assign(&pool, "department", id(d), Some(id(200)), "2000-01-01").await;
    }
    let from = date(2020, 1, 1);
    for p in [ANNA, PIOTR, EWA, ZOE] {
        employment(&pool, p, vec![(from, None, PRODUCTION)]).await;
    }
    employment(&pool, HR, vec![(from, None, ROOT)]).await;
    employment(
        &pool,
        OLA,
        vec![
            (from, Some(date(2026, 4, 14)), PRODUCTION),
            (date(2026, 4, 15), None, WAREHOUSE),
        ],
    )
    .await;
    let mut conn = pool.acquire().await.unwrap();
    copies::upsert_roles(
        &mut conn,
        &[
            v(Role {
                id: id(MANAGER_ROLE),
                permissions: vec!["settlement.approve".to_owned()],
            }),
            v(Role {
                id: id(HR_ROLE),
                permissions: vec!["settlement.approve".to_owned(), "period.close".to_owned()],
            }),
        ],
    )
    .await
    .unwrap();
    drop(conn);
    let production = Scope::Departments {
        departments: vec![DepartmentScope {
            department: id(PRODUCTION),
            include_subtree: true,
        }],
    };
    grant(&pool, 400, PIOTR, MANAGER_ROLE, production).await;
    grant(&pool, 401, HR, HR_ROLE, Scope::Organization).await;
    let day = date(2026, 4, 8);
    copies::upsert_plans(
        &pool,
        &[v(PlanMonth {
            employment: EmploymentId(id(job(EWA))),
            person: PersonId(id(EWA)),
            month: date(2026, 4, 1),
            days: vec![DayPlan {
                date: day,
                day_type: DayType::Work,
                shifts: vec![Shift {
                    start: at(day, 6),
                    end: at(day, 14),
                    break_minutes: None,
                }],
            }],
        })],
    )
    .await
    .unwrap();
    events(
        &pool,
        EWA,
        &[
            (1, day, 6, AttendanceEventKind::In),
            (2, day, 17, AttendanceEventKind::Out),
        ],
    )
    .await;
    events(
        &pool,
        ZOE,
        &[(3, date(2026, 4, 9), 8, AttendanceEventKind::In)],
    )
    .await;
    (pg, pool)
}

async fn call(
    pool: &PgPool,
    person: u128,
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
    let response = adapters::http::router(pool.clone())
        .layer(axum::Extension(infra::auth::Person(id(person))))
        .oneshot(request)
        .await
        .unwrap();
    let status = response.status();
    let bytes = axum::body::to_bytes(response.into_body(), usize::MAX)
        .await
        .unwrap();
    (
        status,
        serde_json::from_slice(&bytes).unwrap_or(Value::Null),
    )
}

fn item(person: u128) -> Value {
    json!({"employmentId": id(job(person)), "periodStart": APRIL})
}

async fn approve(pool: &PgPool, actor: u128, body: Value) -> Vec<Value> {
    let (status, out) = call(pool, actor, "POST", "/v1/settlement-approvals", Some(body)).await;
    assert_eq!(status, StatusCode::OK, "{out}");
    out["results"].as_array().unwrap().clone()
}

async fn period(pool: &PgPool, actor: u128, person: u128) -> Value {
    let uri = format!("/v1/employments/{}/settlements/{APRIL}", id(job(person)));
    let (status, out) = call(pool, actor, "GET", &uri, None).await;
    assert_eq!(status, StatusCode::OK, "{out}");
    out
}

#[tokio::test]
async fn bulk_approval_skips_warnings_and_blocks_and_keeps_the_rest() {
    let (_pg, pool) = setup().await;
    let results = approve(
        &pool,
        PIOTR,
        json!({"items": [item(ANNA), item(EWA), item(ZOE)]}),
    )
    .await;
    let outcome: Vec<(bool, Value)> = results
        .iter()
        .map(|r| (r["approved"].as_bool().unwrap(), r["code"].clone()))
        .collect();
    assert_eq!(
        outcome,
        [
            (true, Value::Null),
            (false, json!("warnings_not_accepted")),
            (false, json!("pending_proposals")),
        ]
    );
    assert_eq!(
        period(&pool, PIOTR, ANNA).await["period"]["state"],
        "accepted"
    );
    let single = approve(
        &pool,
        PIOTR,
        json!({"items": [item(EWA)], "acceptWarnings": true}),
    )
    .await;
    assert_eq!(single[0]["approved"], true);
}

#[tokio::test]
async fn t49_own_settlement_is_refused_even_for_hr() {
    let (_pg, pool) = setup().await;
    let own = approve(&pool, PIOTR, json!({"items": [item(PIOTR)]})).await;
    assert_eq!(own[0]["code"], "own_settlement");
    let hr = approve(&pool, HR, json!({"items": [item(HR)]})).await;
    assert_eq!(hr[0]["code"], "own_settlement");
    let other = approve(&pool, PIOTR, json!({"items": [item(OLA)]})).await;
    assert_eq!(
        other[0]["code"], "forbidden",
        "Ola is in the warehouse at the end of April"
    );
}

#[tokio::test]
async fn t47_hand_over_to_hr_needs_a_comment_and_keeps_the_period_open() {
    let (_pg, pool) = setup().await;
    let (status, out) = call(
        &pool,
        PIOTR,
        "POST",
        "/v1/settlement-approvals",
        Some(json!({"items": [item(ANNA)], "toHr": true})),
    )
    .await;
    assert_eq!(
        (status, out["code"].clone()),
        (StatusCode::BAD_REQUEST, json!("comment_required"))
    );
    approve(
        &pool,
        PIOTR,
        json!({"items": [item(ANNA)], "toHr": true, "comment": "sprawdzić nadgodziny"}),
    )
    .await;
    let view = period(&pool, PIOTR, ANNA).await;
    assert_eq!(view["period"]["state"], "awaiting_hr");
    assert_eq!(view["period"]["hrRequired"], json!(["manager_flag"]));
    assert_eq!(view["approvals"][0]["comment"], "sprawdzić nadgodziny");
}

#[tokio::test]
async fn department_change_and_verification_request_require_hr() {
    let (_pg, pool) = setup().await;
    approve(&pool, HR, json!({"items": [item(OLA)]})).await;
    let ola = period(&pool, HR, OLA).await;
    assert_eq!(ola["period"]["state"], "awaiting_hr");
    assert_eq!(ola["period"]["hrRequired"], json!(["department_change"]));

    let request =
        json!({"employmentId": id(job(ANNA)), "periodStart": APRIL, "comment": "do weryfikacji"});
    let (status, _) = call(
        &pool,
        PIOTR,
        "POST",
        "/v1/verification-requests",
        Some(request.clone()),
    )
    .await;
    assert_eq!(
        status,
        StatusCode::FORBIDDEN,
        "verification requests are for HR"
    );
    let (status, _) = call(
        &pool,
        HR,
        "POST",
        "/v1/verification-requests",
        Some(request),
    )
    .await;
    assert_eq!(status, StatusCode::NO_CONTENT);
    approve(&pool, PIOTR, json!({"items": [item(ANNA)]})).await;
    let anna = period(&pool, PIOTR, ANNA).await;
    assert_eq!(anna["period"]["state"], "awaiting_hr");
    assert_eq!(
        anna["period"]["hrRequired"],
        json!(["verification_request"])
    );
    assert_eq!(anna["verificationRequests"][0]["comment"], "do weryfikacji");
}

#[tokio::test]
async fn t48_changed_result_expires_the_approval_with_the_difference() {
    let (_pg, pool) = setup().await;
    approve(
        &pool,
        PIOTR,
        json!({"items": [item(ANNA)], "toHr": true, "comment": "kadry"}),
    )
    .await;
    let late = date(2026, 4, 30);
    events(
        &pool,
        ANNA,
        &[
            (10, late, 8, AttendanceEventKind::In),
            (11, late, 12, AttendanceEventKind::Out),
        ],
    )
    .await;
    copies::persons_changed(&pool, &[id(ANNA)]).await.unwrap();
    adapters::settlement::process_next(&pool, adapters::access::today())
        .await
        .unwrap();

    let view = period(&pool, PIOTR, ANNA).await;
    assert_eq!(view["period"]["state"], "open");
    let approval = &view["approvals"][0];
    assert_eq!(approval["expired"], true);
    let presence = approval["diff"]
        .as_array()
        .unwrap()
        .iter()
        .find(|d| d["measure"] == "presence_net")
        .unwrap_or_else(|| panic!("{}", approval["diff"]));
    assert_eq!(
        (presence["before"].as_i64(), presence["after"].as_i64()),
        (Some(0), Some(240))
    );
    let again = approve(
        &pool,
        PIOTR,
        json!({"items": [item(ANNA)], "acceptWarnings": true}),
    )
    .await;
    assert_eq!(again[0]["approved"], true, "a new approval after expiry");
}

#[tokio::test]
async fn department_table_shows_states_and_counts_in_scope() {
    let (_pg, pool) = setup().await;
    approve(&pool, PIOTR, json!({"items": [item(ANNA)]})).await;
    let uri = format!(
        "/v1/departments/{}/settlements?periodContaining=2026-04-15",
        id(PRODUCTION)
    );
    let (status, out) = call(&pool, PIOTR, "GET", &uri, None).await;
    assert_eq!(status, StatusCode::OK, "{out}");
    let mut people: Vec<(String, String)> = out["items"]
        .as_array()
        .unwrap()
        .iter()
        .map(|i| {
            (
                i["personId"].as_str().unwrap().to_owned(),
                i["state"].as_str().unwrap().to_owned(),
            )
        })
        .collect();
    people.sort();
    let expected: Vec<(String, String)> = [
        (ANNA, "accepted"),
        (PIOTR, "open"),
        (EWA, "open"),
        (ZOE, "open"),
    ]
    .map(|(p, s)| (id(p).to_string(), s.to_owned()))
    .into_iter()
    .collect::<std::collections::BTreeSet<_>>()
    .into_iter()
    .collect();
    assert_eq!(people, expected);
    assert_eq!(out["counts"]["accepted"], 1);
    assert_eq!(out["counts"]["blocked"], 1);
    let (status, _) = call(&pool, EWA, "GET", &uri, None).await;
    assert_eq!(status, StatusCode::FORBIDDEN);
}
