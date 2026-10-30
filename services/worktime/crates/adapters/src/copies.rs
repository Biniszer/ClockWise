//! Local copies of facts owned by other services (D-012, D-038): batch upserts that keep the newest
//! aggregate version (D-013). Stage 2 fills them from fixtures, stage 3 from Kafka consumers.

use engine::{
    Absence, AbsenceBehaviour, AbsenceSpan, AttendanceEvent, AttendanceEventKind, DayPlan,
    EmploymentId, Fte, FullTimeNorm, Minutes, PersonId, Temporal,
};
use jiff::ToSpan;
use jiff::civil;
use jiff_sqlx::ToSqlx;
use serde::{Deserialize, Serialize};
use sqlx::PgExecutor;
use uuid::Uuid;

/// A row with the aggregate version of its source.
#[derive(Debug, Clone)]
pub struct Versioned<T> {
    /// Aggregate version; an older one never overwrites a newer one.
    pub version: i64,
    /// The row.
    pub value: T,
}

/// Department attributes over time (D-021).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct DepartmentData {
    /// Parent in the tree; `None` = root.
    pub parent: Temporal<Option<Uuid>>,
    /// IANA zone; `None` = inherited from the parent (mandatory in the root).
    pub time_zone: Temporal<Option<String>>,
}

/// A department.
#[derive(Debug, Clone)]
pub struct Department {
    /// Identifier.
    pub id: Uuid,
    /// Attributes.
    pub data: DepartmentData,
}

/// Employment attributes over time (D-005, D-021).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct EmploymentData {
    /// Department; decides the policy (D-033) and the time zone (D-040).
    pub department: Temporal<Uuid>,
    /// Employment fraction.
    pub fte: Temporal<Fte>,
    /// Full-time norm.
    pub full_time_norm: Temporal<FullTimeNorm>,
    /// Threshold of additional hours.
    pub additional_hours_threshold: Temporal<Minutes>,
}

/// An employment.
#[derive(Debug, Clone)]
pub struct Employment {
    /// Identifier.
    pub id: EmploymentId,
    /// The person.
    pub person: PersonId,
    /// Attributes.
    pub data: EmploymentData,
}

/// Published plan of one employment × month, the key of `schedules.plans` (D-026).
#[derive(Debug, Clone)]
pub struct PlanMonth {
    /// Employment.
    pub employment: EmploymentId,
    /// The person.
    pub person: PersonId,
    /// First day of the month.
    pub month: civil::Date,
    /// Days of the month.
    pub days: Vec<DayPlan>,
}

/// An approved absence of an employment.
#[derive(Debug, Clone)]
pub struct EmploymentAbsence {
    /// Employment.
    pub employment: EmploymentId,
    /// The person.
    pub person: PersonId,
    /// The absence.
    pub absence: Absence,
}

/// Absence without its id, stored as JSONB.
#[derive(Debug, Serialize, Deserialize)]
pub(crate) struct AbsenceData {
    pub(crate) behaviour: AbsenceBehaviour,
    pub(crate) span: AbsenceSpan,
}

/// Text code of an attendance event kind in `attendance_events_copy.kind`.
pub(crate) fn kind_code(kind: AttendanceEventKind) -> &'static str {
    match kind {
        AttendanceEventKind::In => "in",
        AttendanceEventKind::Out => "out",
        AttendanceEventKind::PrivateOut => "private_out",
        AttendanceEventKind::PrivateReturn => "private_return",
        AttendanceEventKind::BusinessOut => "business_out",
        AttendanceEventKind::BusinessReturn => "business_return",
        AttendanceEventKind::BreakStart => "break_start",
        AttendanceEventKind::BreakEnd => "break_end",
    }
}

/// Inverse of [`kind_code`].
pub(crate) fn parse_kind(code: &str) -> Option<AttendanceEventKind> {
    Some(match code {
        "in" => AttendanceEventKind::In,
        "out" => AttendanceEventKind::Out,
        "private_out" => AttendanceEventKind::PrivateOut,
        "private_return" => AttendanceEventKind::PrivateReturn,
        "business_out" => AttendanceEventKind::BusinessOut,
        "business_return" => AttendanceEventKind::BusinessReturn,
        "break_start" => AttendanceEventKind::BreakStart,
        "break_end" => AttendanceEventKind::BreakEnd,
        _ => return None,
    })
}

