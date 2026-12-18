#![allow(clippy::unwrap_used, reason = "integration test")]

#[allow(dead_code, reason = "helpers shared by several test binaries")]
mod common;

use adapters::copies::{self, PlanMonth};
use axum::Router;
use axum::body::Body;
use axum::http::{Request, StatusCode, header};
use common::*;
use engine::{
    AttendanceEvent, AttendanceEventId, AttendanceEventKind, DayPlan, DayType, EmploymentId,
    IssueKind, PersonId, Shift,
};
use jiff::civil::date;
use jiff::tz::TimeZone;
use serde_json::{Value, json};
use sqlx::PgPool;
use testcontainers_modules::postgres::Postgres;
use testcontainers_modules::testcontainers::ContainerAsync;
use tower::ServiceExt;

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

fn content(monthly: bool) -> Value {
    serde_json::to_value(sample_policy(monthly)).unwrap()
}

async fn create(router: &Router, name: &str, monthly: bool) -> String {
    let (status, body) = call(
        router,
        "POST",
        "/v1/policies",
        Some(json!({"name": name, "firstVersion": {"validFrom": "2000-01-01", "content": content(monthly)}})),
    )
    .await;
    assert_eq!(status, StatusCode::CREATED, "{body}");
    body["id"].as_str().unwrap().to_owned()
}

async fn setup() -> (ContainerAsync<Postgres>, PgPool, Router) {
    let (pg, pool) = db().await;
    let router = adapters::http::trusted_router(pool.clone());
    (pg, pool, router)
}

#[tokio::test]
async fn t36_supplement_below_labour_code_is_rejected() {
    let (_pg, _pool, router) = setup().await;
    let mut c = content(true);
    c["overtimeRateLower"] = json!(30);

    let (status, body) = call(
        &router,
        "POST",
        "/v1/policies",
        Some(json!({"name": "low", "firstVersion": {"validFrom": "2026-01-01", "content": c}})),
    )
    .await;

    assert_eq!(status, StatusCode::UNPROCESSABLE_ENTITY);
    assert_eq!(body["code"], "kp_violation");
    assert_eq!(body["violations"][0]["field"], "overtimeRateLower");
    assert_eq!(body["violations"][0]["minimum"], 50);
    assert_eq!(body["violations"][0]["actual"], 30);
}

#[tokio::test]
async fn new_version_keeps_the_old_one() {
    let (_pg, _pool, router) = setup().await;
    let id = create(&router, "basic", true).await;
    let mut next = content(true);
    next["paidBreak"] = json!(20);

    let (status, body) = call(
        &router,
        "POST",
        &format!("/v1/policies/{id}/versions"),
        Some(json!({"validFrom": "2027-01-01", "content": next})),
    )
    .await;

    assert_eq!(status, StatusCode::CREATED);
    assert_eq!(body["versions"].as_array().unwrap().len(), 2);
    assert_eq!(body["versions"][0]["content"], content(true));
    assert_eq!(body["versions"][1]["content"]["paidBreak"], 20);
    let (status, body) = call(
        &router,
        "POST",
        &format!("/v1/policies/{id}/versions"),
        Some(json!({"validFrom": "2027-01-01", "content": content(true)})),
    )
    .await;
    assert_eq!(status, StatusCode::BAD_REQUEST);
    assert_eq!(body["code"], "validation");
}

#[tokio::test]
async fn ending_an_employment_override_returns_to_the_department_policy() {
    let (_pg, pool, router) = setup().await;
    let (root, dept) = (id(100), id(101));
    department(&pool, root, None, Some("Europe/Warsaw")).await;
    department(&pool, dept, Some(root), None).await;
    let person = PersonId(id(1));
    employment(&pool, person, id(11), dept).await;
    let (monthly, quarterly) = (
        create(&router, "monthly", true).await,
        create(&router, "quarterly", false).await,
    );
    let put = |uri: String, body| {
        let router = router.clone();
        async move { call(&router, "PUT", &uri, Some(body)).await }
    };

    put(
        format!("/v1/departments/{dept}/policy"),
        json!({"policyId": monthly, "from": "2026-01-01"}),
    )
    .await;
    put(
        format!("/v1/employments/{}/policy", id(11)),
        json!({"policyId": quarterly, "from": "2026-04-01"}),
    )
    .await;
    let (status, timeline) = put(
        format!("/v1/employments/{}/policy", id(11)),
        json!({"policyId": null, "from": "2026-07-01"}),
    )
    .await;

    assert_eq!(status, StatusCode::OK);
    assert_eq!(
        timeline,
        json!([
            {"policyId": quarterly, "from": "2026-04-01", "until": "2026-06-30"},
            {"policyId": null, "from": "2026-07-01", "until": null},
        ])
    );
    let r = engine::DateRange {
        start: date(2026, 1, 1),
        end: date(2026, 12, 31),
    };
    let loaded = adapters::load(&pool, &[person], r).await.unwrap();
    let policy = &loaded[0].input.employments[0].policy;
    assert_eq!(policy.at(date(2026, 5, 1)), Some(&sample_policy(false)));
    assert_eq!(policy.at(date(2026, 8, 1)), Some(&sample_policy(true)));
}

