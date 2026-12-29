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
use prost::Message;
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
                person: Some(id(person)),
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
    copies::persons_changed(&pool, &[id(ANNA)], copies::ChangeSource::AttendanceEvent)
        .await
        .unwrap();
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
    let (status, tree) = call(&pool, PIOTR, "GET", &format!("{uri}&subtree=true"), None).await;
    assert_eq!(status, StatusCode::OK, "{tree}");
    assert_eq!(tree["items"].as_array().map(Vec::len), Some(0));
    let by_department = tree["byDepartment"].as_array().unwrap();
    assert!(
        by_department
            .iter()
            .any(|d| d["departmentId"] == id(PRODUCTION).to_string())
    );
    let accepted: i64 = by_department
        .iter()
        .map(|d| d["counts"]["accepted"].as_i64().unwrap())
        .sum();
    assert_eq!(accepted, 1);
    assert_eq!(tree["counts"], out["counts"]);
    let (status, _) = call(&pool, EWA, "GET", &uri, None).await;
    assert_eq!(status, StatusCode::FORBIDDEN);
}

async fn run_jobs(pool: &PgPool) {
    adapters::closings::process_jobs(pool, adapters::access::today())
        .await
        .unwrap();
}

async fn closing_events(pool: &PgPool) -> Vec<(String, Option<Vec<u8>>)> {
    sqlx::query_as("SELECT convert_from(key, 'UTF8'), payload FROM outbox WHERE topic = 'worktime.closings' ORDER BY id")
        .fetch_all(pool)
        .await
        .unwrap()
}

