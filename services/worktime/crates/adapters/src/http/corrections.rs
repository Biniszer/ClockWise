use std::collections::HashMap;

use axum::Json;
use axum::extract::State;
use axum::http::{HeaderMap, HeaderValue, StatusCode, header};
use axum::response::{IntoResponse, Response};
use base64::Engine;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use engine::{CorrectionId, PersonId};
use jiff::{Timestamp, Unit};
use serde::{Deserialize, Serialize};
use sqlx::PgPool;
use utoipa::{IntoParams, ToSchema};
use uuid::Uuid;

use super::{ApiError, Body, PathId, Problem, Query, date_range};
use crate::access::{self, Actor};
use crate::corrections::{
    self, Correction, CorrectionRequest, Days, Invalid, Op, State as RequestState,
};

const DEFAULT_LIMIT: u32 = 50;
const MAX_LIMIT: u32 = 500;

#[derive(Deserialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub(super) struct NewCorrection {
    id: Uuid,
    op: Op,
    reason: String,
}

#[derive(Deserialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub(super) struct NewCorrectionRequest {
    id: Uuid,
    op: Op,
    reason: String,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Deserialize, ToSchema)]
#[serde(rename_all = "snake_case")]
pub(super) enum DecisionKind {
    Approve,
    Reject,
    Withdraw,
}

#[derive(Deserialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub(super) struct Decision {
    decision: DecisionKind,
    reason: Option<String>,
}

#[derive(Serialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub(super) struct CorrectionPage {
    items: Vec<Correction>,
    next_cursor: Option<String>,
}

#[derive(Serialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub(super) struct CorrectionRequestPage {
    items: Vec<CorrectionRequest>,
    next_cursor: Option<String>,
}

#[derive(Deserialize, IntoParams)]
#[into_params(parameter_in = Query)]
pub(super) struct CorrectionsQuery {
    #[param(value_type = String, format = Date)]
    from: jiff::civil::Date,
    #[param(value_type = String, format = Date)]
    to: jiff::civil::Date,
    limit: Option<u32>,
    cursor: Option<String>,
}

#[derive(Deserialize, IntoParams)]
#[into_params(parameter_in = Query)]
pub(super) struct PageQuery {
    limit: Option<u32>,
    cursor: Option<String>,
}

fn rule(status: StatusCode, code: &'static str) -> ApiError {
    ApiError::Rule(status, code)
}

impl From<Invalid> for ApiError {
    fn from(e: Invalid) -> Self {
        match e {
            Invalid::PersonNotFound => Self::PersonNotFound,
            Invalid::UnknownAttendanceEvent => {
                rule(StatusCode::UNPROCESSABLE_ENTITY, "unknown_attendance_event")
            }
            Invalid::UnknownEmployment => {
                rule(StatusCode::UNPROCESSABLE_ENTITY, "unknown_employment")
            }
        }
    }
}

fn now() -> Timestamp {
    Timestamp::now()
        .round(Unit::Microsecond)
        .unwrap_or_else(|_| Timestamp::now())
}

fn author(actor: Actor) -> Result<Uuid, ApiError> {
    match actor {
        Actor::Person(a) => Ok(a),
        Actor::Trusted => Err(ApiError::Unauthenticated),
    }
}

fn checked(id: Uuid, op: Op, reason: &str) -> Result<String, ApiError> {
    if id.get_version_num() != 7 {
        return Err(ApiError::Rule(StatusCode::BAD_REQUEST, "invalid_id"));
    }
    if !op.valid() {
        return Err(ApiError::Validation("start must be before end".to_owned()));
    }
    let reason = reason.trim();
    if reason.is_empty() {
        return Err(ApiError::Validation("reason must not be empty".to_owned()));
    }
    Ok(reason.to_owned())
}

fn limit(limit: Option<u32>) -> Result<u32, ApiError> {
    match limit.unwrap_or(DEFAULT_LIMIT) {
        l @ 1..=MAX_LIMIT => Ok(l),
        _ => Err(ApiError::Validation(format!(
            "limit must be between 1 and {MAX_LIMIT}"
        ))),
    }
}

fn encode(parts: &[String]) -> String {
    URL_SAFE_NO_PAD.encode(parts.join("\0"))
}

