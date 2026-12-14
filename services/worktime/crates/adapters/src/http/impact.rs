use axum::Json;
use axum::extract::{RawQuery, State};
use jiff::civil::Date;
use sqlx::PgPool;

use super::{ApiError, PolicyImpact, Problem};
use crate::access::{self, Actor};

const PERMISSION: &str = "holidays.configure";

#[utoipa::path(get, path = "/v1/impact/holiday",
    params(("date" = Vec<String>, Query, style = Form, explode)), responses(
    (status = 200, body = PolicyImpact),
    (status = 400, body = Problem, content_type = "application/problem+json"),
    (status = 403, body = Problem, content_type = "application/problem+json"),
))]
pub(super) async fn holiday_impact(
    State(pool): State<PgPool>,
    actor: Actor,
    RawQuery(query): RawQuery,
) -> Result<Json<PolicyImpact>, ApiError> {
    if let Actor::Person(a) = actor {
        let model = access::model(&pool, a, &[]).await?;
        if !access::organization_wide(&model, a, PERMISSION) {
            return Err(ApiError::Forbidden);
        }
    }
    let dates = query
        .as_deref()
        .unwrap_or_default()
        .split('&')
        .filter_map(|pair| pair.split_once('='))
        .filter(|(key, _)| *key == "date")
        .map(|(_, value)| {
            value
                .parse::<Date>()
                .map_err(|_| ApiError::Validation(format!("invalid date {value}")))
        })
        .collect::<Result<Vec<Date>, ApiError>>()?;
    if dates.is_empty() {
        return Err(ApiError::Validation("date is required".to_owned()));
    }
    let impact = crate::load::holiday_impact(&pool, &dates, access::today())
        .await
        .map_err(|e| ApiError::Internal(e.to_string()))?;
    Ok(Json(PolicyImpact {
        affected_employments: impact.employments,
        closed_periods: impact.closed_periods,
    }))
}