#[tokio::test]
async fn t51_department_without_policy_blocks_until_assigned() {
    let (_pg, pool, router) = setup().await;
    let (root, store) = (id(100), id(102));
    department(&pool, root, None, Some("Europe/Warsaw")).await;
    department(&pool, store, Some(root), None).await;
    let person = PersonId(id(1));
    employment(&pool, person, id(11), store).await;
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
    let r = engine::DateRange {
        start: day,
        end: day,
    };
    let no_policy = || async {
        let loaded = adapters::load(&pool, &[person], r).await.unwrap();
        engine::calculate(&loaded[0].input, r, None)
            .issues
            .iter()
            .any(|i| i.kind == IssueKind::NoPolicy && i.blocks_closing)
    };

    assert!(no_policy().await);
    let policy = create(&router, "store", true).await;
    let (status, _) = call(
        &router,
        "PUT",
        &format!("/v1/departments/{store}/policy"),
        Some(json!({"policyId": policy, "from": "2026-01-01"})),
    )
    .await;
    assert_eq!(status, StatusCode::OK);
    assert!(!no_policy().await);
}

#[tokio::test]
async fn archiving_and_assignment_refusals() {
    let (_pg, _pool, router) = setup().await;
    let (used, unused) = (
        create(&router, "used", true).await,
        create(&router, "unused", true).await,
    );
    let dept = id(101);
    let put = |body| {
        let router = router.clone();
        async move {
            call(
                &router,
                "PUT",
                &format!("/v1/departments/{dept}/policy"),
                Some(body),
            )
            .await
        }
    };
    assert_eq!(
        put(json!({"policyId": used, "from": "2026-05-01"})).await.0,
        StatusCode::OK
    );

    let (status, body) = put(json!({"policyId": used, "from": "2026-04-01"})).await;
    assert_eq!(
        (status, body["code"].clone()),
        (StatusCode::CONFLICT, json!("assignment_before_current"))
    );
    let (status, body) = call(
        &router,
        "POST",
        &format!("/v1/policies/{used}/archive"),
        None,
    )
    .await;
    assert_eq!(
        (status, body["code"].clone()),
        (StatusCode::CONFLICT, json!("policy_in_use"))
    );
    let (status, body) = call(
        &router,
        "POST",
        &format!("/v1/policies/{unused}/archive"),
        None,
    )
    .await;
    assert_eq!(
        (status, body["status"].clone()),
        (StatusCode::OK, json!("archived"))
    );
    let (status, body) = put(json!({"policyId": unused, "from": "2026-09-01"})).await;
    assert_eq!(
        (status, body["code"].clone()),
        (StatusCode::CONFLICT, json!("policy_archived"))
    );
    let (status, body) = put(json!({"policyId": id(999), "from": "2026-09-01"})).await;
    assert_eq!(
        (status, body["code"].clone()),
        (StatusCode::NOT_FOUND, json!("policy_not_found"))
    );
    let (status, body) = call(&router, "GET", "/v1/policies?status=active", None).await;
    assert_eq!(status, StatusCode::OK);
    assert_eq!(body.as_array().unwrap().len(), 1);
}

#[tokio::test]
async fn malformed_requests_are_problem_details() {
    let (_pg, _pool, router) = setup().await;
    let (status, body) = call(&router, "POST", "/v1/policies", Some(json!({"name": "x"}))).await;
    assert_eq!(
        (status, body["code"].clone()),
        (StatusCode::BAD_REQUEST, json!("validation"))
    );
    let (status, body) = call(&router, "GET", "/v1/policies/not-a-uuid", None).await;
    assert_eq!(
        (status, body["code"].clone()),
        (StatusCode::BAD_REQUEST, json!("validation"))
    );
    let (status, body) = call(&router, "GET", &format!("/v1/policies/{}", id(5)), None).await;
    assert_eq!(
        (status, body["code"].clone()),
        (StatusCode::NOT_FOUND, json!("policy_not_found"))
    );
}