fn decode<const N: usize>(cursor: Option<&str>) -> Result<Option<[String; N]>, ApiError> {
    let invalid = || ApiError::Validation("invalid cursor".to_owned());
    let Some(cursor) = cursor else {
        return Ok(None);
    };
    let raw = URL_SAFE_NO_PAD.decode(cursor).map_err(|_| invalid())?;
    let text = String::from_utf8(raw).map_err(|_| invalid())?;
    let parts: Vec<String> = text.split('\0').map(str::to_owned).collect();
    parts.try_into().map(Some).map_err(|_| invalid())
}

fn etag(request: &CorrectionRequest) -> [(header::HeaderName, HeaderValue); 1] {
    let value = HeaderValue::from_str(&format!("\"{}\"", request.version))
        .unwrap_or_else(|_| HeaderValue::from_static("\"0\""));
    [(header::ETAG, value)]
}

fn if_match(headers: &HeaderMap) -> Result<i64, ApiError> {
    let value = headers
        .get(header::IF_MATCH)
        .ok_or_else(|| rule(StatusCode::PRECONDITION_REQUIRED, "precondition_required"))?;
    value
        .to_str()
        .ok()
        .map(|v| v.trim().trim_start_matches("W/").trim_matches('"'))
        .and_then(|v| v.parse().ok())
        .ok_or_else(|| rule(StatusCode::PRECONDITION_FAILED, "version_conflict"))
}

fn covers_all(
    model: &infra::scope::Model,
    actor: Uuid,
    permission: &str,
    op: Op,
    employments: &[Uuid],
    days: Days,
) -> bool {
    days.both()
        .into_iter()
        .all(|d| access::covers(model, actor, permission, op.employment(), employments, d))
}

fn covers_some(
    model: &infra::scope::Model,
    actor: Uuid,
    permission: &str,
    op: Op,
    employments: &[Uuid],
    days: Days,
) -> bool {
    days.both()
        .into_iter()
        .any(|d| access::covers(model, actor, permission, op.employment(), employments, d))
}

async fn employments(pool: &PgPool, person: Uuid) -> Result<Vec<Uuid>, ApiError> {
    Ok(corrections::employments_of(pool, &[person])
        .await?
        .remove(&person)
        .unwrap_or_default())
}

#[utoipa::path(post, path = "/v1/persons/{id}/corrections", params(("id" = Uuid, Path)),
    request_body = NewCorrection, responses(
    (status = 201, body = Correction),
    (status = 200, body = Correction),
    (status = 400, body = Problem, content_type = "application/problem+json"),
    (status = 404, body = Problem, content_type = "application/problem+json"),
    (status = 409, body = Problem, content_type = "application/problem+json"),
    (status = 422, body = Problem, content_type = "application/problem+json"),
))]
pub(super) async fn create_correction(
    State(pool): State<PgPool>,
    actor: Actor,
    PathId(person): PathId<Uuid>,
    Body(body): Body<NewCorrection>,
) -> Result<(StatusCode, Json<Correction>), ApiError> {
    let author = author(actor)?;
    let reason = checked(body.id, body.op, &body.reason)?;
    let permission = body.op.permission(author == person);
    let model = access::model(&pool, author, &[person]).await?;
    let employments = employments(&pool, person).await?;
    let authorize = |op: Op, days: Days| {
        if covers_all(&model, author, permission, op, &employments, days) {
            Ok(())
        } else {
            Err(ApiError::Forbidden)
        }
    };
    let same = |c: &Correction| {
        c.person_id.0 == person
            && c.op.same_as(body.op)
            && c.reason == body.reason.trim()
            && c.author_person_id.0 == author
            && c.request_id.is_none()
    };
    if let Some(existing) = corrections::correction(&pool, body.id).await? {
        authorize(existing.op, existing.days)?;
        return if same(&existing) {
            Ok((StatusCode::OK, Json(existing)))
        } else {
            Err(rule(StatusCode::CONFLICT, "id_conflict"))
        };
    }
    if corrections::id_taken(&pool, body.id).await? {
        return Err(rule(StatusCode::CONFLICT, "id_conflict"));
    }
    let days = corrections::check(&pool, PersonId(person), body.op).await??;
    authorize(body.op, days)?;
    let correction = Correction {
        id: CorrectionId(body.id),
        person_id: PersonId(person),
        op: body.op.with_new_ids(),
        reason,
        author_person_id: PersonId(author),
        request_id: None,
        created_at: now(),
        days,
    };
    let mut conn = pool.acquire().await?;
    if corrections::insert_correction(&mut conn, &correction).await? {
        return Ok((StatusCode::CREATED, Json(correction)));
    }
    match corrections::correction(&mut *conn, body.id).await? {
        Some(existing) if same(&existing) => Ok((StatusCode::OK, Json(existing))),
        _ => Err(rule(StatusCode::CONFLICT, "id_conflict")),
    }
}

