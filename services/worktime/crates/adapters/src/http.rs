use crate::access::Actor;
use axum::Json;
use axum::extract::rejection::{JsonRejection, PathRejection, QueryRejection};
use axum::extract::{FromRequest, FromRequestParts, State};
use axum::http::StatusCode;
use axum::response::{IntoResponse, Response};
use engine::policy::KpViolation;
use engine::{Calculation, DateRange, PersonId, PolicyVersion};
use jiff::{ToSpan, civil};
use serde::{Deserialize, Serialize};
use sqlx::PgPool;
use std::sync::OnceLock;
use tokio::sync::Semaphore;
use utoipa::openapi::content::ContentBuilder;
use utoipa::openapi::response::ResponseBuilder;
use utoipa::openapi::security::{HttpAuthScheme, HttpBuilder, SecurityRequirement, SecurityScheme};
use utoipa::openapi::{OpenApi, Ref, RefOr};
use utoipa::{IntoParams, OpenApi as _, ToSchema};
use utoipa_axum::router::OpenApiRouter;
use utoipa_axum::routes;
use uuid::Uuid;

use crate::policies::{self, Refusal, Target};

mod changes;
mod corrections;
mod events;
mod impact;
mod overview;
mod settlements;

#[derive(utoipa::OpenApi)]
#[openapi(
    info(title = "ClockWise worktime API", version = "1.0.0"),
    servers((url = "/worktime"))
)]
struct Doc;

pub fn router(pool: PgPool) -> axum::Router {
    let (router, _) = parts();
    router.with_state(pool)
}

pub fn trusted_router(pool: PgPool) -> axum::Router {
    router(pool).layer(axum::Extension(crate::access::Trusted))
}

pub fn openapi() -> OpenApi {
    let mut api = parts().1;
    api.info.description = None;
    api.info.license = None;
    for item in api.paths.paths.values_mut() {
        for operation in [
            &mut item.get,
            &mut item.put,
            &mut item.post,
            &mut item.delete,
            &mut item.patch,
        ]
        .into_iter()
        .flatten()
        {
            for (status, reason) in [("401", "Unauthorized"), ("403", "Forbidden")] {
                operation.responses.responses.insert(
                    status.to_owned(),
                    RefOr::T(
                        ResponseBuilder::new()
                            .description(reason)
                            .content(
                                "application/problem+json",
                                ContentBuilder::new()
                                    .schema(Some(Ref::from_schema_name("Problem")))
                                    .build(),
                            )
                            .build(),
                    ),
                );
            }
            for (status, response) in &mut operation.responses.responses {
                if let RefOr::T(response) = response
                    && response.description.is_empty()
                {
                    response.description = status
                        .parse::<u16>()
                        .ok()
                        .and_then(|s| StatusCode::from_u16(s).ok())
                        .and_then(|s| s.canonical_reason())
                        .unwrap_or_default()
                        .to_owned();
                }
            }
        }
    }
    api.components.get_or_insert_default().add_security_scheme(
        "bearerAuth",
        SecurityScheme::Http(
            HttpBuilder::new()
                .scheme(HttpAuthScheme::Bearer)
                .bearer_format("JWT")
                .build(),
        ),
    );
    api.security = Some(vec![SecurityRequirement::new(
        "bearerAuth",
        Vec::<String>::new(),
    )]);
    api
}

fn parts() -> (axum::Router<PgPool>, OpenApi) {
    OpenApiRouter::with_openapi(Doc::openapi())
        .routes(routes!(create_policy, list_policies))
        .routes(routes!(get_policy))
        .routes(routes!(add_version))
        .routes(routes!(archive_policy))
        .routes(routes!(assign_department))
        .routes(routes!(department_timeline))
        .routes(routes!(assign_employment))
        .routes(routes!(employment_timeline))
        .routes(routes!(calculation))
        .routes(routes!(changes::person_changes))
        .routes(routes!(changes::group_changes))
        .routes(routes!(events::original_events))
        .routes(routes!(overview::department_overview))
        .routes(routes!(impact::holiday_impact))
        .routes(routes!(
            corrections::create_correction,
            corrections::list_corrections
        ))
        .routes(routes!(
            corrections::create_request,
            corrections::list_requests
        ))
        .routes(routes!(corrections::get_request, corrections::decide))
        .routes(routes!(settlements::department_settlements))
        .routes(routes!(settlements::approve))
        .routes(routes!(settlements::request_verification))
        .routes(routes!(settlements::settlement_history))
        .routes(routes!(settlements::request_closing))
        .routes(routes!(settlements::closing_job))
        .routes(routes!(settlements::reopen))
        .routes(routes!(settlements::carry_over))
        .routes(routes!(settlements::bank_opening))
        .split_for_parts()
}

