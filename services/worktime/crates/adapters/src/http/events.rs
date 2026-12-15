use std::collections::HashMap;

use axum::Json;
use axum::extract::State;
use engine::{AttendanceEventId, CorrectionId, PersonId};
use jiff::{Timestamp, ToSpan};
use serde::{Deserialize, Serialize};
use sqlx::PgPool;
use utoipa::{IntoParams, ToSchema};
use uuid::Uuid;

use super::{ApiError, PathId, Problem, Query, date_range};
use crate::access::{self, Actor};
use crate::corrections::{self, Op};

const PERMISSION: &str = "measures.read";

#[derive(Deserialize, IntoParams)]
#[into_params(parameter_in = Query)]
pub(super) struct EventsQuery {
    #[param(value_type = String, format = Date)]
    from: jiff::civil::Date,
    #[param(value_type = String, format = Date)]
    to: jiff::civil::Date,
}

#[derive(Serialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub(super) struct OriginalEvent {
    id: Uuid,
    #[schema(value_type = String, format = DateTime)]
    at: Timestamp,
    kind: String,
    uncertain: bool,
    remote: bool,
    cancelled_by: Option<Uuid>,
    replaced_by: Option<Uuid>,
}

#[derive(Serialize, ToSchema)]
pub(super) struct OriginalEvents {
    items: Vec<OriginalEvent>,
}

#[utoipa::path(get, path = "/v1/persons/{id}/attendance-events",
    params(("id" = Uuid, Path), EventsQuery), responses(
    (status = 200, body = OriginalEvents),
    (status = 400, body = Problem, content_type = "application/problem+json"),
    (status = 403, body = Problem, content_type = "application/problem+json"),
))]
pub(super) async fn original_events(
    State(pool): State<PgPool>,
    actor: Actor,
    PathId(person): PathId<Uuid>,
    Query(query): Query<EventsQuery>,
) -> Result<Json<OriginalEvents>, ApiError> {
    let range = date_range(query.from, query.to)?;
    let reader = match actor {
        Actor::Person(a) if a != person => {
            let model = access::model(&pool, a, &[person]).await?;
            let employments = corrections::employments_of(&pool, &[person])
                .await?
                .remove(&person)
                .unwrap_or_default();
            if !access::covers_any_day(&model, a, PERMISSION, &employments, range) {
                return Err(ApiError::Forbidden);
            }
            Some((a, model, employments))
        }
        _ => None,
    };
    let mut touched: HashMap<AttendanceEventId, (Option<CorrectionId>, Option<CorrectionId>)> =
        HashMap::new();
    for c in corrections::corrections_of(&pool, PersonId(person), range, None, i64::MAX).await? {
        match c.op {
            Op::CancelAttendanceEvent { attendance_event } => {
                touched.entry(attendance_event).or_default().0 = Some(c.id);
            }
            Op::ReplaceAttendanceEvent { cancel, .. } => {
                touched.entry(cancel).or_default().1 = Some(c.id);
            }
            _ => {}
        }
    }
    let utc = |d: jiff::civil::Date| {
        d.to_zoned_datetime(jiff::tz::TimeZone::UTC)
            .map(|z| z.timestamp())
            .map_err(|e| ApiError::Validation(e.to_string()))
    };
    let (from, until) = (utc(range.start)?, utc(range.end.saturating_add(1.day()))?);
    let rows = sqlx::query!(
        r#"SELECT id, at AS "at: jiff_sqlx::Timestamp", kind, uncertain, remote
           FROM attendance_events_copy WHERE person_id = $1 AND at >= $2 AND at < $3 ORDER BY at, id"#,
        person,
        jiff_sqlx::Timestamp::from(from) as _,
        jiff_sqlx::Timestamp::from(until) as _,
    )
    .fetch_all(&pool)
    .await?;
    let items = rows
        .into_iter()
        .filter(|r| {
            reader.as_ref().is_none_or(|(a, model, employments)| {
                let day =
                    r.at.to_jiff()
                        .to_zoned_datetime(jiff::tz::TimeZone::UTC)
                        .date();
                access::covers(model, *a, PERMISSION, None, employments, day)
            })
        })
        .map(|r| {
            let (cancelled, replaced) = touched
                .get(&AttendanceEventId(r.id))
                .copied()
                .unwrap_or_default();
            OriginalEvent {
                id: r.id,
                at: r.at.to_jiff(),
                kind: r.kind,
                uncertain: r.uncertain,
                remote: r.remote,
                cancelled_by: cancelled.map(|c| c.0),
                replaced_by: replaced.map(|c| c.0),
            }
        })
        .collect();
    Ok(Json(OriginalEvents { items }))
}
