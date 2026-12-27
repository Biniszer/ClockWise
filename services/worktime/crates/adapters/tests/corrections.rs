#![allow(clippy::unwrap_used, reason = "integration test")]

#[allow(dead_code, reason = "helpers shared by several test binaries")]
mod common;

use adapters::copies::{
    self, Employment, EmploymentData, PlanMonth, Role, RoleAssignment, Versioned,
};
use axum::Router;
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
use uuid::Uuid;

const ROOT: u128 = 100;
const PRODUCTION: u128 = 101;
const WAREHOUSE: u128 = 102;
const ANNA: u128 = 1;
const PIOTR: u128 = 2;
const OLA: u128 = 3;
const HR: u128 = 4;
const EWA: u128 = 5;
const SELF: u128 = 6;
const MANAGER_ROLE: u128 = 300;
const HR_ROLE: u128 = 301;
const OWN_ROLE: u128 = 302;
const ANNA_IN: u128 = 1000;

fn at(day: Date, hour: i8) -> Timestamp {
    day.at(hour, 0, 0, 0)
        .to_zoned_datetime(TimeZone::get("Europe/Warsaw").unwrap())
        .unwrap()
        .timestamp()
}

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

fn department_scope(d: u128) -> Scope {
    Scope::Departments {
        departments: vec![DepartmentScope {
            department: id(d),
            include_subtree: false,
        }],
    }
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
    employment(&pool, HR, 14, vec![(date(2020, 1, 1), None, ROOT)]).await;
    employment(&pool, EWA, 15, vec![(date(2020, 1, 1), None, WAREHOUSE)]).await;
    employment(&pool, SELF, 16, vec![(date(2020, 1, 1), None, PRODUCTION)]).await;
    let manager: Vec<String> = [
        "attendance_event.correct",
        "correction_request.approve",
        "measures.read",
    ]
    .map(str::to_owned)
    .to_vec();
    let mut hr = manager.clone();
    hr.push("off_plan.approve".to_owned());
    let mut conn = pool.acquire().await.unwrap();
    copies::upsert_roles(
        &mut conn,
        &[
            v(Role {
                id: id(MANAGER_ROLE),
                permissions: manager,
            }),
            v(Role {
                id: id(HR_ROLE),
                permissions: hr,
            }),
            v(Role {
                id: id(OWN_ROLE),
                permissions: vec!["attendance_event.correct_own".to_owned()],
            }),
        ],
    )
    .await
    .unwrap();
    drop(conn);
    grant(&pool, 400, 12, MANAGER_ROLE, department_scope(PRODUCTION)).await;
    grant(&pool, 401, 13, MANAGER_ROLE, department_scope(WAREHOUSE)).await;
    grant(&pool, 402, 14, HR_ROLE, Scope::Organization).await;
    grant(&pool, 403, 16, OWN_ROLE, Scope::Own).await;
    let plan_day = |day: Date| DayPlan {
        date: day,
        day_type: DayType::Work,
        shifts: vec![Shift {
            start: at(day, 6),
            end: at(day, 14),
            break_minutes: None,
        }],
    };
    copies::upsert_plans(
        &pool,
        &[v(PlanMonth {
            employment: EmploymentId(id(11)),
            person: PersonId(id(ANNA)),
            month: date(2026, 2, 1),
            days: vec![plan_day(date(2026, 2, 10)), plan_day(date(2026, 2, 11))],
        })],
    )
    .await
    .unwrap();
    events(
        &pool,
        ANNA,
        &[
            (ANNA_IN, date(2026, 2, 10), 6, AttendanceEventKind::In),
            (1001, date(2026, 2, 11), 6, AttendanceEventKind::In),
            (1002, date(2026, 2, 11), 16, AttendanceEventKind::Out),
            (1003, date(2026, 2, 20), 6, AttendanceEventKind::In),
        ],
    )
    .await;
    (pg, pool)
}

fn as_person(pool: &PgPool, person: u128) -> Router {
    adapters::http::router(pool.clone()).layer(axum::Extension(infra::auth::Person(id(person))))
}

