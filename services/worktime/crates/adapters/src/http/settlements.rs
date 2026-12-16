use std::collections::BTreeSet;

use axum::Json;
use axum::extract::State;
use axum::http::StatusCode;
use jiff::civil::Date;
use serde::{Deserialize, Serialize};
use sqlx::PgPool;
use sqlx::types::Json as Jsonb;
use utoipa::{IntoParams, ToSchema};
use uuid::Uuid;

use super::{ApiError, Body, PathId, Problem, Query};
use crate::access::{self, Actor};
use crate::approvals::{
    self, Approval, ApprovalRequest, Outcome, PERMISSION_APPROVE, PERMISSION_CLOSE, PeriodView,
    SettlementState, VerificationRequest,
};
use crate::copies::{DepartmentData, EmploymentData};

const MAX_ITEMS: usize = 500;

impl From<approvals::Error> for ApiError {
    fn from(e: approvals::Error) -> Self {
        match e {
            approvals::Error::Db(e) => Self::Db(e),
            other => Self::Internal(other.to_string()),
        }
    }
}

fn person(actor: Actor) -> Result<Uuid, ApiError> {
    match actor {
        Actor::Person(p) => Ok(p),
        Actor::Trusted => Err(ApiError::Unauthenticated),
    }
}

#[derive(Deserialize, IntoParams)]
#[serde(rename_all = "camelCase")]
#[into_params(parameter_in = Query)]
pub(super) struct PeriodQuery {
    #[param(value_type = String, format = Date)]
    period_containing: Date,
    subtree: Option<bool>,
}

#[derive(Serialize, ToSchema, Default)]
#[serde(rename_all = "camelCase")]
pub(super) struct Counts {
    open: usize,
    accepted: usize,
    awaiting_hr: usize,
    closed: usize,
    changed_after_close: usize,
    reopened: usize,
    blocked: usize,
    overdue: usize,
}

#[derive(Serialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub(super) struct DepartmentCounts {
    department_id: Uuid,
    counts: Counts,
}

#[derive(Serialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub(super) struct DepartmentSettlements {
    items: Vec<PeriodView>,
    counts: Counts,
    #[serde(skip_serializing_if = "Option::is_none")]
    by_department: Option<Vec<DepartmentCounts>>,
}

pub(super) async fn subtree(
    pool: &PgPool,
    root: Uuid,
    day: Date,
) -> Result<Option<BTreeSet<Uuid>>, ApiError> {
    let departments: Vec<(Uuid, Option<Uuid>)> =
        sqlx::query!(r#"SELECT id, data AS "data: Jsonb<DepartmentData>" FROM departments_copy"#)
            .fetch_all(pool)
            .await?
            .into_iter()
            .map(|r| (r.id, r.data.0.parent.at(day).copied().flatten()))
            .collect();
    if !departments.iter().any(|(id, _)| *id == root) {
        return Ok(None);
    }
    let mut out = BTreeSet::from([root]);
    loop {
        let before = out.len();
        for (id, parent) in &departments {
            if parent.is_some_and(|p| out.contains(&p)) {
                out.insert(*id);
            }
        }
        if out.len() == before {
            return Ok(Some(out));
        }
    }
}

#[utoipa::path(get, path = "/v1/departments/{id}/settlements",
    params(("id" = Uuid, Path), PeriodQuery), responses(
    (status = 200, body = DepartmentSettlements),
    (status = 400, body = Problem, content_type = "application/problem+json"),
    (status = 404, body = Problem, content_type = "application/problem+json"),
))]
pub(super) async fn department_settlements(
    State(pool): State<PgPool>,
    actor: Actor,
    PathId(department): PathId<Uuid>,
    Query(query): Query<PeriodQuery>,
) -> Result<Json<DepartmentSettlements>, ApiError> {
    let actor = person(actor)?;
    let day = query.period_containing;
    let Some(departments) = subtree(&pool, department, day).await? else {
        return Err(ApiError::Rule(
            StatusCode::NOT_FOUND,
            "department_not_found",
        ));
    };
    let employments: Vec<(Uuid, Uuid, Uuid)> = sqlx::query!(
        r#"SELECT id, person_id, data AS "data: Jsonb<EmploymentData>" FROM employments_copy"#
    )
    .fetch_all(&pool)
    .await?
    .into_iter()
    .filter_map(|r| {
        let d = *r.data.0.department.at(day)?;
        departments.contains(&d).then_some((r.id, r.person_id, d))
    })
    .collect();
    let persons: Vec<Uuid> = employments.iter().map(|e| e.1).collect();
    let model = access::model(&pool, actor, &persons).await?;
    let items: Vec<(Uuid, Date)> = employments.iter().map(|e| (e.0, day)).collect();
    let all = approvals::views(&pool, &items, access::today()).await?;
    let total = all.len();
    let visible: Vec<PeriodView> = all
        .into_iter()
        .filter(|v| {
            [PERMISSION_APPROVE, PERMISSION_CLOSE]
                .iter()
                .any(|p| model.covers_day(actor, p, v.employment_id, v.period_end))
        })
        .collect();
    if visible.is_empty() && total > 0 {
        return Err(ApiError::Forbidden);
    }
    let counts = count(visible.iter());
    if query.subtree.unwrap_or(false) {
        let of: std::collections::HashMap<Uuid, Uuid> =
            employments.iter().map(|e| (e.0, e.2)).collect();
        let by_department = departments
            .iter()
            .map(|d| DepartmentCounts {
                department_id: *d,
                counts: count(
                    visible
                        .iter()
                        .filter(|v| of.get(&v.employment_id) == Some(d)),
                ),
            })
            .collect();
        return Ok(Json(DepartmentSettlements {
            items: Vec::new(),
            counts,
            by_department: Some(by_department),
        }));
    }
    Ok(Json(DepartmentSettlements {
        items: visible,
        counts,
        by_department: None,
    }))
}