/// Upserts persons.
pub async fn upsert_persons(
    ex: impl PgExecutor<'_>,
    rows: &[Versioned<PersonId>],
) -> sqlx::Result<()> {
    let ids: Vec<Uuid> = rows.iter().map(|r| r.value.0).collect();
    let versions: Vec<i64> = rows.iter().map(|r| r.version).collect();
    sqlx::query!(
        "INSERT INTO persons_copy (id, version)
         SELECT * FROM UNNEST($1::uuid[], $2::int8[])
         ON CONFLICT (id) DO UPDATE SET version = EXCLUDED.version
         WHERE persons_copy.version < EXCLUDED.version",
        &ids,
        &versions,
    )
    .execute(ex)
    .await?;
    Ok(())
}

/// Upserts departments.
pub async fn upsert_departments(
    ex: impl PgExecutor<'_>,
    rows: &[Versioned<Department>],
) -> sqlx::Result<()> {
    let ids: Vec<Uuid> = rows.iter().map(|r| r.value.id).collect();
    let data = json(rows.iter().map(|r| &r.value.data))?;
    let versions: Vec<i64> = rows.iter().map(|r| r.version).collect();
    sqlx::query!(
        "INSERT INTO departments_copy (id, data, version)
         SELECT * FROM UNNEST($1::uuid[], $2::jsonb[], $3::int8[])
         ON CONFLICT (id) DO UPDATE SET data = EXCLUDED.data, version = EXCLUDED.version
         WHERE departments_copy.version < EXCLUDED.version",
        &ids,
        &data,
        &versions,
    )
    .execute(ex)
    .await?;
    Ok(())
}

/// Upserts employments.
pub async fn upsert_employments(
    ex: impl PgExecutor<'_>,
    rows: &[Versioned<Employment>],
) -> sqlx::Result<()> {
    let ids: Vec<Uuid> = rows.iter().map(|r| r.value.id.0).collect();
    let persons: Vec<Uuid> = rows.iter().map(|r| r.value.person.0).collect();
    let data = json(rows.iter().map(|r| &r.value.data))?;
    let versions: Vec<i64> = rows.iter().map(|r| r.version).collect();
    sqlx::query!(
        "INSERT INTO employments_copy (id, person_id, data, version)
         SELECT * FROM UNNEST($1::uuid[], $2::uuid[], $3::jsonb[], $4::int8[])
         ON CONFLICT (id) DO UPDATE
         SET person_id = EXCLUDED.person_id, data = EXCLUDED.data, version = EXCLUDED.version
         WHERE employments_copy.version < EXCLUDED.version",
        &ids,
        &persons,
        &data,
        &versions,
    )
    .execute(ex)
    .await?;
    Ok(())
}

/// Upserts attendance events of people.
pub async fn upsert_attendance_events(
    ex: impl PgExecutor<'_>,
    rows: &[Versioned<(PersonId, AttendanceEvent)>],
) -> sqlx::Result<()> {
    let ids: Vec<Uuid> = rows.iter().map(|r| r.value.1.id.0).collect();
    let persons: Vec<Uuid> = rows.iter().map(|r| r.value.0.0).collect();
    let at: Vec<jiff_sqlx::Timestamp> = rows.iter().map(|r| r.value.1.at.to_sqlx()).collect();
    let kinds: Vec<&str> = rows.iter().map(|r| kind_code(r.value.1.kind)).collect();
    let uncertain: Vec<bool> = rows.iter().map(|r| r.value.1.uncertain).collect();
    let remote: Vec<bool> = rows.iter().map(|r| r.value.1.remote).collect();
    let versions: Vec<i64> = rows.iter().map(|r| r.version).collect();
    sqlx::query!(
        "INSERT INTO attendance_events_copy (id, person_id, at, kind, uncertain, remote, version)
         SELECT * FROM UNNEST($1::uuid[], $2::uuid[], $3::timestamptz[], $4::text[], $5::bool[],
                              $6::bool[], $7::int8[])
         ON CONFLICT (id) DO UPDATE
         SET person_id = EXCLUDED.person_id, at = EXCLUDED.at, kind = EXCLUDED.kind,
             uncertain = EXCLUDED.uncertain, remote = EXCLUDED.remote, version = EXCLUDED.version
         WHERE attendance_events_copy.version < EXCLUDED.version",
        &ids,
        &persons,
        &at,
        &kinds as &[&str],
        &uncertain,
        &remote,
        &versions,
    )
    .execute(ex)
    .await?;
    Ok(())
}