#[utoipa::path(get, path = "/v1/persons/{id}/corrections",
    params(("id" = Uuid, Path), CorrectionsQuery), responses(
    (status = 200, body = CorrectionPage),
    (status = 400, body = Problem, content_type = "application/problem+json"),
))]
pub(super) async fn list_corrections(
    State(pool): State<PgPool>,
    actor: Actor,
    PathId(person): PathId<Uuid>,
    Query(query): Query<CorrectionsQuery>,
) -> Result<Json<CorrectionPage>, ApiError> {
    let range = date_range(query.from, query.to)?;
    let limit = limit(query.limit)?;
    let mut after = match decode::<2>(query.cursor.as_deref())? {
        Some([at, id]) => Some((
            at.parse::<Timestamp>()
                .map_err(|_| ApiError::Validation("invalid cursor".to_owned()))?,
            id.parse::<Uuid>()
                .map_err(|_| ApiError::Validation("invalid cursor".to_owned()))?,
        )),
        None => None,
    };
    const PERMISSION: &str = "measures.read";
    let reader = match actor {
        Actor::Person(a) if a != person => {
            let model = access::model(&pool, a, &[person]).await?;
            let employments = employments(&pool, person).await?;
            if !access::covers_any_day(&model, a, PERMISSION, &employments, range) {
                return Err(ApiError::Forbidden);
            }
            Some((a, model, employments))
        }
        _ => None,
    };
    let mut items = Vec::new();
    'pages: loop {
        let batch = corrections::corrections_of(
            &pool,
            PersonId(person),
            range,
            after,
            i64::from(MAX_LIMIT),
        )
        .await?;
        let exhausted = batch.len() < MAX_LIMIT as usize;
        for c in batch {
            after = Some((c.created_at, c.id.0));
            let visible = reader.as_ref().is_none_or(|(a, model, employments)| {
                covers_some(model, *a, PERMISSION, c.op, employments, c.days)
            });
            if visible {
                items.push(c);
                if items.len() > limit as usize {
                    break 'pages;
                }
            }
        }
        if exhausted {
            break;
        }
    }
    let next_cursor = (items.len() > limit as usize).then(|| {
        items.truncate(limit as usize);
        items
            .last()
            .map(|c| encode(&[c.created_at.to_string(), c.id.0.to_string()]))
            .unwrap_or_default()
    });
    Ok(Json(CorrectionPage { items, next_cursor }))
}

#[utoipa::path(post, path = "/v1/correction-requests", request_body = NewCorrectionRequest, responses(
    (status = 201, body = CorrectionRequest, headers(("ETag" = String))),
    (status = 200, body = CorrectionRequest, headers(("ETag" = String))),
    (status = 400, body = Problem, content_type = "application/problem+json"),
    (status = 409, body = Problem, content_type = "application/problem+json"),
    (status = 422, body = Problem, content_type = "application/problem+json"),
))]
pub(super) async fn create_request(
    State(pool): State<PgPool>,
    actor: Actor,
    Body(body): Body<NewCorrectionRequest>,
) -> Result<Response, ApiError> {
    let person = author(actor)?;
    let reason = checked(body.id, body.op, &body.reason)?;
    if !body.op.requestable() {
        return Err(rule(
            StatusCode::UNPROCESSABLE_ENTITY,
            "operation_not_requestable",
        ));
    }
    let same = |r: &CorrectionRequest| {
        r.person_id.0 == person && r.op.same_as(body.op) && r.reason == body.reason.trim()
    };
    let found = |status: StatusCode, r: CorrectionRequest| {
        if same(&r) {
            Ok((status, etag(&r), Json(r)).into_response())
        } else {
            Err(rule(StatusCode::CONFLICT, "id_conflict"))
        }
    };
    if let Some(existing) = corrections::request(&pool, body.id).await? {
        return found(StatusCode::OK, existing);
    }
    if corrections::id_taken(&pool, body.id).await? {
        return Err(rule(StatusCode::CONFLICT, "id_conflict"));
    }
    if !corrections::active_on(&pool, person, access::today()).await? {
        return Err(ApiError::Forbidden);
    }
    let days = corrections::check(&pool, PersonId(person), body.op).await??;
    let request = CorrectionRequest {
        id: body.id,
        person_id: PersonId(person),
        op: body.op,
        reason,
        state: RequestState::Submitted,
        version: 1,
        decided_by: None,
        decided_at: None,
        correction_id: None,
        rejection_reason: None,
        created_at: now(),
        days,
    };
    if corrections::insert_request(&pool, &request).await? {
        return Ok((StatusCode::CREATED, etag(&request), Json(request)).into_response());
    }
    match corrections::request(&pool, body.id).await? {
        Some(existing) => found(StatusCode::OK, existing),
        None => Err(rule(StatusCode::CONFLICT, "id_conflict")),
    }
}