fn count<'a>(views: impl Iterator<Item = &'a PeriodView>) -> Counts {
    let mut counts = Counts::default();
    for v in views {
        match v.state {
            SettlementState::Open => counts.open += 1,
            SettlementState::Accepted => counts.accepted += 1,
            SettlementState::AwaitingHr => counts.awaiting_hr += 1,
            SettlementState::Closed => counts.closed += 1,
            SettlementState::ChangedAfterClose => counts.changed_after_close += 1,
            SettlementState::Reopened => counts.reopened += 1,
        }
        counts.blocked += usize::from(!v.blocking.is_empty());
        counts.overdue += usize::from(v.overdue);
    }
    counts
}

#[derive(Deserialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub(super) struct PeriodItem {
    employment_id: Uuid,
    #[schema(value_type = String, format = Date)]
    period_start: Date,
}

#[derive(Deserialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub(super) struct NewApprovals {
    items: Vec<PeriodItem>,
    #[serde(default)]
    to_hr: bool,
    comment: Option<String>,
    #[serde(default)]
    accept_warnings: bool,
}

#[derive(Serialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub(super) struct ApprovalResults {
    results: Vec<Outcome>,
}

#[utoipa::path(post, path = "/v1/settlement-approvals", request_body = NewApprovals, responses(
    (status = 200, body = ApprovalResults),
    (status = 400, body = Problem, content_type = "application/problem+json"),
))]
pub(super) async fn approve(
    State(pool): State<PgPool>,
    actor: Actor,
    Body(body): Body<NewApprovals>,
) -> Result<Json<ApprovalResults>, ApiError> {
    let actor = person(actor)?;
    if body.items.is_empty() || body.items.len() > MAX_ITEMS {
        return Err(ApiError::Validation(format!("items: 1..{MAX_ITEMS}")));
    }
    let comment = body
        .comment
        .as_deref()
        .map(str::trim)
        .filter(|c| !c.is_empty());
    if body.to_hr && comment.is_none() {
        return Err(ApiError::Rule(StatusCode::BAD_REQUEST, "comment_required"));
    }
    let items: Vec<(Uuid, Date)> = body
        .items
        .iter()
        .map(|i| (i.employment_id, i.period_start))
        .collect();
    let results = approvals::approve(
        &pool,
        &ApprovalRequest {
            actor,
            items: &items,
            to_hr: body.to_hr,
            comment,
            accept_warnings: body.accept_warnings,
            today: access::today(),
        },
    )
    .await?;
    Ok(Json(ApprovalResults { results }))
}

#[derive(Deserialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub(super) struct NewVerificationRequest {
    employment_id: Uuid,
    #[schema(value_type = String, format = Date)]
    period_start: Date,
    comment: String,
}

fn refusal(code: &'static str) -> ApiError {
    let status = match code {
        "unknown_period" => StatusCode::NOT_FOUND,
        _ => StatusCode::FORBIDDEN,
    };
    ApiError::Rule(status, code)
}

#[utoipa::path(post, path = "/v1/verification-requests", request_body = NewVerificationRequest, responses(
    (status = 204),
    (status = 400, body = Problem, content_type = "application/problem+json"),
    (status = 404, body = Problem, content_type = "application/problem+json"),
))]
pub(super) async fn request_verification(
    State(pool): State<PgPool>,
    actor: Actor,
    Body(body): Body<NewVerificationRequest>,
) -> Result<StatusCode, ApiError> {
    let actor = person(actor)?;
    let comment = body.comment.trim();
    if comment.is_empty() {
        return Err(ApiError::Rule(StatusCode::BAD_REQUEST, "comment_required"));
    }
    match approvals::request_verification(
        &pool,
        actor,
        body.employment_id,
        body.period_start,
        comment,
        access::today(),
    )
    .await?
    {
        None => Ok(StatusCode::NO_CONTENT),
        Some(code) => Err(refusal(code)),
    }
}