#[test]
fn spec_from_code_matches_the_contract() {
    let contract = include_str!("../../../../../contracts/openapi/worktime/v1.yaml");
    assert_eq!(adapters::http::openapi().to_yaml().unwrap(), contract);
}

#[test]
fn measure_catalog_matches_the_contract() {
    let contract = include_str!("../../../../../contracts/measures.yaml");
    let catalog: String = std::iter::once("measures:\n".to_owned())
        .chain(
            engine::Measure::ALL
                .iter()
                .map(|m| format!("  - {}\n", m.code())),
        )
        .collect();
    assert_eq!(catalog, contract);
}

async fn person_with_day(pool: &PgPool, events: &[(u128, i8, AttendanceEventKind)]) -> PersonId {
    let (root, dept) = (id(100), id(101));
    department(pool, root, None, Some("Europe/Warsaw")).await;
    department(pool, dept, Some(root), None).await;
    policy(pool, id(200), &sample_policy(true)).await;
    assign(pool, "department", dept, Some(id(200)), "2000-01-01").await;
    let person = PersonId(id(1));
    employment(pool, person, id(11), dept).await;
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
    copies::upsert_plans(pool, &[v(plan)]).await.unwrap();
    let rows: Vec<_> = events
        .iter()
        .map(|&(n, h, kind)| {
            v((
                person,
                AttendanceEvent {
                    id: AttendanceEventId(id(n)),
                    at: at(h),
                    kind,
                    uncertain: false,
                    remote: false,
                },
            ))
        })
        .collect();
    copies::upsert_attendance_events(pool, &rows).await.unwrap();
    person
}

#[tokio::test]
async fn calculation_of_a_day_matches_the_engine() {
    let (_pg, pool, router) = setup().await;
    let person = person_with_day(
        &pool,
        &[
            (1, 6, AttendanceEventKind::In),
            (2, 14, AttendanceEventKind::Out),
        ],
    )
    .await;

    let (status, body) = call(
        &router,
        "GET",
        &format!(
            "/v1/persons/{}/calculation?from=2026-03-02&to=2026-03-02",
            person.0
        ),
        None,
    )
    .await;

    assert_eq!(status, StatusCode::OK, "{body}");
    assert_eq!(body["days"][0]["measures"]["worked"], 480);
    assert_eq!(body["days"][0]["employmentId"], id(11).to_string());
    let r = engine::DateRange {
        start: date(2026, 3, 2),
        end: date(2026, 3, 2),
    };
    let loaded = adapters::load(&pool, &[person], r).await.unwrap();
    assert_eq!(
        body,
        serde_json::to_value(engine::calculate(&loaded[0].input, r, None)).unwrap()
    );
}

#[tokio::test]
async fn l11_live_calculation_shows_the_open_segment_in_progress() {
    let (_pg, pool, router) = setup().await;
    let person = person_with_day(&pool, &[]).await;
    let entered = jiff::Timestamp::now() - jiff::SignedDuration::from_hours(1);
    let event = AttendanceEvent {
        id: AttendanceEventId(id(1)),
        at: entered,
        kind: AttendanceEventKind::In,
        uncertain: false,
        remote: false,
    };
    copies::upsert_attendance_events(&pool, &[v((person, event))])
        .await
        .unwrap();
    let today = jiff::Timestamp::now()
        .to_zoned_datetime(TimeZone::get("Europe/Warsaw").unwrap())
        .date();
    let r = engine::DateRange {
        start: today.yesterday().unwrap(),
        end: today,
    };

    let (status, body) = call(
        &router,
        "GET",
        &format!(
            "/v1/persons/{}/calculation?from={}&to={}",
            person.0, r.start, r.end
        ),
        None,
    )
    .await;

    assert_eq!(status, StatusCode::OK, "{body}");
    assert_eq!(body["segments"][0]["inProgress"], json!(true), "{body}");
    let missing_out = |issues: &[engine::Issue]| {
        issues
            .iter()
            .any(|i| matches!(i.kind, IssueKind::MissingOut { .. }))
    };
    let loaded = adapters::load(&pool, &[person], r).await.unwrap();
    assert!(missing_out(&loaded[0].calculate(r, None).issues));
    assert!(
        !body["issues"]
            .as_array()
            .unwrap()
            .iter()
            .any(|i| i["code"] == "missing_out"),
        "{body}"
    );
}

