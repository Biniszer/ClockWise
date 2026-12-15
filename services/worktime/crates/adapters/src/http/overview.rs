use std::collections::{BTreeMap, BTreeSet, HashMap};

use axum::Json;
use axum::extract::State;
use axum::http::StatusCode;
use engine::{DateRange, PersonId};
use jiff::ToSpan;
use jiff::civil::Date;
use serde::{Deserialize, Serialize};
use sqlx::PgPool;
use sqlx::types::Json as Jsonb;
use utoipa::{IntoParams, ToSchema};
use uuid::Uuid;

use super::settlements::subtree;
use super::{ApiError, PathId, Problem, Query};
use crate::access::{self, Actor};
use crate::approvals;
use crate::copies::EmploymentData;
use crate::overview::{self, Today};

const PERMISSION: &str = "measures.read";
const BATCH: usize = 1_000;

#[derive(Deserialize, IntoParams)]
#[serde(rename_all = "camelCase")]
#[into_params(parameter_in = Query)]
pub(super) struct OverviewQuery {
    #[param(value_type = String, format = Date)]
    period_containing: Date,
    subtree: Option<bool>,
}

#[derive(Serialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub(super) struct Period {
    #[schema(value_type = String, format = Date)]
    start: Date,
    #[schema(value_type = String, format = Date)]
    end: Date,
}

#[derive(Serialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub(super) struct OverviewItem {
    employment_id: Uuid,
    person_id: Uuid,
    period: Period,
    problems: BTreeMap<String, u32>,
    #[schema(value_type = Option<String>, format = Date)]
    oldest_problem: Option<Date>,
    pending_requests: i64,
    today: Today,
}

#[derive(Serialize, ToSchema)]
pub(super) struct Overview {
    items: Vec<OverviewItem>,
}

#[utoipa::path(get, path = "/v1/departments/{id}/overview",
    params(("id" = Uuid, Path), OverviewQuery), responses(
    (status = 200, body = Overview),
    (status = 400, body = Problem, content_type = "application/problem+json"),
    (status = 403, body = Problem, content_type = "application/problem+json"),
    (status = 404, body = Problem, content_type = "application/problem+json"),
))]
pub(super) async fn department_overview(
    State(pool): State<PgPool>,
    actor: Actor,
    PathId(department): PathId<Uuid>,
    Query(query): Query<OverviewQuery>,
) -> Result<Json<Overview>, ApiError> {
    let Actor::Person(actor) = actor else {
        return Err(ApiError::Unauthenticated);
    };
    let day = query.period_containing;
    let departments: BTreeSet<Uuid> = if query.subtree.unwrap_or(true) {
        subtree(&pool, department, day)
            .await?
            .ok_or(ApiError::Rule(
                StatusCode::NOT_FOUND,
                "department_not_found",
            ))?
    } else {
        BTreeSet::from([department])
    };
    let rows = sqlx::query!(
        r#"SELECT id, person_id, data AS "data: Jsonb<EmploymentData>" FROM employments_copy"#
    )
    .fetch_all(&pool)
    .await?;
    let candidates: Vec<_> = rows
        .into_iter()
        .filter(|r| {
            r.data
                .0
                .department
                .at(day)
                .is_some_and(|d| departments.contains(d))
        })
        .collect();
    let persons: Vec<Uuid> = candidates.iter().map(|r| r.person_id).collect();
    let model = access::model(&pool, actor, &persons).await?;
    let visible: Vec<_> = candidates
        .iter()
        .filter(|r| r.person_id == actor || model.covers_day(actor, PERMISSION, r.id, day))
        .collect();
    if visible.is_empty() && !candidates.is_empty() {
        return Err(ApiError::Forbidden);
    }
    let items: Vec<(Uuid, Date)> = visible.iter().map(|r| (r.id, day)).collect();
    let views: HashMap<Uuid, approvals::PeriodView> =
        approvals::views(&pool, &items, access::today())
            .await?
            .into_iter()
            .map(|v| (v.employment_id, v))
            .collect();
    let pending: HashMap<Uuid, i64> = sqlx::query!(
        r#"SELECT person_id, count(*) AS "n!" FROM correction_requests
           WHERE state = 'submitted' AND person_id = ANY($1) GROUP BY person_id"#,
        &persons
    )
    .fetch_all(&pool)
    .await?
    .into_iter()
    .map(|r| (r.person_id, r.n))
    .collect();
    let now = jiff::Timestamp::now();
    let utc = access::today();
    let window = DateRange {
        start: utc.saturating_sub(1.day()),
        end: utc.saturating_add(1.day()),
    };
    let mut today: HashMap<Uuid, Today> = HashMap::new();
    let wanted: BTreeSet<Uuid> = visible.iter().map(|r| r.person_id).collect();
    let wanted: Vec<PersonId> = wanted.into_iter().map(PersonId).collect();
    for batch in wanted.chunks(BATCH) {
        for loaded in crate::load(&pool, batch, window).await? {
            let local = now.to_zoned_datetime(loaded.input.time_zone.clone()).date();
            let calculation = loaded.calculate(window, Some(now));
            let segments: Vec<_> = calculation
                .segments
                .into_iter()
                .filter(|s| s.work_date == local)
                .collect();
            for e in &loaded.input.employments {
                today.insert(e.id.0, overview::today(e, &segments, local, now));
            }
        }
    }
    let mut out = Vec::with_capacity(visible.len());
    for r in visible {
        let Some(v) = views.get(&r.id) else { continue };
        let mut problems: BTreeMap<String, u32> = BTreeMap::new();
        for b in &v.blocking {
            *problems.entry(b.code.clone()).or_default() += 1;
        }
        out.push(OverviewItem {
            employment_id: r.id,
            person_id: r.person_id,
            period: Period {
                start: v.period_start,
                end: v.period_end,
            },
            problems,
            oldest_problem: v.blocking.iter().map(|b| b.date).min(),
            pending_requests: pending.get(&r.person_id).copied().unwrap_or(0),
            today: today.get(&r.id).copied().unwrap_or(Today {
                state: overview::TodayState::OffDuty,
                since: None,
            }),
        });
    }
    out.sort_by_key(|i| (i.person_id, i.employment_id));
    Ok(Json(Overview { items: out }))
}