#[derive(Debug)]
enum ApiError {
    Unauthenticated,
    Forbidden,
    Validation(String),
    Kp(Vec<KpViolation>),
    Refused(Refusal),
    PersonNotFound,
    Rule(StatusCode, &'static str),
    Db(sqlx::Error),
    Internal(String),
}

impl From<crate::access::Unauthenticated> for ApiError {
    fn from(_: crate::access::Unauthenticated) -> Self {
        Self::Unauthenticated
    }
}

impl IntoResponse for crate::access::Unauthenticated {
    fn into_response(self) -> Response {
        ApiError::Unauthenticated.into_response()
    }
}

#[derive(Deserialize, IntoParams)]
#[serde(rename_all = "camelCase")]
#[into_params(parameter_in = Query)]
struct DryRun {
    dry_run: Option<bool>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize, ToSchema)]
#[serde(rename_all = "camelCase")]
struct PolicyImpact {
    affected_employments: i64,
    closed_periods: i64,
}

#[derive(Serialize, ToSchema)]
#[serde(untagged)]
enum AssignResult {
    Timeline(Vec<TimelineEntry>),
    Impact(PolicyImpact),
}

async fn past_guard(
    pool: &PgPool,
    actor: Actor,
    change: crate::load::PolicyChange,
    from: civil::Date,
    dry_run: bool,
    acknowledged: Option<PolicyImpact>,
) -> Result<Option<PolicyImpact>, ApiError> {
    if matches!(actor, Actor::Trusted) && !dry_run {
        return Ok(None);
    }
    let today = crate::access::today();
    let impact = if from < today {
        if let Actor::Person(a) = actor {
            let model = crate::access::model(pool, a, &[]).await?;
            if !crate::access::organization_wide(&model, a, "policy.edit_past") {
                return Err(ApiError::Rule(StatusCode::FORBIDDEN, "edit_past_forbidden"));
            }
        }
        let i = crate::load::policy_impact(pool, change, from, today)
            .await
            .map_err(|e| ApiError::Internal(e.to_string()))?;
        PolicyImpact {
            affected_employments: i.employments,
            closed_periods: i.closed_periods,
        }
    } else {
        PolicyImpact {
            affected_employments: 0,
            closed_periods: 0,
        }
    };
    if dry_run {
        return Ok(Some(impact));
    }
    if from < today && acknowledged != Some(impact) {
        return Err(ApiError::Rule(StatusCode::CONFLICT, "impact_changed"));
    }
    Ok(None)
}
async fn policy_admin(pool: &PgPool, actor: Actor) -> Result<(), ApiError> {
    match actor {
        Actor::Trusted => Ok(()),
        Actor::Person(a) => {
            let model = crate::access::model(pool, a, &[]).await?;
            if crate::access::organization_wide(&model, a, "policy.configure") {
                Ok(())
            } else {
                Err(ApiError::Forbidden)
            }
        }
    }
}

impl From<sqlx::Error> for ApiError {
    fn from(e: sqlx::Error) -> Self {
        match e.as_database_error() {
            Some(d)
                if d.code().as_deref() == Some("23514")
                    && d.message().starts_with("no partition of relation") =>
            {
                Self::Rule(
                    StatusCode::UNPROCESSABLE_ENTITY,
                    "correction_outside_hot_data_window",
                )
            }
            _ => Self::Db(e),
        }
    }
}

impl From<Refusal> for ApiError {
    fn from(r: Refusal) -> Self {
        Self::Refused(r)
    }
}

impl From<JsonRejection> for ApiError {
    fn from(r: JsonRejection) -> Self {
        Self::Validation(r.body_text())
    }
}

impl From<PathRejection> for ApiError {
    fn from(r: PathRejection) -> Self {
        Self::Validation(r.body_text())
    }
}

impl From<QueryRejection> for ApiError {
    fn from(r: QueryRejection) -> Self {
        Self::Validation(r.body_text())
    }
}

