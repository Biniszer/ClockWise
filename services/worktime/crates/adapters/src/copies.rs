use engine::{
    Absence, AbsenceBehaviour, AbsenceSpan, AttendanceEvent, AttendanceEventKind, DayPlan, DayType,
    EmploymentId, Fte, FullTimeNorm, Minutes, PersonId, Shift, Temporal,
};
use infra::auth::Resolved;
use jiff::Timestamp;
use jiff::ToSpan;
use jiff::civil;
use jiff_sqlx::ToSqlx;
use prost::Message;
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
    pub additional_hours_threshold: Temporal<Option<Minutes>>,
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
         ON CONFLICT (id, at) DO UPDATE
         SET person_id = EXCLUDED.person_id, kind = EXCLUDED.kind,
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
    let days: Vec<Vec<u8>> = rows
        .iter()
        .map(|r| encode_plan_days(&r.value.days))
        .collect();
    let versions: Vec<i64> = rows.iter().map(|r| r.version).collect();
    sqlx::query!(
        "INSERT INTO plans_copy (employment_id, month, person_id, days, version)
         SELECT * FROM UNNEST($1::uuid[], $2::date[], $3::uuid[], $4::bytea[], $5::int8[])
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

pub async fn delete_plans(
    ex: impl PgExecutor<'_>,
    keys: &[(EmploymentId, civil::Date)],
) -> sqlx::Result<()> {
    if keys.is_empty() {
        return Ok(());
    }
    let employments: Vec<Uuid> = keys.iter().map(|(e, _)| e.0).collect();
    let months: Vec<jiff_sqlx::Date> = keys.iter().map(|(_, m)| m.to_sqlx()).collect();
    sqlx::query!(
        "DELETE FROM plans_copy p USING UNNEST($1::uuid[], $2::date[]) AS k(employment_id, month)
         WHERE p.employment_id = k.employment_id AND p.month = k.month",
        &employments,
        &months,
    )
    .execute(ex)
    .await?;
    Ok(())
}

pub async fn delete_absences_before(
    ex: impl PgExecutor<'_>,
    rows: &[Versioned<Uuid>],
) -> sqlx::Result<()> {
    if rows.is_empty() {
        return Ok(());
    }
    let ids: Vec<Uuid> = rows.iter().map(|r| r.value).collect();
    let versions: Vec<i64> = rows.iter().map(|r| r.version).collect();
    sqlx::query!(
        "DELETE FROM absences_copy a USING UNNEST($1::uuid[], $2::int8[]) AS k(id, version)
         WHERE a.id = k.id AND a.version < k.version",
        &ids,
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

#[derive(Clone, PartialEq, prost::Message)]
struct PlanMonthBytes {
    #[prost(message, repeated, tag = "1")]
    days: Vec<PlanDayBytes>,
}

#[derive(Clone, PartialEq, prost::Message)]
struct PlanDayBytes {
    #[prost(int32, tag = "1")]
    days_since_epoch: i32,
    #[prost(int32, tag = "2")]
    day_type: i32,
    #[prost(message, repeated, tag = "3")]
    shifts: Vec<ShiftBytes>,
}

#[derive(Clone, PartialEq, prost::Message)]
struct ShiftBytes {
    #[prost(int64, tag = "1")]
    start_second: i64,
    #[prost(int64, tag = "2")]
    end_second: i64,
    #[prost(int64, optional, tag = "3")]
    break_minutes: Option<i64>,
}

const EPOCH: civil::Date = civil::date(1970, 1, 1);

pub(crate) fn encode_plan_days(days: &[DayPlan]) -> Vec<u8> {
    PlanMonthBytes {
        days: days
            .iter()
            .map(|d| PlanDayBytes {
                days_since_epoch: (d.date - EPOCH).get_days(),
                day_type: match d.day_type {
                    DayType::Work => 0,
                    DayType::DayOff => 1,
                    DayType::SundayHoliday => 2,
                },
                shifts: d
                    .shifts
                    .iter()
                    .map(|s| ShiftBytes {
                        start_second: s.start.as_second(),
                        end_second: s.end.as_second(),
                        break_minutes: s.break_minutes.map(|m| m.0),
                    })
                    .collect(),
            })
            .collect(),
    }
    .encode_to_vec()
}

pub(crate) fn decode_plan_days(bytes: &[u8]) -> Result<Vec<DayPlan>, String> {
    let month = PlanMonthBytes::decode(bytes).map_err(|e| e.to_string())?;
    let timestamp = |s: i64| Timestamp::from_second(s).map_err(|e| e.to_string());
    month
        .days
        .into_iter()
        .map(|d| {
            Ok(DayPlan {
                date: EPOCH
                    .checked_add(i64::from(d.days_since_epoch).days())
                    .map_err(|e| e.to_string())?,
                day_type: match d.day_type {
                    0 => DayType::Work,
                    1 => DayType::DayOff,
                    2 => DayType::SundayHoliday,
                    other => return Err(format!("day type {other}")),
                },
                shifts: d
                    .shifts
                    .into_iter()
                    .map(|s| {
                        Ok(Shift {
                            start: timestamp(s.start_second)?,
                            end: timestamp(s.end_second)?,
                            break_minutes: s.break_minutes.map(Minutes),
                        })
                    })
                    .collect::<Result<_, String>>()?,
            })
        })
        .collect()
}

pub struct Identities {
    pub person: PersonId,
    pub subjects: Vec<String>,
    pub blocked: bool,
}

pub async fn upsert_identities(
    conn: &mut sqlx::PgConnection,
    rows: &[Versioned<Identities>],
) -> sqlx::Result<()> {
    for row in rows {
        sqlx::query!(
            "INSERT INTO identities_copy (person_id, subjects, version, blocked) VALUES ($1, $2, $3, $4)
             ON CONFLICT (person_id) DO UPDATE
             SET subjects = EXCLUDED.subjects, version = EXCLUDED.version, blocked = EXCLUDED.blocked
             WHERE identities_copy.version < EXCLUDED.version",
            row.value.person.0,
            &row.value.subjects,
            row.version,
            row.value.blocked,
        )
        .execute(&mut *conn)
        .await?;
    }
    Ok(())
}

pub struct Role {
    pub id: Uuid,
    pub permissions: Vec<String>,
}

pub struct RoleAssignment {
    pub id: Uuid,
    pub employment: Uuid,
    pub person: Option<Uuid>,
    pub role: Uuid,
    pub scope: infra::scope::Scope,
}

pub async fn upsert_roles(
    conn: &mut sqlx::PgConnection,
    rows: &[Versioned<Role>],
) -> sqlx::Result<()> {
    for row in rows {
        sqlx::query!(
            "INSERT INTO roles_copy (id, permissions, version) VALUES ($1, $2, $3)
             ON CONFLICT (id) DO UPDATE SET permissions = EXCLUDED.permissions, version = EXCLUDED.version
             WHERE roles_copy.version < EXCLUDED.version",
            row.value.id,
            &row.value.permissions,
            row.version,
        )
        .execute(&mut *conn)
        .await?;
    }
    Ok(())
}

pub async fn upsert_role_assignments(
    conn: &mut sqlx::PgConnection,
    rows: &[Versioned<RoleAssignment>],
) -> sqlx::Result<()> {
    for row in rows {
        let scope =
            serde_json::to_value(&row.value.scope).map_err(|e| sqlx::Error::Encode(Box::new(e)))?;
        sqlx::query!(
            "INSERT INTO role_assignments_copy (id, employment_id, person_id, role_id, scope, version)
             VALUES ($1, $2, $3, $4, $5, $6)
             ON CONFLICT (id) DO UPDATE SET employment_id = EXCLUDED.employment_id, person_id = EXCLUDED.person_id, role_id = EXCLUDED.role_id,
                 scope = EXCLUDED.scope, version = EXCLUDED.version
             WHERE role_assignments_copy.version < EXCLUDED.version",
            row.value.id,
            row.value.employment,
            row.value.person,
            row.value.role,
            scope,
            row.version,
        )
        .execute(&mut *conn)
        .await?;
    }
    Ok(())
}

pub async fn delete_copies(
    conn: &mut sqlx::PgConnection,
    table: CopyTable,
    ids: &[Uuid],
) -> sqlx::Result<()> {
    if ids.is_empty() {
        return Ok(());
    }
    match table {
        CopyTable::Roles => {
            sqlx::query!("DELETE FROM roles_copy WHERE id = ANY($1)", ids)
                .execute(&mut *conn)
                .await?
        }
        CopyTable::RoleAssignments => {
            sqlx::query!("DELETE FROM role_assignments_copy WHERE id = ANY($1)", ids)
                .execute(&mut *conn)
                .await?
        }
        CopyTable::Employments => {
            crate::settlement::forget(&mut *conn, &[], ids).await?;
            crate::closings::forget(&mut *conn, &[], ids).await?;
            sqlx::query!("DELETE FROM employments_copy WHERE id = ANY($1)", ids)
                .execute(&mut *conn)
                .await?
        }
        CopyTable::Identities => {
            sqlx::query!("DELETE FROM identities_copy WHERE person_id = ANY($1)", ids)
                .execute(&mut *conn)
                .await?
        }
        CopyTable::AttendanceEvents => {
            sqlx::query!("DELETE FROM attendance_events_copy WHERE id = ANY($1)", ids)
                .execute(&mut *conn)
                .await?
        }
        CopyTable::Absences => {
            sqlx::query!("DELETE FROM absences_copy WHERE id = ANY($1)", ids)
                .execute(&mut *conn)
                .await?
        }
    };
    Ok(())
}

#[derive(Debug, Clone, Copy)]
pub enum CopyTable {
    Roles,
    RoleAssignments,
    Employments,
    Identities,
    AttendanceEvents,
    Absences,
}

pub async fn forget_persons(conn: &mut sqlx::PgConnection, persons: &[Uuid]) -> sqlx::Result<()> {
    if persons.is_empty() {
        return Ok(());
    }
    crate::closings::forget(&mut *conn, persons, &[]).await?;
    crate::settlement::forget(&mut *conn, persons, &[]).await?;
    sqlx::query!("DELETE FROM role_assignments_copy a USING employments_copy e WHERE e.id = a.employment_id AND e.person_id = ANY($1)", persons).execute(&mut *conn).await?;
    sqlx::query!(
        "DELETE FROM attendance_events_copy WHERE person_id = ANY($1)",
        persons
    )
    .execute(&mut *conn)
    .await?;
    sqlx::query!("DELETE FROM corrections WHERE person_id = ANY($1)", persons)
        .execute(&mut *conn)
        .await?;
    sqlx::query!(
        "DELETE FROM correction_requests WHERE person_id = ANY($1)",
        persons
    )
    .execute(&mut *conn)
    .await?;
    sqlx::query!("DELETE FROM plans_copy WHERE person_id = ANY($1)", persons)
        .execute(&mut *conn)
        .await?;
    sqlx::query!(
        "DELETE FROM absences_copy WHERE person_id = ANY($1)",
        persons
    )
    .execute(&mut *conn)
    .await?;
    sqlx::query!(
        "DELETE FROM identities_copy WHERE person_id = ANY($1)",
        persons
    )
    .execute(&mut *conn)
    .await?;
    sqlx::query!(
        "DELETE FROM employments_copy WHERE person_id = ANY($1)",
        persons
    )
    .execute(&mut *conn)
    .await?;
    sqlx::query!("DELETE FROM persons_copy WHERE id = ANY($1)", persons)
        .execute(&mut *conn)
        .await?;
    Ok(())
}

pub async fn resolve_subject(ex: impl PgExecutor<'_>, subject: &str) -> sqlx::Result<Resolved> {
    let row = sqlx::query!(
        "SELECT person_id, blocked FROM identities_copy WHERE subjects @> ARRAY[$1::text] LIMIT 1",
        subject,
    )
    .fetch_optional(ex)
    .await?;
    Ok(match row {
        None => Resolved::Unknown,
        Some(r) if r.blocked => Resolved::Blocked,
        Some(r) => Resolved::Person(r.person_id),
    })
}

pub const PERSON_CHANGED: &str = "person_changed";

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum ChangeSource {
    AttendanceEvent,
    Plan,
    Absence,
    Organization,
    Correction,
    Policy,
    Closing,
}

impl ChangeSource {
    pub fn code(self) -> &'static str {
        match self {
            Self::AttendanceEvent => "attendance_event",
            Self::Plan => "plan",
            Self::Absence => "absence",
            Self::Organization => "organization",
            Self::Correction => "correction",
            Self::Policy => "policy",
            Self::Closing => "closing",
        }
    }
}

pub async fn notify_persons(ex: impl PgExecutor<'_>, persons: &[Uuid]) -> sqlx::Result<()> {
    sqlx::query_scalar!(
        "SELECT count(pg_notify('person_changed', p::text)) FROM (SELECT DISTINCT unnest($1::uuid[]) AS p) persons",
        persons,
    )
    .fetch_one(ex)
    .await?;
    Ok(())
}

pub async fn persons_changed(
    ex: impl PgExecutor<'_>,
    persons: &[Uuid],
    source: ChangeSource,
) -> sqlx::Result<()> {
    sqlx::query_scalar!(
        r#"WITH marked AS (
               INSERT INTO dirty_persons (person_id, sources) SELECT DISTINCT unnest($1::uuid[]), ARRAY[$2::text]
               ON CONFLICT (person_id) DO UPDATE SET seq = EXCLUDED.seq,
                   sources = ARRAY(SELECT DISTINCT unnest(dirty_persons.sources || EXCLUDED.sources))
               RETURNING person_id)
           SELECT count(pg_notify('person_changed', person_id::text)) + count(pg_notify('dirty_persons', '')) FROM marked"#,
        persons,
        source.code(),
    )
    .fetch_one(ex)
    .await?;
    Ok(())
}

pub async fn all_persons_changed(
    ex: impl PgExecutor<'_>,
    source: ChangeSource,
) -> sqlx::Result<()> {
    sqlx::query!(
        r#"WITH marked AS (
               INSERT INTO dirty_persons (person_id, sources) SELECT id, ARRAY[$1::text] FROM persons_copy
               ON CONFLICT (person_id) DO UPDATE SET seq = EXCLUDED.seq,
                   sources = ARRAY(SELECT DISTINCT unnest(dirty_persons.sources || EXCLUDED.sources))
               RETURNING 1)
           SELECT pg_notify('dirty_persons', '') FROM (SELECT count(*) FROM marked) m"#,
        source.code()
    )
    .fetch_one(ex)
    .await?;
    Ok(())
}

pub async fn outdated_persons_changed(
    ex: impl PgExecutor<'_>,
    today: civil::Date,
) -> sqlx::Result<()> {
    sqlx::query!(
        "INSERT INTO dirty_persons (person_id, sources)
         SELECT DISTINCT e.person_id, ARRAY[$2::text]
         FROM employments_copy e JOIN persons_copy p ON p.id = e.person_id
         LEFT JOIN time_bank b ON b.employment_id = e.id
         WHERE b.as_of IS DISTINCT FROM $1
            OR NOT EXISTS (SELECT 1 FROM period_norms n WHERE n.employment_id = e.id AND n.period_end >= $1)
         ON CONFLICT DO NOTHING",
        today.to_sqlx() as _,
        ChangeSource::Absence.code()
    )
    .execute(ex)
    .await?;
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn plan_days_survive_the_binary_format() {
        for i in 0..50 {
            for e in synth::generate(synth::DEFAULT_SEED, i, 2026).employments {
                assert_eq!(decode_plan_days(&encode_plan_days(&e.plans)), Ok(e.plans));
            }
        }
    }
}