#[derive(Serialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub(super) struct SettlementHistory {
    period: PeriodView,
    approvals: Vec<Approval>,
    verification_requests: Vec<VerificationRequest>,
    closing_diffs: Vec<ClosingDiff>,
}

#[utoipa::path(get, path = "/v1/employments/{id}/settlements/{periodStart}",
    params(("id" = Uuid, Path), ("periodStart" = String, Path, format = Date)), responses(
    (status = 200, body = SettlementHistory),
    (status = 400, body = Problem, content_type = "application/problem+json"),
    (status = 404, body = Problem, content_type = "application/problem+json"),
))]
pub(super) async fn settlement_history(
    State(pool): State<PgPool>,
    actor: Actor,
    PathId((employment, start)): PathId<(Uuid, Date)>,
) -> Result<Json<SettlementHistory>, ApiError> {
    let actor = person(actor)?;
    let views = approvals::views(&pool, &[(employment, start)], access::today()).await?;
    let Some(period) = views.into_iter().find(|v| v.period_start == start) else {
        return Err(refusal("unknown_period"));
    };
    if period.person_id != actor {
        let model = access::model(&pool, actor, &[period.person_id]).await?;
        let allowed = [PERMISSION_APPROVE, PERMISSION_CLOSE]
            .iter()
            .any(|p| model.covers_day(actor, p, employment, period.period_end));
        if !allowed {
            return Err(ApiError::Forbidden);
        }
    }
    let (approvals, verification_requests) = approvals::history(&pool, employment, start).await?;
    let mut conn = pool.acquire().await?;
    let closing_diffs = crate::closings::current_diffs(&mut conn, employment, start)
        .await?
        .into_iter()
        .map(|(d, sources)| ClosingDiff {
            measure: d.measure,
            before: d.before,
            after: d.after,
            sources,
        })
        .collect();
    Ok(Json(SettlementHistory {
        period,
        approvals,
        verification_requests,
        closing_diffs,
    }))
}

#[derive(Serialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub(super) struct ClosingDiff {
    measure: String,
    before: i64,
    after: i64,
    sources: Vec<String>,
}

impl From<crate::closings::Error> for ApiError {
    fn from(e: crate::closings::Error) -> Self {
        match e {
            crate::closings::Error::Db(e) => Self::Db(e),
            other => Self::Internal(other.to_string()),
        }
    }
}

#[derive(Deserialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub(super) struct NewClosing {
    employment_ids: Option<Vec<Uuid>>,
    department_id: Option<Uuid>,
    #[schema(value_type = String, format = Date)]
    period_containing: Date,
}

#[derive(Serialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub(super) struct ClosingAccepted {
    job_id: Uuid,
}

#[utoipa::path(post, path = "/v1/closings", request_body = NewClosing, responses(
    (status = 202, body = ClosingAccepted),
    (status = 400, body = Problem, content_type = "application/problem+json"),
    (status = 404, body = Problem, content_type = "application/problem+json"),
))]
pub(super) async fn request_closing(
    State(pool): State<PgPool>,
    actor: Actor,
    Body(body): Body<NewClosing>,
) -> Result<(StatusCode, Json<ClosingAccepted>), ApiError> {
    let actor = person(actor)?;
    let day = body.period_containing;
    let employments: Vec<Uuid> = match (body.employment_ids, body.department_id) {
        (Some(ids), None) if !ids.is_empty() && ids.len() <= MAX_ITEMS => ids,
        (None, Some(department)) => {
            let Some(departments) = subtree(&pool, department, day).await? else {
                return Err(ApiError::Rule(
                    StatusCode::NOT_FOUND,
                    "department_not_found",
                ));
            };
            sqlx::query!(
                r#"SELECT id, data AS "data: Jsonb<EmploymentData>" FROM employments_copy"#
            )
            .fetch_all(&pool)
            .await?
            .into_iter()
            .filter(|r| {
                r.data
                    .0
                    .department
                    .at(day)
                    .is_some_and(|d| departments.contains(d))
            })
            .map(|r| r.id)
            .collect()
        }
        _ => {
            return Err(ApiError::Validation(format!(
                "either employmentIds (1..{MAX_ITEMS}) or departmentId"
            )));
        }
    };
    let model = access::model(&pool, actor, &[]).await?;
    let (all, departments) = model.departments(actor, PERMISSION_CLOSE, access::today());
    if !all && departments.is_empty() {
        return Err(ApiError::Forbidden);
    }
    let job = crate::closings::request(&pool, actor, &employments, day, false).await?;
    Ok((StatusCode::ACCEPTED, Json(ClosingAccepted { job_id: job })))
}