/// Upserts plans (employment × month).
pub async fn upsert_plans(
    ex: impl PgExecutor<'_>,
    rows: &[Versioned<PlanMonth>],
) -> sqlx::Result<()> {
    let employments: Vec<Uuid> = rows.iter().map(|r| r.value.employment.0).collect();
    let months: Vec<jiff_sqlx::Date> = rows.iter().map(|r| r.value.month.to_sqlx()).collect();
    let persons: Vec<Uuid> = rows.iter().map(|r| r.value.person.0).collect();
    let days = json(rows.iter().map(|r| &r.value.days))?;
    let versions: Vec<i64> = rows.iter().map(|r| r.version).collect();
    sqlx::query!(
        "INSERT INTO plans_copy (employment_id, month, person_id, days, version)
         SELECT * FROM UNNEST($1::uuid[], $2::date[], $3::uuid[], $4::jsonb[], $5::int8[])
         ON CONFLICT (employment_id, month) DO UPDATE
         SET person_id = EXCLUDED.person_id, days = EXCLUDED.days, version = EXCLUDED.version
         WHERE plans_copy.version < EXCLUDED.version",
        &employments,
        &months,
        &persons,
        &days,
        &versions,
    )
    .execute(ex)
    .await?;
    Ok(())
}

/// Upserts approved absences.
pub async fn upsert_absences(
    ex: impl PgExecutor<'_>,
    rows: &[Versioned<EmploymentAbsence>],
) -> sqlx::Result<()> {
    let ids: Vec<Uuid> = rows.iter().map(|r| r.value.absence.id.0).collect();
    let employments: Vec<Uuid> = rows.iter().map(|r| r.value.employment.0).collect();
    let persons: Vec<Uuid> = rows.iter().map(|r| r.value.person.0).collect();
    let (first, last): (Vec<jiff_sqlx::Date>, Vec<jiff_sqlx::Date>) = rows
        .iter()
        .map(|r| {
            let (a, b) = touched_dates(r.value.absence.span);
            (a.to_sqlx(), b.to_sqlx())
        })
        .unzip();
    let data = json(rows.iter().map(|r| AbsenceData {
        behaviour: r.value.absence.behaviour,
        span: r.value.absence.span,
    }))?;
    let versions: Vec<i64> = rows.iter().map(|r| r.version).collect();
    sqlx::query!(
        "INSERT INTO absences_copy (id, employment_id, person_id, dates, data, version)
         SELECT id, employment_id, person_id, daterange(first, last, '[]'), data, version
         FROM UNNEST($1::uuid[], $2::uuid[], $3::uuid[], $4::date[], $5::date[], $6::jsonb[],
                     $7::int8[]) AS t(id, employment_id, person_id, first, last, data, version)
         ON CONFLICT (id) DO UPDATE
         SET employment_id = EXCLUDED.employment_id, person_id = EXCLUDED.person_id,
             dates = EXCLUDED.dates, data = EXCLUDED.data, version = EXCLUDED.version
         WHERE absences_copy.version < EXCLUDED.version",
        &ids,
        &employments,
        &persons,
        &first,
        &last,
        &data,
        &versions,
    )
    .execute(ex)
    .await?;
    Ok(())
}

/// Upserts holidays of the organization calendar.
pub async fn upsert_holidays(
    ex: impl PgExecutor<'_>,
    rows: &[Versioned<civil::Date>],
) -> sqlx::Result<()> {
    let dates: Vec<jiff_sqlx::Date> = rows.iter().map(|r| r.value.to_sqlx()).collect();
    let versions: Vec<i64> = rows.iter().map(|r| r.version).collect();
    sqlx::query!(
        "INSERT INTO holidays_copy (date, version)
         SELECT * FROM UNNEST($1::date[], $2::int8[])
         ON CONFLICT (date) DO UPDATE SET version = EXCLUDED.version
         WHERE holidays_copy.version < EXCLUDED.version",
        &dates,
        &versions,
    )
    .execute(ex)
    .await?;
    Ok(())
}

/// Dates an absence may touch in any zone: whole days as they are, hours ±1 day around the UTC dates.
pub(crate) fn touched_dates(span: AbsenceSpan) -> (civil::Date, civil::Date) {
    match span {
        AbsenceSpan::Days(r) => (r.start, r.end),
        AbsenceSpan::Hours { start, end } => {
            let utc = jiff::tz::TimeZone::UTC;
            (
                utc.to_datetime(start).date().saturating_sub(1.day()),
                utc.to_datetime(end).date().saturating_add(1.day()),
            )
        }
    }
}

fn json<T: Serialize>(
    values: impl Iterator<Item = T>,
) -> Result<Vec<serde_json::Value>, sqlx::Error> {
    values
        .map(|v| serde_json::to_value(v).map_err(|e| sqlx::Error::Encode(Box::new(e))))
        .collect()
}
