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

#[derive(Debug, Clone)]
pub struct Versioned<T> {
    pub version: i64,
    pub value: T,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct DepartmentData {
    pub parent: Temporal<Option<Uuid>>,
    pub time_zone: Temporal<Option<String>>,
}

#[derive(Debug, Clone)]
pub struct Department {
    pub id: Uuid,
    pub data: DepartmentData,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct EmploymentData {
    pub department: Temporal<Uuid>,
    pub fte: Temporal<Fte>,
    pub full_time_norm: Temporal<FullTimeNorm>,
    pub additional_hours_threshold: Temporal<Minutes>,
}

#[derive(Debug, Clone)]
pub struct Employment {
    pub id: EmploymentId,
    pub person: PersonId,
    pub data: EmploymentData,
}

#[derive(Debug, Clone)]
pub struct PlanMonth {
    pub employment: EmploymentId,
    pub person: PersonId,
    pub month: civil::Date,
    pub days: Vec<DayPlan>,
}

#[derive(Debug, Clone)]
pub struct EmploymentAbsence {
    pub employment: EmploymentId,
    pub person: PersonId,
    pub absence: Absence,
}

#[derive(Debug, Serialize, Deserialize)]
pub(crate) struct AbsenceData {
    pub(crate) behaviour: AbsenceBehaviour,
    pub(crate) span: AbsenceSpan,
}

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