#[utoipa::path(get, path = "/v1/closing-jobs/{id}", params(("id" = Uuid, Path)), responses(
    (status = 200, body = crate::closings::Job),
    (status = 404, body = Problem, content_type = "application/problem+json"),
))]
pub(super) async fn closing_job(
    State(pool): State<PgPool>,
    actor: Actor,
    PathId(id): PathId<Uuid>,
) -> Result<Json<crate::closings::Job>, ApiError> {
    let actor = person(actor)?;
    match crate::closings::job(&pool, id).await? {
        Some((owner, job)) if owner == actor => Ok(Json(job)),
        Some(_) => Err(ApiError::Forbidden),
        None => Err(ApiError::Rule(StatusCode::NOT_FOUND, "job_not_found")),
    }
}

#[derive(Deserialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub(super) struct Reason {
    reason: String,
}

fn closing_refusal(code: &'static str) -> ApiError {
    let status = match code {
        "closing_not_found" | "unknown_employment" => StatusCode::NOT_FOUND,
        "forbidden" => StatusCode::FORBIDDEN,
        _ => StatusCode::CONFLICT,
    };
    ApiError::Rule(status, code)
}

fn reason(r: &Reason) -> Result<&str, ApiError> {
    let r = r.reason.trim();
    if r.is_empty() {
        return Err(ApiError::Rule(StatusCode::BAD_REQUEST, "reason_required"));
    }
    Ok(r)
}

#[utoipa::path(post, path = "/v1/employments/{id}/closings/{periodStart}/reopen",
    params(("id" = Uuid, Path), ("periodStart" = String, Path, format = Date)), request_body = Reason, responses(
    (status = 204),
    (status = 400, body = Problem, content_type = "application/problem+json"),
    (status = 404, body = Problem, content_type = "application/problem+json"),
    (status = 409, body = Problem, content_type = "application/problem+json"),
))]
pub(super) async fn reopen(
    State(pool): State<PgPool>,
    actor: Actor,
    PathId((employment, start)): PathId<(Uuid, Date)>,
    Body(body): Body<Reason>,
) -> Result<StatusCode, ApiError> {
    let actor = person(actor)?;
    match crate::closings::reopen(&pool, actor, employment, start, reason(&body)?).await? {
        None => Ok(StatusCode::NO_CONTENT),
        Some(code) => Err(closing_refusal(code)),
    }
}

#[utoipa::path(post, path = "/v1/employments/{id}/closings/{periodStart}/carry-over",
    params(("id" = Uuid, Path), ("periodStart" = String, Path, format = Date)), request_body = Reason, responses(
    (status = 204),
    (status = 400, body = Problem, content_type = "application/problem+json"),
    (status = 404, body = Problem, content_type = "application/problem+json"),
    (status = 409, body = Problem, content_type = "application/problem+json"),
))]
pub(super) async fn carry_over(
    State(pool): State<PgPool>,
    actor: Actor,
    PathId((employment, start)): PathId<(Uuid, Date)>,
    Body(body): Body<Reason>,
) -> Result<StatusCode, ApiError> {
    let actor = person(actor)?;
    match crate::closings::carry_over(
        &pool,
        actor,
        employment,
        start,
        reason(&body)?,
        access::today(),
    )
    .await?
    {
        None => Ok(StatusCode::NO_CONTENT),
        Some(code) => Err(closing_refusal(code)),
    }
}

#[derive(Deserialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub(super) struct BankOpening {
    #[schema(value_type = String, format = Date)]
    date: Date,
    minutes: i64,
    reason: String,
}

#[utoipa::path(post, path = "/v1/employments/{id}/bank-opening", params(("id" = Uuid, Path)),
    request_body = BankOpening, responses(
    (status = 204),
    (status = 400, body = Problem, content_type = "application/problem+json"),
    (status = 404, body = Problem, content_type = "application/problem+json"),
))]
pub(super) async fn bank_opening(
    State(pool): State<PgPool>,
    actor: Actor,
    PathId(employment): PathId<Uuid>,
    Body(body): Body<BankOpening>,
) -> Result<StatusCode, ApiError> {
    let actor = person(actor)?;
    let note = reason(&Reason {
        reason: body.reason.clone(),
    })?
    .to_owned();
    match crate::closings::bank_opening(&pool, actor, employment, body.date, body.minutes, &note)
        .await?
    {
        None => Ok(StatusCode::NO_CONTENT),
        Some(code) => Err(closing_refusal(code)),
    }
}
