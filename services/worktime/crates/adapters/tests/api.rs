#![allow(clippy::unwrap_used, reason = "integration test")]

#[allow(dead_code, reason = "helpers shared by several test binaries")]
mod common;

use adapters::copies::{self, PlanMonth};
use axum::Router;
use axum::body::Body;
use axum::http::{Request, StatusCode, header};
use common::*;
use engine::{DayPlan, DayType, EmploymentId, IssueKind, PersonId, Shift};
use jiff::civil::date;
use jiff::tz::TimeZone;
use serde_json::{Value, json};
use sqlx::PgPool;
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

async fn setup() -> (impl Drop, PgPool, Router) {
    let (pg, pool) = db().await;
    let router = adapters::http::router(pool.clone());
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
    let r = engine::DateRange {
        start: day,
        end: day,
    };
    let no_policy = || async {
        let loaded = adapters::load(&pool, &[person], r).await.unwrap();
        engine::calculate(&loaded[0].input, r)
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