impl IntoResponse for ApiError {
    fn into_response(self) -> Response {
        let none = serde_json::Map::new;
        let (status, code, detail, extensions) = match self {
            Self::Unauthenticated => (StatusCode::UNAUTHORIZED, "unauthenticated", None, none()),
            Self::Forbidden => (StatusCode::FORBIDDEN, "forbidden", None, none()),
            Self::Validation(detail) => {
                (StatusCode::BAD_REQUEST, "validation", Some(detail), none())
            }
            Self::Kp(violations) => {
                let mut ext = none();
                ext.insert(
                    "violations".to_owned(),
                    serde_json::to_value(violations).unwrap_or_default(),
                );
                (StatusCode::UNPROCESSABLE_ENTITY, "kp_violation", None, ext)
            }
            Self::Refused(r) => {
                let (status, code) = match r {
                    Refusal::PolicyNotFound => (StatusCode::NOT_FOUND, "policy_not_found"),
                    Refusal::PolicyArchived => (StatusCode::CONFLICT, "policy_archived"),
                    Refusal::PolicyInUse => (StatusCode::CONFLICT, "policy_in_use"),
                    Refusal::BeforeCurrent => (StatusCode::CONFLICT, "assignment_before_current"),
                    Refusal::VersionExists => (StatusCode::BAD_REQUEST, "validation"),
                };
                let detail = (r == Refusal::VersionExists)
                    .then(|| "a version with this validFrom already exists".to_owned());
                (status, code, detail, none())
            }
            Self::PersonNotFound => (StatusCode::NOT_FOUND, "person_not_found", None, none()),
            Self::Rule(status, code) => (status, code, None, none()),
            Self::Db(e) => {
                tracing::error!(error = %e, "database");
                (StatusCode::INTERNAL_SERVER_ERROR, "internal", None, none())
            }
            Self::Internal(e) => {
                tracing::error!(error = %e, "internal");
                (StatusCode::INTERNAL_SERVER_ERROR, "internal", None, none())
            }
        };
        infra::server::problem(status, code, detail, extensions)
    }
}

#[derive(FromRequest)]
#[from_request(via(axum::Json), rejection(ApiError))]
struct Body<T>(T);

#[derive(FromRequestParts)]
#[from_request(via(axum::extract::Path), rejection(ApiError))]
struct PathId<T>(T);

#[derive(FromRequestParts)]
#[from_request(via(axum::extract::Query), rejection(ApiError))]
struct Query<T>(T);

#[derive(Serialize, ToSchema)]
#[serde(rename_all = "camelCase")]
struct Problem {
    #[serde(rename = "type")]
    kind: String,
    title: String,
    status: u16,
    code: String,
    detail: Option<String>,
    trace_id: String,
    violations: Option<Vec<KpViolation>>,
}

#[derive(Debug, Clone, Copy, Serialize, Deserialize, ToSchema)]
#[serde(rename_all = "snake_case")]
enum PolicyStatus {
    Active,
    Archived,
}

impl From<policies::Status> for PolicyStatus {
    fn from(s: policies::Status) -> Self {
        match s {
            policies::Status::Active => Self::Active,
            policies::Status::Archived => Self::Archived,
        }
    }
}

#[derive(Deserialize, ToSchema)]
#[serde(rename_all = "camelCase")]
struct NewVersion {
    #[schema(value_type = String, format = Date)]
    valid_from: civil::Date,
    content: PolicyVersion,
    acknowledged_impact: Option<PolicyImpact>,
}

#[derive(Deserialize, ToSchema)]
#[serde(rename_all = "camelCase")]
struct NewPolicy {
    name: String,
    first_version: NewVersion,
}

#[derive(Serialize, ToSchema)]
#[serde(rename_all = "camelCase")]
struct VersionView {
    #[schema(value_type = String, format = Date)]
    valid_from: civil::Date,
    content: PolicyVersion,
}

#[derive(Serialize, ToSchema)]
#[serde(rename_all = "camelCase")]
struct PolicySummary {
    id: Uuid,
    name: String,
    status: PolicyStatus,
}

#[derive(Serialize, ToSchema)]
#[serde(rename_all = "camelCase")]
struct Policy {
    id: Uuid,
    name: String,
    status: PolicyStatus,
    versions: Vec<VersionView>,
}

#[derive(Deserialize, IntoParams)]
#[into_params(parameter_in = Query)]
struct ListQuery {
    status: Option<PolicyStatus>,
}