async fn call(
    pool: &PgPool,
    person: u128,
    method: &str,
    uri: &str,
    body: Option<Value>,
    if_match: Option<&str>,
) -> (StatusCode, Value, Option<String>) {
    let mut request = Request::builder()
        .method(method)
        .uri(uri)
        .header(header::CONTENT_TYPE, "application/json");
    if let Some(v) = if_match {
        request = request.header(header::IF_MATCH, v);
    }
    let request = request
        .body(body.map_or_else(Body::empty, |b| Body::from(b.to_string())))
        .unwrap();
    let response = as_person(pool, person).oneshot(request).await.unwrap();
    let status = response.status();
    let etag = response
        .headers()
        .get(header::ETAG)
        .map(|v| v.to_str().unwrap().to_owned());
    let bytes = axum::body::to_bytes(response.into_body(), usize::MAX)
        .await
        .unwrap();
    (
        status,
        serde_json::from_slice(&bytes).unwrap_or(Value::Null),
        etag,
    )
}

fn new_id() -> Uuid {
    Uuid::now_v7()
}

fn add_out(day: Date, hour: i8) -> Value {
    json!({ "kind": "add_attendance_event", "attendanceEvent": { "at": at(day, hour).to_string(), "kind": "out", "remote": false } })
}

fn cancel(event: u128) -> Value {
    json!({ "kind": "cancel_attendance_event", "attendanceEvent": id(event) })
}

async fn correct(pool: &PgPool, actor: u128, person: u128, op: Value) -> (StatusCode, Value) {
    let (status, body, _) = call(
        pool,
        actor,
        "POST",
        &format!("/v1/persons/{}/corrections", id(person)),
        Some(json!({ "id": new_id(), "op": op, "reason": "fix" })),
        None,
    )
    .await;
    (status, body)
}

async fn submit(pool: &PgPool, person: u128, op: Value) -> (StatusCode, Value) {
    let (status, body, _) = call(
        pool,
        person,
        "POST",
        "/v1/correction-requests",
        Some(json!({ "id": new_id(), "op": op, "reason": "forgot" })),
        None,
    )
    .await;
    (status, body)
}

async fn decide(
    pool: &PgPool,
    actor: u128,
    request: &Value,
    decision: &str,
    version: Option<&str>,
) -> (StatusCode, Value) {
    let (status, body, _) = call(
        pool,
        actor,
        "PATCH",
        &format!(
            "/v1/correction-requests/{}",
            request["id"].as_str().unwrap()
        ),
        Some(if decision == "reject" {
            json!({ "decision": decision, "reason": "termin zajęty" })
        } else {
            json!({ "decision": decision })
        }),
        version,
    )
    .await;
    (status, body)
}