async fn job_of(pool: &PgPool, actor: u128, job: &Value) -> Value {
    let (status, out) = call(
        pool,
        actor,
        "GET",
        &format!("/v1/closing-jobs/{}", job.as_str().unwrap()),
        None,
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{out}");
    out
}

#[tokio::test]
async fn t46_approval_without_hr_requirement_closes_with_the_manager_as_author() {
    let (_pg, pool) = setup().await;
    let results = approve(&pool, PIOTR, json!({"items": [item(ANNA)]})).await;
    let job_id = results[0]["closingJob"].clone();
    assert!(job_id.is_string(), "{results:?}");
    run_jobs(&pool).await;

    assert_eq!(
        job_of(&pool, PIOTR, &job_id).await["result"]["closed"],
        json!([id(job(ANNA))])
    );
    let view = period(&pool, PIOTR, ANNA).await;
    let (author, state): (uuid::Uuid, String) = sqlx::query_as(
        "SELECT closed_by, state FROM closings WHERE employment_id = $1 AND period_start = '2026-04-01'",
    )
    .bind(id(job(ANNA)))
    .fetch_one(&pool)
    .await
    .unwrap();
    assert_eq!((author, state.as_str()), (id(PIOTR), "closed"));
    let events = closing_events(&pool).await;
    assert_eq!(events.len(), 1);
    assert_eq!(events[0].0, format!("{}:2026-04-01", id(job(ANNA))));
    let closing =
        adapters::proto::clockwise::worktime::v1::Closing::decode(events[0].1.as_deref().unwrap())
            .unwrap();
    assert_eq!(closing.version, 1);
    assert!(
        closing.policy_version_id.starts_with(&id(200).to_string()),
        "{}",
        closing.policy_version_id
    );
    assert_eq!(view["period"]["state"], "closed");
}

#[tokio::test]
async fn t50_hr_closes_without_approval_and_refuses_with_a_list() {
    let (_pg, pool) = setup().await;
    let body = json!({"employmentIds": [id(job(EWA)), id(job(ZOE)), id(job(HR))], "periodContaining": "2026-04-15"});
    let (status, _) = call(&pool, PIOTR, "POST", "/v1/closings", Some(body.clone())).await;
    assert_eq!(status, StatusCode::FORBIDDEN, "closing needs period.close");
    let (status, out) = call(&pool, HR, "POST", "/v1/closings", Some(body)).await;
    assert_eq!(status, StatusCode::ACCEPTED, "{out}");
    run_jobs(&pool).await;

    let result = job_of(&pool, HR, &out["jobId"]).await["result"].clone();
    assert_eq!(result["closed"], json!([id(job(EWA))]));
    let rejected: Vec<(String, String)> = result["rejected"]
        .as_array()
        .unwrap()
        .iter()
        .map(|r| {
            (
                r["employmentId"].as_str().unwrap().to_owned(),
                r["code"].as_str().unwrap().to_owned(),
            )
        })
        .collect();
    assert_eq!(
        rejected,
        [
            (id(job(ZOE)).to_string(), "pending_proposals".to_owned()),
            (id(job(HR)).to_string(), "own_settlement".to_owned()),
        ]
    );
    assert_eq!(result["rejected"][0]["blocking"][0]["date"], "2026-04-09");

    let again = json!({"employmentIds": [id(job(EWA))], "periodContaining": "2026-04-15"});
    let (_, out) = call(&pool, HR, "POST", "/v1/closings", Some(again)).await;
    run_jobs(&pool).await;
    assert_eq!(
        job_of(&pool, HR, &out["jobId"]).await["result"]["rejected"][0]["code"],
        "already_closed"
    );
}

#[tokio::test]
async fn approval_with_hr_requirement_waits_for_hr_who_resolves_the_request() {
    let (_pg, pool) = setup().await;
    let request =
        json!({"employmentId": id(job(ANNA)), "periodStart": APRIL, "comment": "do weryfikacji"});
    call(
        &pool,
        HR,
        "POST",
        "/v1/verification-requests",
        Some(request),
    )
    .await;
    let results = approve(&pool, PIOTR, json!({"items": [item(ANNA)]})).await;
    assert_eq!(results[0]["closingJob"], Value::Null);

    let body = json!({"departmentId": id(PRODUCTION), "periodContaining": "2026-04-15"});
    let (status, out) = call(&pool, HR, "POST", "/v1/closings", Some(body)).await;
    assert_eq!(status, StatusCode::ACCEPTED);
    run_jobs(&pool).await;
    let closed = job_of(&pool, HR, &out["jobId"]).await["result"]["closed"].clone();
    assert!(
        closed.as_array().unwrap().contains(&json!(id(job(ANNA)))),
        "{closed}"
    );
    let anna = period(&pool, HR, ANNA).await;
    assert!(
        anna["verificationRequests"][0]["resolvedAt"].is_string(),
        "{anna}"
    );
}

#[tokio::test]
async fn t52_closing_waits_for_the_snapshot_not_for_later_events() {
    let (_pg, pool) = setup().await;
    let (_, out) = call(
        &pool,
        HR,
        "POST",
        "/v1/closings",
        Some(json!({"employmentIds": [id(job(EWA))], "periodContaining": "2026-04-15"})),
    )
    .await;
    let job_id = uuid::Uuid::parse_str(out["jobId"].as_str().unwrap()).unwrap();
    sqlx::query(
        "UPDATE closing_jobs SET snapshot = '{\"attendance.events\": {\"0\": 1000}}' WHERE id = $1",
    )
    .bind(job_id)
    .execute(&pool)
    .await
    .unwrap();
    let offset = |next: i64| {
        let pool = pool.clone();
        async move {
            sqlx::query(
                "INSERT INTO consumer_offsets (topic, partition, next_offset) VALUES ('attendance.events', 0, $1)
                 ON CONFLICT (topic, partition) DO UPDATE SET next_offset = EXCLUDED.next_offset",
            )
            .bind(next)
            .execute(&pool)
            .await
            .unwrap();
        }
    };
    offset(990).await;
    run_jobs(&pool).await;
    let pending = job_of(&pool, HR, &out["jobId"]).await;
    assert_eq!(
        (pending["done"].clone(), pending["waitingForCopies"].clone()),
        (json!(false), json!(true))
    );
    offset(1000).await;
    run_jobs(&pool).await;
    assert_eq!(
        job_of(&pool, HR, &out["jobId"]).await["result"]["closed"],
        json!([id(job(EWA))])
    );
}

#[tokio::test]
async fn deleted_person_leaves_closing_tombstones() {
    let (_pg, pool) = setup().await;
    approve(&pool, PIOTR, json!({"items": [item(ANNA)]})).await;
    run_jobs(&pool).await;
    let mut conn = pool.acquire().await.unwrap();
    let (republished, _) = (adapters::closings::SOURCE_CLOSINGS.page)(&mut conn, None, None, 10)
        .await
        .unwrap();
    assert_eq!(republished.len(), 1);
    copies::forget_persons(&mut conn, &[id(ANNA)])
        .await
        .unwrap();
    let events = closing_events(&pool).await;
    assert_eq!(events.len(), 2);
    assert_eq!(events[1].1, None);
}

async fn close(pool: &PgPool, person: u128, day: &str) {
    let body = json!({"employmentIds": [id(job(person))], "periodContaining": day});
    let (status, out) = call(pool, HR, "POST", "/v1/closings", Some(body)).await;
    assert_eq!(status, StatusCode::ACCEPTED, "{out}");
    run_jobs(pool).await;
    assert_eq!(
        job_of(pool, HR, &out["jobId"]).await["result"]["closed"],
        json!([id(job(person))])
    );
}

async fn recalculate(pool: &PgPool) {
    while adapters::settlement::process_next(pool, adapters::access::today())
        .await
        .unwrap()
        > 0
    {}
}

async fn closing_state(pool: &PgPool, person: u128, start: &str) -> (String, i64) {
    sqlx::query_as(
        "SELECT state, version FROM closings WHERE employment_id = $1 AND period_start = $2::date",
    )
    .bind(id(job(person)))
    .bind(start)
    .fetch_one(pool)
    .await
    .unwrap()
}

fn history_uri(person: u128, start: &str) -> String {
    format!("/v1/employments/{}/settlements/{start}", id(job(person)))
}

#[tokio::test]
async fn t52_late_event_marks_the_closing_changed_and_carry_over_moves_the_difference() {
    let (_pg, pool) = setup().await;
    close(&pool, EWA, "2026-04-15").await;
    recalculate(&pool).await;
    assert_eq!(
        closing_state(&pool, EWA, APRIL).await,
        ("closed".to_owned(), 1)
    );

    let late = date(2026, 4, 30);
    events(
        &pool,
        EWA,
        &[
            (20, late, 8, AttendanceEventKind::In),
            (21, late, 12, AttendanceEventKind::Out),
        ],
    )
    .await;
    copies::persons_changed(&pool, &[id(EWA)], copies::ChangeSource::AttendanceEvent)
        .await
        .unwrap();
    recalculate(&pool).await;
    assert_eq!(
        closing_state(&pool, EWA, APRIL).await,
        ("changed_after_close".to_owned(), 2)
    );
    let (_, history) = call(&pool, HR, "GET", &history_uri(EWA, APRIL), None).await;
    assert_eq!(history["period"]["state"], "changed_after_close");
    let diff = history["closingDiffs"]
        .as_array()
        .unwrap()
        .iter()
        .find(|d| d["measure"] == "presence_net")
        .unwrap_or_else(|| panic!("{history}"));
    assert_eq!(
        diff["after"].as_i64().unwrap() - diff["before"].as_i64().unwrap(),
        240
    );
    assert_eq!(diff["sources"], json!(["attendance_event"]));

    let uri = format!(
        "/v1/employments/{}/closings/{APRIL}/carry-over",
        id(job(EWA))
    );
    let (status, out) = call(
        &pool,
        HR,
        "POST",
        &uri,
        Some(json!({"reason": "spóźnione odbicie"})),
    )
    .await;
    assert_eq!(status, StatusCode::NO_CONTENT, "{out}");
    recalculate(&pool).await;
    assert_eq!(
        closing_state(&pool, EWA, APRIL).await,
        ("closed".to_owned(), 3)
    );
    let moved: i64 = sqlx::query_scalar(
        "SELECT count(*) FROM corrections WHERE person_id = $1 AND op->>'kind' = 'adjust_period' AND reason LIKE 'przeniesienie z okresu 2026-04-01%'",
    )
    .bind(id(EWA))
    .fetch_one(&pool)
    .await
    .unwrap();
    assert!(moved > 0);
    let (status, _) = call(
        &pool,
        HR,
        "POST",
        &uri,
        Some(json!({"reason": "jeszcze raz"})),
    )
    .await;
    assert_eq!(
        status,
        StatusCode::CONFLICT,
        "only a changed closing can be carried over"
    );
}

#[tokio::test]
async fn reopened_closing_can_be_closed_again() {
    let (_pg, pool) = setup().await;
    close(&pool, EWA, "2026-04-15").await;
    let uri = format!("/v1/employments/{}/closings/{APRIL}/reopen", id(job(EWA)));
    let (status, _) = call(&pool, PIOTR, "POST", &uri, Some(json!({"reason": "błąd"}))).await;
    assert_eq!(
        status,
        StatusCode::FORBIDDEN,
        "reopening needs period.reopen"
    );
    let (status, out) = call(&pool, HR, "POST", &uri, Some(json!({"reason": ""}))).await;
    assert_eq!(
        (status, out["code"].clone()),
        (StatusCode::BAD_REQUEST, json!("reason_required"))
    );
    allow_reopen(&pool).await;
    let (status, out) = call(&pool, HR, "POST", &uri, Some(json!({"reason": "błąd"}))).await;
    assert_eq!(status, StatusCode::NO_CONTENT, "{out}");
    assert_eq!(
        closing_state(&pool, EWA, APRIL).await,
        ("reopened".to_owned(), 2)
    );
    assert_eq!(period(&pool, HR, EWA).await["period"]["state"], "reopened");
    close(&pool, EWA, "2026-04-15").await;
    assert_eq!(
        closing_state(&pool, EWA, APRIL).await,
        ("closed".to_owned(), 3)
    );
}

#[tokio::test]
async fn frozen_balance_opens_the_next_period_until_the_earlier_one_is_reopened() {
    let (_pg, pool) = setup().await;
    allow_reopen(&pool).await;
    close(&pool, ANNA, "2026-03-15").await;
    close(&pool, ANNA, APRIL).await;
    recalculate(&pool).await;

    let uri = format!("/v1/employments/{}/bank-opening", id(job(ANNA)));
    let (status, out) = call(
        &pool,
        HR,
        "POST",
        &uri,
        Some(json!({"date": "2026-03-10", "minutes": -60, "reason": "z poprzedniego systemu"})),
    )
    .await;
    assert_eq!(status, StatusCode::NO_CONTENT, "{out}");
    recalculate(&pool).await;
    assert_eq!(
        closing_state(&pool, ANNA, "2026-03-01").await.0,
        "changed_after_close"
    );
    assert_eq!(
        closing_state(&pool, ANNA, APRIL).await.0,
        "closed",
        "F2: April opens with the frozen March balance"
    );

    let reopen = format!(
        "/v1/employments/{}/closings/2026-03-01/reopen",
        id(job(ANNA))
    );
    let (status, _) = call(
        &pool,
        HR,
        "POST",
        &reopen,
        Some(json!({"reason": "saldo startowe"})),
    )
    .await;
    assert_eq!(status, StatusCode::NO_CONTENT);
    recalculate(&pool).await;
    assert_eq!(
        closing_state(&pool, ANNA, APRIL).await.0,
        "changed_after_close",
        "F3: the new March balance opens April"
    );
    let (_, history) = call(&pool, HR, "GET", &history_uri(ANNA, APRIL), None).await;
    let bank = history["closingDiffs"]
        .as_array()
        .unwrap()
        .iter()
        .find(|d| d["measure"] == "time_bank_balance")
        .unwrap_or_else(|| panic!("{history}"));
    assert_eq!(
        (bank["before"].as_i64(), bank["after"].as_i64()),
        (Some(0), Some(-60))
    );
}

async fn allow_reopen(pool: &PgPool) {
    let mut conn = pool.acquire().await.unwrap();
    copies::upsert_roles(
        &mut conn,
        &[Versioned {
            version: 2,
            value: Role {
                id: id(HR_ROLE),
                permissions: vec![
                    "settlement.approve".to_owned(),
                    "period.close".to_owned(),
                    "period.reopen".to_owned(),
                ],
            },
        }],
    )
    .await
    .unwrap();
}

async fn report(
    pool: &PgPool,
    person: u128,
    range: engine::DateRange,
) -> Vec<adapters::proto::clockwise::worktime::v1::EmploymentResult> {
    let ids = [PersonId(id(person))];
    let loaded = adapters::load(pool, &ids, range).await.unwrap();
    let frozen = adapters::reports::frozen_results(pool, &ids, range)
        .await
        .unwrap();
    adapters::reports::person_results(
        &loaded[0],
        frozen.get(&id(person)).map_or(&[][..], Vec::as_slice),
        range,
    )
}

#[tokio::test]
async fn closed_period_report_equals_the_report_before_closing_even_after_late_events() {
    let (_pg, pool) = setup().await;
    let april = engine::DateRange {
        start: date(2026, 4, 1),
        end: date(2026, 4, 30),
    };
    let march_to_april = engine::DateRange {
        start: date(2026, 3, 1),
        end: date(2026, 4, 30),
    };
    let before = report(&pool, EWA, april).await;
    let wide_before = report(&pool, EWA, march_to_april).await;
    close(&pool, EWA, "2026-04-15").await;
    let late = date(2026, 4, 30);
    events(
        &pool,
        EWA,
        &[
            (30, late, 8, AttendanceEventKind::In),
            (31, late, 12, AttendanceEventKind::Out),
        ],
    )
    .await;

    assert_eq!(report(&pool, EWA, april).await, before);
    assert_eq!(report(&pool, EWA, march_to_april).await, wide_before);
}