#[tokio::test]
async fn more_calculations_than_the_limits_all_succeed_with_the_same_body() {
    let (_pg, pool, router) = setup().await;
    let person = person_with_day(
        &pool,
        &[
            (1, 6, AttendanceEventKind::In),
            (2, 14, AttendanceEventKind::Out),
        ],
    )
    .await;
    let month = format!(
        "/v1/persons/{}/calculation?from=2026-03-01&to=2026-03-31",
        person.0
    );
    let year = format!(
        "/v1/persons/{}/calculation?from=2026-01-01&to=2026-12-31",
        person.0
    );
    let response = router
        .clone()
        .oneshot(Request::get(&month).body(Body::empty()).unwrap())
        .await
        .unwrap();
    assert_eq!(response.headers()[header::CONTENT_TYPE], "application/json");
    let single = [
        call(&router, "GET", &month, None).await,
        call(&router, "GET", &year, None).await,
    ];
    let n = 4 * std::thread::available_parallelism().map_or(1, std::num::NonZero::get);

    let tasks: Vec<_> = (0..n)
        .flat_map(|_| [(0, month.clone()), (1, year.clone())])
        .map(|(i, uri)| {
            let router = router.clone();
            tokio::spawn(async move { (i, call(&router, "GET", &uri, None).await) })
        })
        .collect();

    for t in tasks {
        let (i, (status, body)) = t.await.unwrap();
        assert_eq!(status, StatusCode::OK, "{body}");
        assert_eq!(body, single[i].1);
    }
}

#[tokio::test]
async fn missing_out_is_a_blocking_issue_with_a_suggestion() {
    let (_pg, pool, router) = setup().await;
    let person = person_with_day(&pool, &[(1, 6, AttendanceEventKind::In)]).await;

    let (status, body) = call(
        &router,
        "GET",
        &format!(
            "/v1/persons/{}/calculation?from=2026-03-02&to=2026-03-02",
            person.0
        ),
        None,
    )
    .await;

    assert_eq!(status, StatusCode::OK);
    let issue = body["issues"]
        .as_array()
        .unwrap()
        .iter()
        .find(|i| i["code"] == "missing_out")
        .unwrap();
    assert_eq!(issue["blocksClosing"], true);
    assert_eq!(issue["attendanceEvent"], id(1).to_string());
    assert_eq!(issue["suggestion"]["kind"], "out");
}

#[tokio::test]
async fn calculation_rejects_bad_ranges_and_unknown_people() {
    let (_pg, _pool, router) = setup().await;
    let person = id(1);
    let get = |query: &str| {
        let router = router.clone();
        let uri = format!("/v1/persons/{person}/calculation?{query}");
        async move { call(&router, "GET", &uri, None).await }
    };

    let (status, body) = get("from=2026-03-02&to=2026-03-01").await;
    assert_eq!(
        (status, body["code"].clone()),
        (StatusCode::BAD_REQUEST, json!("validation"))
    );
    let (status, _) = get("from=2026-01-01&to=2027-01-02").await;
    assert_eq!(status, StatusCode::BAD_REQUEST);
    let (status, _) = get("from=2026-01-01&to=2027-01-01").await;
    assert_eq!(status, StatusCode::NOT_FOUND);
    let (status, body) = get("from=2026-03-01&to=2026-03-31").await;
    assert_eq!(
        (status, body["code"].clone()),
        (StatusCode::NOT_FOUND, json!("person_not_found"))
    );
}

#[tokio::test]
async fn statement_timeout_ends_a_blocked_request() {
    let (pg, pool, _) = setup().await;
    let port = pg.get_host_port_ipv4(5432).await.unwrap();
    let url = format!("postgres://postgres:postgres@127.0.0.1:{port}/postgres");
    let limited = infra::db::pool(&url, &infra::db::PoolSettings::new(2, 0, "200ms")).unwrap();
    let router = adapters::http::trusted_router(limited);
    let mut lock = pool.begin().await.unwrap();
    sqlx::query("LOCK TABLE persons_copy IN ACCESS EXCLUSIVE MODE")
        .execute(&mut *lock)
        .await
        .unwrap();

    let started = std::time::Instant::now();
    let (status, body) = call(
        &router,
        "GET",
        &format!(
            "/v1/persons/{}/calculation?from=2026-03-01&to=2026-03-31",
            id(1)
        ),
        None,
    )
    .await;

    assert_eq!(
        (status, body["code"].clone()),
        (StatusCode::INTERNAL_SERVER_ERROR, json!("internal"))
    );
    assert!(started.elapsed() < std::time::Duration::from_secs(2));
    lock.rollback().await.unwrap();
}