async fn visible_requests(
    pool: &PgPool,
    actor: Actor,
    requests: Vec<CorrectionRequest>,
) -> Result<Vec<CorrectionRequest>, ApiError> {
    let Actor::Person(a) = actor else {
        return Ok(requests);
    };
    let mut persons: Vec<Uuid> = requests.iter().map(|r| r.person_id.0).collect();
    persons.sort_unstable();
    persons.dedup();
    let model = access::model(pool, a, &persons).await?;
    let employments: HashMap<Uuid, Vec<Uuid>> = corrections::employments_of(pool, &persons).await?;
    Ok(requests
        .into_iter()
        .filter(|r| {
            r.person_id.0 == a
                || covers_all(
                    &model,
                    a,
                    "correction_request.approve",
                    r.op,
                    employments
                        .get(&r.person_id.0)
                        .map_or(&[][..], Vec::as_slice),
                    r.days,
                )
        })
        .collect())
}

#[utoipa::path(get, path = "/v1/correction-requests", params(PageQuery), responses(
    (status = 200, body = CorrectionRequestPage),
    (status = 400, body = Problem, content_type = "application/problem+json"),
))]
pub(super) async fn list_requests(
    State(pool): State<PgPool>,
    actor: Actor,
    Query(query): Query<PageQuery>,
) -> Result<Json<CorrectionRequestPage>, ApiError> {
    let limit = limit(query.limit)?;
    let invalid = || ApiError::Validation("invalid cursor".to_owned());
    let mut after = match decode::<3>(query.cursor.as_deref())? {
        Some([decided, at, id]) => Some((
            decided == "1",
            at.parse::<Timestamp>().map_err(|_| invalid())?,
            id.parse::<Uuid>().map_err(|_| invalid())?,
        )),
        None => None,
    };
    let key = |r: &CorrectionRequest| (r.state != RequestState::Submitted, r.created_at, r.id);
    let mut items = Vec::new();
    loop {
        let batch = corrections::requests_page(&pool, after, i64::from(MAX_LIMIT)).await?;
        let exhausted = batch.len() < MAX_LIMIT as usize;
        after = batch.last().map(key).or(after);
        items.extend(visible_requests(&pool, actor, batch).await?);
        if exhausted || items.len() > limit as usize {
            break;
        }
    }
    let next_cursor = (items.len() > limit as usize).then(|| {
        items.truncate(limit as usize);
        items
            .last()
            .map(|r| {
                let (decided, at, id) = key(r);
                encode(&[
                    if decided { "1" } else { "0" }.to_owned(),
                    at.to_string(),
                    id.to_string(),
                ])
            })
            .unwrap_or_default()
    });
    Ok(Json(CorrectionRequestPage { items, next_cursor }))
}

async fn visible_request(
    pool: &PgPool,
    actor: Actor,
    id: Uuid,
) -> Result<CorrectionRequest, ApiError> {
    let request = corrections::request(pool, id)
        .await?
        .ok_or_else(|| rule(StatusCode::NOT_FOUND, "correction_request_not_found"))?;
    visible_requests(pool, actor, vec![request])
        .await?
        .pop()
        .ok_or(ApiError::Forbidden)
}