#[derive(Deserialize, ToSchema)]
#[serde(rename_all = "camelCase")]
struct AssignPolicy {
    policy_id: Option<Uuid>,
    #[schema(value_type = String, format = Date)]
    from: civil::Date,
    acknowledged_impact: Option<PolicyImpact>,
}

#[derive(Serialize, ToSchema)]
#[serde(rename_all = "camelCase")]
struct TimelineEntry {
    policy_id: Option<Uuid>,
    #[schema(value_type = String, format = Date)]
    from: civil::Date,
    #[schema(value_type = Option<String>, format = Date)]
    until: Option<civil::Date>,
}

fn timeline_view(entries: Vec<policies::Assignment>) -> Vec<TimelineEntry> {
    entries
        .into_iter()
        .map(|a| TimelineEntry {
            policy_id: a.policy,
            from: a.from,
            until: a.until,
        })
        .collect()
}

fn checked(version: NewVersion) -> Result<policies::Version, ApiError> {
    engine::policy::validate(&version.content).map_err(ApiError::Kp)?;
    Ok(policies::Version {
        valid_from: version.valid_from,
        content: version.content,
    })
}

async fn policy_view(pool: &PgPool, id: Uuid) -> Result<Policy, ApiError> {
    let detail = policies::get(pool, id)
        .await?
        .ok_or(ApiError::Refused(Refusal::PolicyNotFound))?;
    Ok(Policy {
        id: detail.summary.id,
        name: detail.summary.name,
        status: detail.summary.status.into(),
        versions: detail
            .versions
            .into_iter()
            .map(|v| VersionView {
                valid_from: v.valid_from,
                content: v.content,
            })
            .collect(),
    })
}

#[utoipa::path(post, path = "/v1/policies", request_body = NewPolicy, responses(
    (status = 201, body = Policy),
    (status = 400, body = Problem, content_type = "application/problem+json"),
    (status = 422, body = Problem, content_type = "application/problem+json"),
))]
async fn create_policy(
    State(pool): State<PgPool>,
    actor: Actor,
    Body(body): Body<NewPolicy>,
) -> Result<(StatusCode, Json<Policy>), ApiError> {
    policy_admin(&pool, actor).await?;
    if body.name.trim().is_empty() {
        return Err(ApiError::Validation("name must not be empty".to_owned()));
    }
    let first = checked(body.first_version)?;
    let id = policies::create(&pool, body.name.trim(), &first).await?;
    Ok((StatusCode::CREATED, Json(policy_view(&pool, id).await?)))
}

#[utoipa::path(get, path = "/v1/policies", params(ListQuery), responses(
    (status = 200, body = Vec<PolicySummary>),
    (status = 400, body = Problem, content_type = "application/problem+json"),
))]
async fn list_policies(
    State(pool): State<PgPool>,
    Query(query): Query<ListQuery>,
) -> Result<Json<Vec<PolicySummary>>, ApiError> {
    let status = query.status.map(|s| match s {
        PolicyStatus::Active => policies::Status::Active,
        PolicyStatus::Archived => policies::Status::Archived,
    });
    let list = policies::list(&pool, status).await?;
    Ok(Json(
        list.into_iter()
            .map(|p| PolicySummary {
                id: p.id,
                name: p.name,
                status: p.status.into(),
            })
            .collect(),
    ))
}

#[utoipa::path(get, path = "/v1/policies/{id}", params(("id" = Uuid, Path)), responses(
    (status = 200, body = Policy),
    (status = 404, body = Problem, content_type = "application/problem+json"),
))]
async fn get_policy(
    State(pool): State<PgPool>,
    PathId(id): PathId<Uuid>,
) -> Result<Json<Policy>, ApiError> {
    Ok(Json(policy_view(&pool, id).await?))
}