async fn calculation(pool: &PgPool, person: u128, day: Date) -> Value {
    let (status, body, _) = call(
        pool,
        person,
        "GET",
        &format!("/v1/persons/{}/calculation?from={day}&to={day}", id(person)),
        None,
        None,
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{body}");
    body
}

fn measure(calculation: &Value, code: &str) -> i64 {
    calculation["days"]
        .as_array()
        .unwrap()
        .iter()
        .map(|d| d["measures"][code].as_i64().unwrap_or(0))
        .sum()
}

fn missing_out(calculation: &Value) -> bool {
    calculation["issues"]
        .as_array()
        .unwrap()
        .iter()
        .any(|i| i["code"] == "missing_out")
}

async fn correction_count(pool: &PgPool) -> i64 {
    sqlx::query_scalar("SELECT count(*) FROM corrections")
        .fetch_one(pool)
        .await
        .unwrap()
}

fn code(body: &Value) -> &str {
    body["code"].as_str().unwrap_or_default()
}

#[tokio::test]
async fn w12_added_out_closes_the_segment_and_the_suggestion_disappears() {
    let (_pg, pool) = setup().await;
    let day = date(2026, 2, 10);
    assert!(missing_out(&calculation(&pool, ANNA, day).await));

    let (status, body) = correct(&pool, PIOTR, ANNA, add_out(day, 14)).await;
    assert_eq!(status, StatusCode::CREATED, "{body}");
    assert!(body["op"]["attendanceEvent"]["id"].is_string());
    assert_eq!(body["authorPersonId"], json!(id(PIOTR)));

    let after = calculation(&pool, ANNA, day).await;
    assert!(!missing_out(&after), "{after}");
    let segment = &after["segments"][0];
    assert_eq!(segment["certain"], json!(true));
    assert_eq!(segment["start"], json!(at(day, 6).to_string()));
    assert_eq!(segment["end"], json!(at(day, 14).to_string()));
}

#[tokio::test]
async fn w13_unknown_event_and_replacement_out_of_scope_are_refused() {
    let (_pg, pool) = setup().await;
    let (status, body) = correct(&pool, PIOTR, ANNA, cancel(9999)).await;
    assert_eq!(
        (status, code(&body)),
        (StatusCode::UNPROCESSABLE_ENTITY, "unknown_attendance_event")
    );

    let replace = json!({
        "kind": "replace_attendance_event",
        "cancel": id(ANNA_IN),
        "add": { "at": at(date(2026, 2, 20), 7).to_string(), "kind": "in", "remote": false },
    });
    let (status, _) = correct(&pool, PIOTR, ANNA, replace).await;
    assert_eq!(status, StatusCode::FORBIDDEN);
    assert_eq!(correction_count(&pool).await, 0);
}

#[tokio::test]
async fn w14_only_hr_approves_time_outside_the_plan() {
    let (_pg, pool) = setup().await;
    let day = date(2026, 2, 11);
    assert_eq!(
        measure(&calculation(&pool, ANNA, day).await, "off_plan_unapproved"),
        120
    );
    let approve = json!({
        "kind": "approve_off_plan",
        "employmentId": id(11),
        "start": at(day, 14).to_string(),
        "end": at(day, 16).to_string(),
        "category": "overtime",
    });
    let (status, _) = correct(&pool, PIOTR, ANNA, approve.clone()).await;
    assert_eq!(status, StatusCode::FORBIDDEN);
    let (status, body) = correct(&pool, HR, ANNA, approve).await;
    assert_eq!(status, StatusCode::CREATED, "{body}");
    let after = calculation(&pool, ANNA, day).await;
    assert_eq!(measure(&after, "off_plan_unapproved"), 0, "{after}");
    assert_eq!(
        measure(&after, "overtime_daily_lower") + measure(&after, "overtime_daily_higher"),
        120
    );
}

#[tokio::test]
async fn w15_own_correction_needs_correct_own() {
    let (_pg, pool) = setup().await;
    events(
        &pool,
        SELF,
        &[(2000, date(2026, 2, 10), 6, AttendanceEventKind::In)],
    )
    .await;
    let (status, _) = correct(&pool, ANNA, ANNA, add_out(date(2026, 2, 10), 14)).await;
    assert_eq!(status, StatusCode::FORBIDDEN);
    let (status, body) = correct(&pool, SELF, SELF, add_out(date(2026, 2, 10), 14)).await;
    assert_eq!(status, StatusCode::CREATED, "{body}");
}

#[tokio::test]
async fn w16_approved_request_becomes_a_correction_by_the_approver() {
    let (_pg, pool) = setup().await;
    let day = date(2026, 2, 10);
    let (status, request) = submit(&pool, ANNA, add_out(day, 14)).await;
    assert_eq!(status, StatusCode::CREATED, "{request}");
    assert_eq!(request["state"], "submitted");

    let (status, decided) = decide(&pool, PIOTR, &request, "approve", Some("\"1\"")).await;
    assert_eq!(status, StatusCode::OK, "{decided}");
    assert_eq!(decided["state"], "approved");
    assert_eq!(decided["decidedBy"], json!(id(PIOTR)));
    assert_eq!(decided["version"], 2);

    let (status, list, _) = call(
        &pool,
        ANNA,
        "GET",
        &format!(
            "/v1/persons/{}/corrections?from=2026-02-01&to=2026-02-28",
            id(ANNA)
        ),
        None,
        None,
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{list}");
    let correction = &list["items"][0];
    assert_eq!(correction["id"], decided["correctionId"]);
    assert_eq!(correction["authorPersonId"], json!(id(PIOTR)));
    assert_eq!(correction["requestId"], request["id"]);
    assert!(!missing_out(&calculation(&pool, ANNA, day).await));
}

#[tokio::test]
async fn w17_own_request_decided_request_and_versions() {
    let (_pg, pool) = setup().await;
    let (_, request) = submit(&pool, ANNA, add_out(date(2026, 2, 10), 14)).await;
    let (status, body) = decide(&pool, ANNA, &request, "approve", Some("\"1\"")).await;
    assert_eq!(
        (status, code(&body)),
        (StatusCode::FORBIDDEN, "own_request")
    );
    let (status, body) = decide(&pool, PIOTR, &request, "approve", None).await;
    assert_eq!(
        (status, code(&body)),
        (StatusCode::PRECONDITION_REQUIRED, "precondition_required")
    );
    let (status, _) = decide(&pool, PIOTR, &request, "approve", Some("\"1\"")).await;
    assert_eq!(status, StatusCode::OK);
    let (status, body) = decide(&pool, PIOTR, &request, "approve", Some("\"2\"")).await;
    assert_eq!(
        (status, code(&body)),
        (StatusCode::CONFLICT, "request_decided")
    );
    let (status, body) = decide(&pool, PIOTR, &request, "approve", Some("\"1\"")).await;
    assert_eq!(
        (status, code(&body)),
        (StatusCode::PRECONDITION_FAILED, "version_conflict")
    );
}

#[tokio::test]
async fn w18_stale_request_cannot_be_approved_but_can_be_rejected() {
    let (_pg, pool) = setup().await;
    let (_, request) = submit(&pool, ANNA, cancel(ANNA_IN)).await;
    let (status, _) = correct(&pool, PIOTR, ANNA, cancel(ANNA_IN)).await;
    assert_eq!(status, StatusCode::CREATED);

    let (status, body) = decide(&pool, PIOTR, &request, "approve", Some("\"1\"")).await;
    assert_eq!(
        (status, code(&body)),
        (StatusCode::CONFLICT, "request_stale")
    );
    let (_, current, etag) = call(
        &pool,
        ANNA,
        "GET",
        &format!(
            "/v1/correction-requests/{}",
            request["id"].as_str().unwrap()
        ),
        None,
        None,
    )
    .await;
    assert_eq!(
        (current["state"].as_str(), etag.as_deref()),
        (Some("submitted"), Some("\"1\""))
    );
    let path = format!(
        "/v1/correction-requests/{}",
        request["id"].as_str().unwrap()
    );
    let (status, body, _) = call(
        &pool,
        PIOTR,
        "PATCH",
        &path,
        Some(json!({ "decision": "reject", "reason": "  " })),
        Some("\"1\""),
    )
    .await;
    assert_eq!(
        (status, code(&body)),
        (StatusCode::BAD_REQUEST, "reason_required")
    );
    let (status, body) = decide(&pool, PIOTR, &request, "reject", Some("\"1\"")).await;
    assert_eq!(
        (status, body["state"].as_str()),
        (StatusCode::OK, Some("rejected"))
    );
    let (_, seen, _) = call(&pool, ANNA, "GET", &path, None, None).await;
    assert_eq!(seen["rejectionReason"].as_str(), Some("termin zajęty"));
}

#[tokio::test]
async fn w19_only_the_requester_withdraws() {
    let (_pg, pool) = setup().await;
    let (_, request) = submit(&pool, ANNA, add_out(date(2026, 2, 10), 14)).await;
    let (status, _) = decide(&pool, PIOTR, &request, "withdraw", Some("\"1\"")).await;
    assert_eq!(status, StatusCode::FORBIDDEN);
    let (status, body) = decide(&pool, ANNA, &request, "withdraw", Some("\"1\"")).await;
    assert_eq!(
        (status, body["state"].as_str()),
        (StatusCode::OK, Some("withdrawn"))
    );
    let (status, body) = decide(&pool, PIOTR, &request, "approve", Some("\"2\"")).await;
    assert_eq!(
        (status, code(&body)),
        (StatusCode::CONFLICT, "request_decided")
    );
}

#[tokio::test]
async fn w20_not_requestable_idempotent_ids_and_id_version() {
    let (_pg, pool) = setup().await;
    let approve = json!({
        "kind": "approve_off_plan",
        "employmentId": id(11),
        "start": at(date(2026, 2, 11), 14).to_string(),
        "end": at(date(2026, 2, 11), 16).to_string(),
        "category": "overtime",
    });
    let (status, body) = submit(&pool, ANNA, approve).await;
    assert_eq!(
        (status, code(&body)),
        (
            StatusCode::UNPROCESSABLE_ENTITY,
            "operation_not_requestable"
        )
    );

    let uri = format!("/v1/persons/{}/corrections", id(ANNA));
    let correction_id = new_id();
    let body =
        json!({ "id": correction_id, "op": add_out(date(2026, 2, 10), 14), "reason": "fix" });
    let (first, created, _) = call(&pool, PIOTR, "POST", &uri, Some(body.clone()), None).await;
    let (second, repeated, _) = call(&pool, PIOTR, "POST", &uri, Some(body), None).await;
    assert_eq!((first, second), (StatusCode::CREATED, StatusCode::OK));
    assert_eq!(created, repeated);
    assert_eq!(correction_count(&pool).await, 1);

    let other =
        json!({ "id": correction_id, "op": add_out(date(2026, 2, 10), 14), "reason": "other" });
    let (status, body, _) = call(&pool, PIOTR, "POST", &uri, Some(other), None).await;
    assert_eq!((status, code(&body)), (StatusCode::CONFLICT, "id_conflict"));

    let v4 = json!({ "id": "2f1b5d3c-8a4e-4c6f-9d2a-1b3c5d7e9f00", "op": add_out(date(2026, 2, 10), 14), "reason": "fix" });
    let (status, body, _) = call(&pool, PIOTR, "POST", &uri, Some(v4), None).await;
    assert_eq!(
        (status, code(&body)),
        (StatusCode::BAD_REQUEST, "invalid_id")
    );
}

#[tokio::test]
async fn w21_manager_lists_requests_of_the_department_and_own() {
    let (_pg, pool) = setup().await;
    let (_, withdrawn) = submit(&pool, ANNA, add_out(date(2026, 2, 10), 14)).await;
    decide(&pool, ANNA, &withdrawn, "withdraw", Some("\"1\"")).await;
    let (_, anna) = submit(&pool, ANNA, add_out(date(2026, 2, 10), 15)).await;
    let (_, own) = submit(&pool, PIOTR, add_out(date(2026, 2, 10), 14)).await;
    let (status, ewa) = submit(&pool, EWA, add_out(date(2026, 2, 10), 14)).await;
    assert_eq!(status, StatusCode::CREATED, "{ewa}");

    let mut seen = Vec::new();
    let mut cursor: Option<String> = None;
    loop {
        let uri = match &cursor {
            Some(c) => format!("/v1/correction-requests?limit=1&cursor={c}"),
            None => "/v1/correction-requests?limit=1".to_owned(),
        };
        let (status, page, _) = call(&pool, PIOTR, "GET", &uri, None, None).await;
        assert_eq!(status, StatusCode::OK, "{page}");
        seen.extend(
            page["items"]
                .as_array()
                .unwrap()
                .iter()
                .map(|r| r["id"].clone()),
        );
        match page["nextCursor"].as_str() {
            Some(c) => cursor = Some(c.to_owned()),
            None => break,
        }
    }
    assert_eq!(
        seen,
        [
            own["id"].clone(),
            anna["id"].clone(),
            withdrawn["id"].clone()
        ]
    );
}

#[tokio::test]
async fn t54_tombstone_of_the_author_keeps_the_corrections_of_others() {
    let (_pg, pool) = setup().await;
    let day = date(2026, 2, 10);
    let (status, _) = correct(&pool, PIOTR, ANNA, cancel(1001)).await;
    assert_eq!(status, StatusCode::CREATED);
    let (_, request) = submit(&pool, ANNA, add_out(day, 14)).await;
    let (status, _) = decide(&pool, PIOTR, &request, "approve", Some("\"1\"")).await;
    assert_eq!(status, StatusCode::OK);
    events(&pool, PIOTR, &[(3000, day, 6, AttendanceEventKind::In)]).await;
    let (status, _) = correct(&pool, HR, PIOTR, add_out(day, 14)).await;
    assert_eq!(status, StatusCode::CREATED);
    submit(&pool, PIOTR, add_out(day, 15)).await;
    let before = (
        calculation(&pool, ANNA, day).await,
        calculation(&pool, ANNA, date(2026, 2, 11)).await,
    );

    let mut conn = pool.acquire().await.unwrap();
    copies::forget_persons(&mut conn, &[id(PIOTR)])
        .await
        .unwrap();
    drop(conn);

    let left: Vec<(Uuid, Uuid)> =
        sqlx::query_as("SELECT person_id, author_person_id FROM corrections ORDER BY created_at")
            .fetch_all(&pool)
            .await
            .unwrap();
    assert_eq!(left, [(id(ANNA), id(PIOTR)), (id(ANNA), id(PIOTR))]);
    let requests: Vec<(Uuid, Option<Uuid>)> =
        sqlx::query_as("SELECT person_id, decided_by FROM correction_requests")
            .fetch_all(&pool)
            .await
            .unwrap();
    assert_eq!(requests, [(id(ANNA), Some(id(PIOTR)))]);
    let persons: i64 = sqlx::query_scalar("SELECT count(*) FROM persons_copy WHERE id = $1")
        .bind(id(PIOTR))
        .fetch_one(&pool)
        .await
        .unwrap();
    assert_eq!(persons, 0);
    let after = (
        calculation(&pool, ANNA, day).await,
        calculation(&pool, ANNA, date(2026, 2, 11)).await,
    );
    assert_eq!(after, before);
}

#[tokio::test]
async fn n05_confirming_an_uncertain_event() {
    let (_pg, pool) = setup().await;
    let day = date(2026, 2, 12);
    events(&pool, ANNA, &[(1010, day, 6, AttendanceEventKind::In)]).await;
    let out = AttendanceEvent {
        id: AttendanceEventId(id(1011)),
        at: at(day, 14),
        kind: AttendanceEventKind::Out,
        uncertain: true,
        remote: false,
    };
    copies::upsert_attendance_events(&pool, &[v((PersonId(id(ANNA)), out))])
        .await
        .unwrap();
    let uncertain = |c: &Value| {
        c["issues"].as_array().unwrap().iter().any(|i| {
            i["code"] == "uncertain_attendance_event" && i["attendanceEvent"] == json!(id(1011))
        })
    };
    let before = calculation(&pool, ANNA, day).await;
    assert!(uncertain(&before), "{before}");
    assert_eq!(before["segments"][0]["certain"], json!(false));

    let confirm = json!({ "kind": "confirm_attendance_event", "attendanceEvent": id(1011) });
    let (status, request) = submit(&pool, ANNA, confirm.clone()).await;
    assert_eq!(status, StatusCode::CREATED, "{request}");
    let (status, _) = correct(&pool, OLA, ANNA, confirm.clone()).await;
    assert_eq!(status, StatusCode::FORBIDDEN);
    let (status, body) = correct(&pool, PIOTR, ANNA, confirm).await;
    assert_eq!(status, StatusCode::CREATED, "{body}");

    let after = calculation(&pool, ANNA, day).await;
    assert!(!uncertain(&after), "{after}");
    assert_eq!(after["segments"][0]["certain"], json!(true));
}

#[tokio::test]
async fn writes_without_a_person_are_unauthenticated() {
    let (_pg, pool) = setup().await;
    let router = adapters::http::trusted_router(pool.clone());
    for (uri, body) in [
        (
            format!("/v1/persons/{}/corrections", id(ANNA)),
            json!({ "id": new_id(), "op": cancel(ANNA_IN), "reason": "fix" }),
        ),
        (
            "/v1/correction-requests".to_owned(),
            json!({ "id": new_id(), "op": cancel(ANNA_IN), "reason": "fix" }),
        ),
    ] {
        let request = Request::builder()
            .method("POST")
            .uri(uri)
            .header(header::CONTENT_TYPE, "application/json")
            .body(Body::from(body.to_string()))
            .unwrap();
        let response = router.clone().oneshot(request).await.unwrap();
        assert_eq!(response.status(), StatusCode::UNAUTHORIZED);
    }
    assert_eq!(correction_count(&pool).await, 0);
}

#[tokio::test]
async fn pt06_correction_outside_partitions_is_refused_and_retry_is_idempotent() {
    let (_pg, pool) = setup().await;
    let (status, body) = correct(&pool, HR, ANNA, add_out(date(2031, 3, 10), 14)).await;
    assert_eq!(status, StatusCode::UNPROCESSABLE_ENTITY, "{body}");
    assert_eq!(code(&body), "correction_outside_hot_data_window");
    assert_eq!(correction_count(&pool).await, 0);

    let request = json!({ "id": new_id(), "op": add_out(date(2026, 2, 10), 14), "reason": "fix" });
    for _ in 0..2 {
        let (status, body, _) = call(
            &pool,
            PIOTR,
            "POST",
            &format!("/v1/persons/{}/corrections", id(ANNA)),
            Some(request.clone()),
            None,
        )
        .await;
        assert!(status.is_success(), "{status} {body}");
    }
    assert_eq!(correction_count(&pool).await, 1);
}

#[tokio::test]
async fn original_events_show_which_correction_cancelled_them() {
    let (_pg, pool) = setup().await;
    let (status, correction) = correct(&pool, PIOTR, ANNA, cancel(ANNA_IN)).await;
    assert_eq!(status, StatusCode::CREATED);
    let path = format!(
        "/v1/persons/{}/attendance-events?from=2026-02-10&to=2026-02-11",
        id(ANNA)
    );

    let (status, body, _) = call(&pool, PIOTR, "GET", &path, None, None).await;

    assert_eq!(status, StatusCode::OK);
    let items = body["items"].as_array().unwrap();
    assert_eq!(items.len(), 3);
    let first = items
        .iter()
        .find(|e| e["id"] == json!(id(ANNA_IN)))
        .unwrap();
    assert_eq!(first["cancelledBy"], correction["id"]);
    assert!(
        items
            .iter()
            .filter(|e| e["id"] != json!(id(ANNA_IN)))
            .all(|e| e["cancelledBy"].is_null())
    );
    let (status, _, _) = call(&pool, OLA, "GET", &path, None, None).await;
    assert_eq!(status, StatusCode::FORBIDDEN);
}

#[tokio::test]
async fn department_overview_counts_pending_requests_in_scope() {
    let (_pg, pool) = setup().await;
    submit(&pool, ANNA, cancel(ANNA_IN)).await;
    let path = format!(
        "/v1/departments/{}/overview?periodContaining=2026-02-10",
        id(PRODUCTION)
    );

    let (status, body, _) = call(&pool, PIOTR, "GET", &path, None, None).await;

    assert_eq!(status, StatusCode::OK, "{body}");
    let items = body["items"].as_array().unwrap();
    let employments: Vec<&Value> = items.iter().map(|i| &i["employmentId"]).collect();
    assert!(employments.contains(&&json!(id(11))) && employments.contains(&&json!(id(12))));
    assert!(!employments.contains(&&json!(id(14))));
    let anna = items
        .iter()
        .find(|i| i["employmentId"] == json!(id(11)))
        .unwrap();
    assert_eq!(anna["pendingRequests"], 1);
    assert!(anna["today"]["state"].is_string());
    assert!(anna["period"]["start"].is_string());
    let (status, _, _) = call(&pool, OLA, "GET", &path, None, None).await;
    assert_eq!(status, StatusCode::FORBIDDEN);
}

#[tokio::test]
async fn policy_changes_in_the_past_need_the_permission_and_the_seen_impact() {
    let (_pg, pool) = setup().await;
    let mut conn = pool.acquire().await.unwrap();
    copies::upsert_roles(
        &mut conn,
        &[
            v(Role {
                id: id(310),
                permissions: vec!["policy.configure".to_owned()],
            }),
            v(Role {
                id: id(311),
                permissions: vec!["policy.configure".to_owned(), "policy.edit_past".to_owned()],
            }),
        ],
    )
    .await
    .unwrap();
    drop(conn);
    grant(&pool, 410, 15, 310, Scope::Organization).await;
    grant(&pool, 411, 14, 311, Scope::Organization).await;
    let content = serde_json::to_value(sample_policy(true)).unwrap();
    let path = format!("/v1/policies/{}/versions", id(200));
    let body = json!({ "validFrom": "2026-01-01", "content": content });

    let (status, refused, _) = call(&pool, EWA, "POST", &path, Some(body.clone()), None).await;
    assert_eq!(
        (status, code(&refused)),
        (StatusCode::FORBIDDEN, "edit_past_forbidden")
    );
    let (status, impact, _) = call(
        &pool,
        HR,
        "POST",
        &format!("{path}?dryRun=true"),
        Some(body.clone()),
        None,
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{impact}");
    assert_eq!(
        impact,
        json!({ "affectedEmployments": 5, "closedPeriods": 0 })
    );
    let (status, stale, _) = call(
        &pool,
        HR,
        "POST",
        &path,
        Some(json!({ "validFrom": "2026-01-01", "content": content,
        "acknowledgedImpact": { "affectedEmployments": 4, "closedPeriods": 0 } })),
        None,
    )
    .await;
    assert_eq!(
        (status, code(&stale)),
        (StatusCode::CONFLICT, "impact_changed")
    );
    let (status, _, _) = call(
        &pool,
        HR,
        "POST",
        &path,
        Some(json!({ "validFrom": "2026-01-01", "content": content,
        "acknowledgedImpact": impact })),
        None,
    )
    .await;
    assert_eq!(status, StatusCode::CREATED);
    let (status, _, _) = call(
        &pool,
        EWA,
        "POST",
        &path,
        Some(json!({ "validFrom": "2099-01-01", "content": content })),
        None,
    )
    .await;
    assert_eq!(status, StatusCode::CREATED);
}

#[tokio::test]
async fn holiday_impact_counts_past_employments_and_closed_periods() {
    let (_pg, pool) = setup().await;
    let mut conn = pool.acquire().await.unwrap();
    copies::upsert_roles(
        &mut conn,
        &[v(Role {
            id: id(312),
            permissions: vec!["holidays.configure".to_owned()],
        })],
    )
    .await
    .unwrap();
    drop(conn);
    grant(&pool, 412, 15, 312, Scope::Organization).await;
    for (emp, person, start, end, state) in [
        (12, PIOTR, "2025-12-01", "2025-12-31", "closed"),
        (13, OLA, "2026-02-01", "2026-02-28", "closed"),
        (14, HR, "2025-12-01", "2025-12-31", "reopened"),
        (15, EWA, "2025-11-01", "2025-11-30", "closed"),
    ] {
        sqlx::query(
            "INSERT INTO closings (employment_id, period_start, period_end, person_id, state, job_id, closed_by, result, measures, bank_opening, bank_balance, bank_payout, version) VALUES ($1, $2::date, $3::date, $4, $5, $6, $6, ''::bytea, ''::bytea, 0, 0, 0, 1)",
        )
        .bind(id(emp))
        .bind(start)
        .bind(end)
        .bind(id(person))
        .bind(state)
        .bind(id(900))
        .execute(&pool)
        .await
        .unwrap();
    }
    for (query, employments, closed) in [
        ("date=2025-12-25&date=2026-02-15", 6, 2),
        ("date=2025-12-25&date=2025-12-26", 5, 1),
        ("date=2099-01-01", 0, 0),
    ] {
        let (status, body, _) = call(
            &pool,
            EWA,
            "GET",
            &format!("/v1/impact/holiday?{query}"),
            None,
            None,
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{query}: {body}");
        assert_eq!(
            body,
            json!({ "affectedEmployments": employments, "closedPeriods": closed }),
            "{query}"
        );
    }
    for uri in ["/v1/impact/holiday", "/v1/impact/holiday?date=nie-data"] {
        let (status, _, _) = call(&pool, EWA, "GET", uri, None, None).await;
        assert_eq!(status, StatusCode::BAD_REQUEST, "{uri}");
    }
    let (status, _, _) = call(
        &pool,
        OLA,
        "GET",
        "/v1/impact/holiday?date=2025-12-25",
        None,
        None,
    )
    .await;
    assert_eq!(status, StatusCode::FORBIDDEN);
}