#[utoipa::path(get, path = "/v1/correction-requests/{id}", params(("id" = Uuid, Path)), responses(
    (status = 200, body = CorrectionRequest, headers(("ETag" = String))),
    (status = 404, body = Problem, content_type = "application/problem+json"),
))]
pub(super) async fn get_request(
    State(pool): State<PgPool>,
    actor: Actor,
    PathId(id): PathId<Uuid>,
) -> Result<Response, ApiError> {
    let request = visible_request(&pool, actor, id).await?;
    Ok((etag(&request), Json(request)).into_response())
}

#[utoipa::path(patch, path = "/v1/correction-requests/{id}",
    params(("id" = Uuid, Path), ("If-Match" = String, Header)),
    request_body = Decision, responses(
    (status = 200, body = CorrectionRequest, headers(("ETag" = String))),
    (status = 400, body = Problem, content_type = "application/problem+json"),
    (status = 404, body = Problem, content_type = "application/problem+json"),
    (status = 409, body = Problem, content_type = "application/problem+json"),
    (status = 412, body = Problem, content_type = "application/problem+json"),
    (status = 428, body = Problem, content_type = "application/problem+json"),
))]
pub(super) async fn decide(
    State(pool): State<PgPool>,
    actor: Actor,
    PathId(id): PathId<Uuid>,
    headers: HeaderMap,
    Body(body): Body<Decision>,
) -> Result<Response, ApiError> {
    let actor = author(actor)?;
    let expected = if_match(&headers)?;
    let request = corrections::request(&pool, id)
        .await?
        .ok_or_else(|| rule(StatusCode::NOT_FOUND, "correction_request_not_found"))?;
    let person = request.person_id.0;
    match body.decision {
        DecisionKind::Withdraw if actor != person => return Err(ApiError::Forbidden),
        DecisionKind::Withdraw => {}
        DecisionKind::Approve | DecisionKind::Reject => {
            if actor == person {
                return Err(rule(StatusCode::FORBIDDEN, "own_request"));
            }
            let model = access::model(&pool, actor, &[person]).await?;
            let employments = employments(&pool, person).await?;
            if !covers_all(
                &model,
                actor,
                "correction_request.approve",
                request.op,
                &employments,
                request.days,
            ) {
                return Err(ApiError::Forbidden);
            }
        }
    }
    if request.version != expected {
        return Err(rule(StatusCode::PRECONDITION_FAILED, "version_conflict"));
    }
    if request.state != RequestState::Submitted {
        return Err(rule(StatusCode::CONFLICT, "request_decided"));
    }
    let rejection = match body.decision {
        DecisionKind::Reject => {
            let reason = body.reason.as_deref().map(str::trim).unwrap_or_default();
            if reason.is_empty() || reason.chars().count() > 1000 {
                return Err(rule(StatusCode::BAD_REQUEST, "reason_required"));
            }
            Some(reason.to_owned())
        }
        DecisionKind::Approve | DecisionKind::Withdraw => None,
    };
    let at = now();
    let correction = match body.decision {
        DecisionKind::Approve => {
            let days = corrections::check(&pool, request.person_id, request.op)
                .await?
                .map_err(|_| rule(StatusCode::CONFLICT, "request_stale"))?;
            Some(Correction {
                id: CorrectionId(Uuid::now_v7()),
                person_id: request.person_id,
                op: request.op.with_new_ids(),
                reason: request.reason.clone(),
                author_person_id: PersonId(actor),
                request_id: Some(id),
                created_at: at,
                days,
            })
        }
        DecisionKind::Reject | DecisionKind::Withdraw => None,
    };
    let state = match body.decision {
        DecisionKind::Approve => RequestState::Approved,
        DecisionKind::Reject => RequestState::Rejected,
        DecisionKind::Withdraw => RequestState::Withdrawn,
    };
    let mut tx = pool.begin().await?;
    if let Some(c) = &correction {
        corrections::insert_correction(&mut tx, c).await?;
    }
    if !corrections::decide(
        &mut tx,
        id,
        expected,
        corrections::Verdict {
            state,
            by: PersonId(actor),
            at,
            correction: correction.as_ref().map(|c| c.id),
            rejection_reason: rejection.as_deref(),
        },
    )
    .await?
    {
        return Err(rule(StatusCode::PRECONDITION_FAILED, "version_conflict"));
    }
    tx.commit().await?;
    let decided = corrections::request(&pool, id)
        .await?
        .ok_or_else(|| rule(StatusCode::NOT_FOUND, "correction_request_not_found"))?;
    Ok((etag(&decided), Json(decided)).into_response())
}