#[utoipa::path(post, path = "/v1/policies/{id}/versions", params(("id" = Uuid, Path), DryRun),
    request_body = NewVersion, responses(
    (status = 201, body = Policy),
    (status = 200, body = PolicyImpact),
    (status = 403, body = Problem, content_type = "application/problem+json"),
    (status = 400, body = Problem, content_type = "application/problem+json"),
    (status = 404, body = Problem, content_type = "application/problem+json"),
    (status = 409, body = Problem, content_type = "application/problem+json"),
    (status = 422, body = Problem, content_type = "application/problem+json"),
))]
async fn add_version(
    State(pool): State<PgPool>,
    actor: Actor,
    PathId(id): PathId<Uuid>,
    Query(dry): Query<DryRun>,
    Body(body): Body<NewVersion>,
) -> Result<Response, ApiError> {
    policy_admin(&pool, actor).await?;
    if let Some(impact) = past_guard(
        &pool,
        actor,
        crate::load::PolicyChange::Version(id),
        body.valid_from,
        dry.dry_run.unwrap_or(false),
        body.acknowledged_impact,
    )
    .await?
    {
        return Ok(Json(impact).into_response());
    }
    let version = checked(body)?;
    policies::add_version(&pool, id, &version).await??;
    Ok((StatusCode::CREATED, Json(policy_view(&pool, id).await?)).into_response())
}

#[utoipa::path(post, path = "/v1/policies/{id}/archive", params(("id" = Uuid, Path)), responses(
    (status = 200, body = Policy),
    (status = 404, body = Problem, content_type = "application/problem+json"),
    (status = 409, body = Problem, content_type = "application/problem+json"),
))]
async fn archive_policy(
    State(pool): State<PgPool>,
    actor: Actor,
    PathId(id): PathId<Uuid>,
) -> Result<Json<Policy>, ApiError> {
    policy_admin(&pool, actor).await?;
    let today = jiff::Timestamp::now()
        .to_zoned_datetime(jiff::tz::TimeZone::UTC)
        .date();
    policies::archive(&pool, id, today).await??;
    Ok(Json(policy_view(&pool, id).await?))
}

async fn assign(
    pool: &PgPool,
    actor: Actor,
    target: Target,
    dry_run: bool,
    body: AssignPolicy,
) -> Result<Json<AssignResult>, ApiError> {
    let change = match target {
        Target::Department(d) => crate::load::PolicyChange::Department(d),
        Target::Employment(e) => crate::load::PolicyChange::Employment(e),
    };
    if let Some(impact) = past_guard(
        pool,
        actor,
        change,
        body.from,
        dry_run,
        body.acknowledged_impact,
    )
    .await?
    {
        return Ok(Json(AssignResult::Impact(impact)));
    }
    let timeline = policies::assign(pool, target, body.policy_id, body.from).await??;
    Ok(Json(AssignResult::Timeline(timeline_view(timeline))))
}

#[utoipa::path(put, path = "/v1/departments/{id}/policy", params(("id" = Uuid, Path), DryRun),
    request_body = AssignPolicy, responses(
    (status = 200, body = AssignResult),
    (status = 403, body = Problem, content_type = "application/problem+json"),
    (status = 400, body = Problem, content_type = "application/problem+json"),
    (status = 404, body = Problem, content_type = "application/problem+json"),
    (status = 409, body = Problem, content_type = "application/problem+json"),
))]
async fn assign_department(
    State(pool): State<PgPool>,
    actor: Actor,
    PathId(id): PathId<Uuid>,
    Query(dry): Query<DryRun>,
    Body(body): Body<AssignPolicy>,
) -> Result<Json<AssignResult>, ApiError> {
    policy_admin(&pool, actor).await?;
    if body.policy_id.is_none() {
        return Err(ApiError::Validation(
            "a department policy cannot be removed, only replaced".to_owned(),
        ));
    }
    assign(
        &pool,
        actor,
        Target::Department(id),
        dry.dry_run.unwrap_or(false),
        body,
    )
    .await
}

#[utoipa::path(put, path = "/v1/employments/{id}/policy", params(("id" = Uuid, Path), DryRun),
    request_body = AssignPolicy, responses(
    (status = 200, body = AssignResult),
    (status = 403, body = Problem, content_type = "application/problem+json"),
    (status = 400, body = Problem, content_type = "application/problem+json"),
    (status = 404, body = Problem, content_type = "application/problem+json"),
    (status = 409, body = Problem, content_type = "application/problem+json"),
))]
async fn assign_employment(
    State(pool): State<PgPool>,
    actor: Actor,
    PathId(id): PathId<Uuid>,
    Query(dry): Query<DryRun>,
    Body(body): Body<AssignPolicy>,
) -> Result<Json<AssignResult>, ApiError> {
    policy_admin(&pool, actor).await?;
    assign(
        &pool,
        actor,
        Target::Employment(id),
        dry.dry_run.unwrap_or(false),
        body,
    )
    .await
}

