use axum::extract::FromRequestParts;
use axum::http::request::Parts;
use engine::{Calculation, DateRange, EmploymentId, Temporal};
use infra::scope::{Department, Employment, Entry, Grant, Model, Scope};
use jiff::civil::Date;
use jiff::tz::TimeZone;
use sqlx::PgPool;
use sqlx::types::Json;
use uuid::Uuid;

use crate::copies::{DepartmentData, EmploymentData};

#[derive(Debug, Clone, Copy)]
pub struct Trusted;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Actor {
    Trusted,
    Person(Uuid),
}

#[derive(Debug)]
pub struct Unauthenticated;

impl<S: Send + Sync> FromRequestParts<S> for Actor {
    type Rejection = Unauthenticated;

    async fn from_request_parts(parts: &mut Parts, _: &S) -> Result<Self, Self::Rejection> {
        if parts.extensions.get::<Trusted>().is_some() {
            return Ok(Self::Trusted);
        }
        parts
            .extensions
            .get::<infra::auth::Person>()
            .map(|p| Self::Person(p.0))
            .ok_or(Unauthenticated)
    }
}

fn entries<T: Clone>(axis: &Temporal<T>) -> Vec<Entry<T>> {
    axis.0
        .iter()
        .map(|v| Entry {
            from: v.from,
            value: v.value.clone(),
        })
        .collect()
}

pub fn today() -> Date {
    jiff::Timestamp::now()
        .to_zoned_datetime(TimeZone::UTC)
        .date()
}

pub async fn model(pool: &PgPool, actor: Uuid, others: &[Uuid]) -> sqlx::Result<Model> {
    let departments =
        sqlx::query!(r#"SELECT id, data AS "data: Json<DepartmentData>" FROM departments_copy"#)
            .fetch_all(pool)
            .await?
            .into_iter()
            .filter_map(|r| {
                let parent = entries(&r.data.0.parent);
                Some(Department {
                    id: r.id,
                    start: parent.first()?.from,
                    parent,
                })
            })
            .collect();
    let mut persons = vec![actor];
    persons.extend_from_slice(others);
    let employments = sqlx::query!(
        r#"SELECT id, person_id, data AS "data: Json<EmploymentData>" FROM employments_copy WHERE person_id = ANY($1)"#,
        &persons,
    )
    .fetch_all(pool)
    .await?
    .into_iter()
    .filter_map(|r| {
        let axis = &r.data.0.department;
        Some(Employment {
            id: r.id,
            person: r.person_id,
            start: axis.0.first()?.from,
            end: axis.0.last()?.until,
            department: entries(axis),
        })
    })
    .collect();
    let grants = sqlx::query!(
        r#"SELECT a.employment_id, a.scope AS "scope: Json<Scope>", r.permissions
           FROM role_assignments_copy a
           JOIN roles_copy r ON r.id = a.role_id
           JOIN employments_copy e ON e.id = a.employment_id
           WHERE e.person_id = $1 AND a.person_id = e.person_id"#,
        actor,
    )
    .fetch_all(pool)
    .await?
    .into_iter()
    .map(|r| Grant {
        employment: r.employment_id,
        permissions: r.permissions,
        scope: r.scope.0,
    })
    .collect();
    Ok(Model::new(departments, employments, grants, today()))
}

pub fn filter_calculation(
    model: &Model,
    actor: Uuid,
    employments: &[Uuid],
    range: DateRange,
    calculation: &mut Calculation,
) -> bool {
    const PERMISSION: &str = "measures.read";
    let day = |employment: Option<EmploymentId>, date: Date| {
        covers(model, actor, PERMISSION, employment, employments, date)
    };
    calculation
        .segments
        .retain(|s| day(s.employment, s.work_date));
    calculation.days.retain(|d| day(Some(d.employment), d.date));
    calculation.issues.retain(|i| day(i.employment, i.date));
    calculation
        .periods
        .retain(|p| model.covers_period(actor, PERMISSION, p.employment.0, p.period.end));
    !calculation.periods.is_empty() || covers_any_day(model, actor, PERMISSION, employments, range)
}

pub fn covers(
    model: &Model,
    actor: Uuid,
    permission: &str,
    employment: Option<EmploymentId>,
    employments: &[Uuid],
    day: Date,
) -> bool {
    match employment {
        Some(e) => model.covers_day(actor, permission, e.0, day),
        None => employments
            .iter()
            .any(|e| model.covers_day(actor, permission, *e, day)),
    }
}

pub fn covers_any_day(
    model: &Model,
    actor: Uuid,
    permission: &str,
    employments: &[Uuid],
    range: DateRange,
) -> bool {
    range
        .start
        .series(jiff::ToSpan::day(1))
        .take_while(|d| *d <= range.end)
        .any(|d| covers(model, actor, permission, None, employments, d))
}

pub fn organization_wide(model: &Model, actor: Uuid, permission: &str) -> bool {
    model.departments(actor, permission, today()).0
}