#[utoipa::path(get, path = "/v1/departments/{id}/policy-timeline", params(("id" = Uuid, Path)),
    responses((status = 200, body = Vec<TimelineEntry>)))]
async fn department_timeline(
    State(pool): State<PgPool>,
    PathId(id): PathId<Uuid>,
) -> Result<Json<Vec<TimelineEntry>>, ApiError> {
    Ok(Json(timeline_view(
        policies::timeline(&pool, Target::Department(id)).await?,
    )))
}

#[utoipa::path(get, path = "/v1/employments/{id}/policy-timeline", params(("id" = Uuid, Path)),
    responses((status = 200, body = Vec<TimelineEntry>)))]
async fn employment_timeline(
    State(pool): State<PgPool>,
    PathId(id): PathId<Uuid>,
) -> Result<Json<Vec<TimelineEntry>>, ApiError> {
    Ok(Json(timeline_view(
        policies::timeline(&pool, Target::Employment(id)).await?,
    )))
}

const MAX_RANGE_DAYS: i64 = 366;

#[derive(Deserialize, IntoParams)]
#[into_params(parameter_in = Query)]
struct CalculationRange {
    #[param(value_type = String, format = Date)]
    from: civil::Date,
    #[param(value_type = String, format = Date)]
    to: civil::Date,
}

impl From<crate::LoadError> for ApiError {
    fn from(e: crate::LoadError) -> Self {
        match e {
            crate::LoadError::Db(e) => Self::Db(e),
            crate::LoadError::Data(e) => Self::Internal(e),
        }
    }
}

fn date_range(from: civil::Date, to: civil::Date) -> Result<DateRange, ApiError> {
    if from > to {
        return Err(ApiError::Validation("from is after to".to_owned()));
    }
    let days = from
        .until(to)
        .map_err(|e| ApiError::Validation(e.to_string()))?
        .get_days();
    if i64::from(days) + 1 > MAX_RANGE_DAYS {
        return Err(ApiError::Validation(format!(
            "the range is longer than {MAX_RANGE_DAYS} days"
        )));
    }
    Ok(DateRange {
        start: from,
        end: to,
    })
}

#[utoipa::path(get, path = "/v1/persons/{id}/calculation",
    params(("id" = Uuid, Path), CalculationRange), responses(
    (status = 200, body = Calculation),
    (status = 400, body = Problem, content_type = "application/problem+json"),
    (status = 404, body = Problem, content_type = "application/problem+json"),
))]
async fn calculation(
    State(pool): State<PgPool>,
    actor: Actor,
    PathId(id): PathId<Uuid>,
    Query(range): Query<CalculationRange>,
) -> Result<Response, ApiError> {
    let range = date_range(range.from, range.to)?;
    let _heavy = if range.start.saturating_add(LIGHT_RANGE_DAYS.days()) <= range.end {
        let limit = (pool.options().get_max_connections() as usize / 2).max(1);
        let permit = HEAVY
            .get_or_init(|| Semaphore::new(limit))
            .acquire()
            .await
            .map_err(|e| ApiError::Internal(e.to_string()))?;
        Some(permit)
    } else {
        None
    };
    let loaded = crate::load(&pool, &[PersonId(id)], range)
        .await?
        .pop()
        .ok_or(ApiError::PersonNotFound)?;
    let employments: Vec<Uuid> = loaded.input.employments.iter().map(|e| e.id.0).collect();
    let access = match actor {
        Actor::Person(a) if a != id => Some((a, crate::access::model(&pool, a, &[id]).await?)),
        _ => None,
    };
    let body = tokio::task::spawn_blocking(move || {
        let mut result = loaded.calculate(range, Some(jiff::Timestamp::now()));
        if let Some((a, model)) = &access
            && !crate::access::filter_calculation(model, *a, &employments, range, &mut result)
        {
            return Err(ApiError::Forbidden);
        }
        serde_json::to_vec(&result).map_err(|e| ApiError::Internal(e.to_string()))
    })
    .await
    .map_err(|e| ApiError::Internal(e.to_string()))??;
    Ok((
        [(axum::http::header::CONTENT_TYPE, "application/json")],
        body,
    )
        .into_response())
}

const LIGHT_RANGE_DAYS: i64 = 31;

static HEAVY: OnceLock<Semaphore> = OnceLock::new();
