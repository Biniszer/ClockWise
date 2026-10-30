//! Bulk loading (core §5, D-038): one query per table for a batch of people, assembled in memory.
//!
//! Employments and policies come first: they decide each person's settlement periods, and the facts window is
//! the whole periods intersecting the range ±1 day (night shifts, working day).

use std::collections::{BTreeSet, HashMap};

use engine::{
    Absence, AbsenceId, AttendanceEvent, AttendanceEventId, DateRange, DayPlan, Employment,
    EmploymentId, Issue, IssueKind, Minutes, PersonId, PersonInput, PolicyVersion, Temporal,
    Validity,
};
use jiff::ToSpan;
use jiff::civil;
use jiff::tz::TimeZone;
use jiff_sqlx::ToSqlx;
use sqlx::PgPool;
use sqlx::types::Json;
use uuid::Uuid;

use crate::copies::{AbsenceData, DepartmentData, EmploymentData, parse_kind, touched_dates};

/// Facts of one person, ready for `engine::calculate`.
#[derive(Debug, Clone)]
pub struct Loaded {
    /// The person.
    pub person: PersonId,
    /// Engine input.
    pub input: PersonInput,
    /// Issues found while loading, to add to the engine's (D-040: time zone conflict).
    pub issues: Vec<Issue>,
}

/// Loading failed.
#[derive(Debug, thiserror::Error)]
pub enum LoadError {
    /// Database error.
    #[error(transparent)]
    Db(#[from] sqlx::Error),
    /// A copy breaks an invariant its owner guarantees.
    #[error("invalid copy data: {0}")]
    Data(String),
}

/// Loads `persons` for calculating `range`. Order follows `persons`; a person missing from the copy is skipped.
pub async fn load(
    pool: &PgPool,
    persons: &[PersonId],
    range: DateRange,
) -> Result<Vec<Loaded>, LoadError> {
    let ids: Vec<Uuid> = persons.iter().map(|p| p.0).collect();
    let known: BTreeSet<Uuid> =
        sqlx::query_scalar!("SELECT id FROM persons_copy WHERE id = ANY($1)", &ids)
            .fetch_all(pool)
            .await?
            .into_iter()
            .collect();
    let employments = sqlx::query!(
        r#"SELECT id, person_id, data AS "data: Json<EmploymentData>"
           FROM employments_copy WHERE person_id = ANY($1) ORDER BY id"#,
        &ids
    )
    .fetch_all(pool)
    .await?;
    // Simplification: every department and policy per batch: fine for thousands; cache per process if it shows in p95.
    let departments: HashMap<Uuid, DepartmentData> =
        sqlx::query!(r#"SELECT id, data AS "data: Json<DepartmentData>" FROM departments_copy"#)
            .fetch_all(pool)
            .await?
            .into_iter()
            .map(|r| (r.id, r.data.0))
            .collect();
    let employment_ids: Vec<Uuid> = employments.iter().map(|e| e.id).collect();
    let policies = Policies::load(pool, &employment_ids).await?;

    // Employments with resolved policies, grouped by person.
    let mut by_person: HashMap<Uuid, Vec<(Employment, Temporal<Uuid>)>> = HashMap::new();
    for row in employments {
        let data = row.data.0;
        let employment = Employment {
            id: EmploymentId(row.id),
            fte: data.fte,
            full_time_norm: data.full_time_norm,
            additional_hours_threshold: data.additional_hours_threshold,
            policy: policies.resolve(row.id, &data.department),
            plans: Vec::new(),
            absences: Vec::new(),
            time_bank_opening: Minutes::ZERO,
        };
        by_person
            .entry(row.person_id)
            .or_default()
            .push((employment, data.department));
    }

    // Facts window per person, and their union for the queries.
    let windows: HashMap<Uuid, DateRange> = ids
        .iter()
        .map(|id| {
            let employments = by_person.get(id).map_or(&[][..], Vec::as_slice);
            (*id, window(employments.iter().map(|(e, _)| e), range))
        })
        .collect();
    let lo = windows
        .values()
        .map(|w| w.start)
        .min()
        .unwrap_or(range.start);
    let hi = windows.values().map(|w| w.end).max().unwrap_or(range.end);
    // Instants: one more day on each side, filtered by local dates per person below.
    let from = lo
        .saturating_sub(1.day())
        .to_zoned(TimeZone::UTC)
        .map_err(data_error)?
        .timestamp();
    let until = hi
        .saturating_add(2.days())
        .to_zoned(TimeZone::UTC)
        .map_err(data_error)?
        .timestamp();

    let events = sqlx::query!(
        r#"SELECT id, person_id, at AS "at: jiff_sqlx::Timestamp", kind, uncertain, remote
           FROM attendance_events_copy
           WHERE person_id = ANY($1) AND at >= $2 AND at < $3"#,
        &ids,
        from.to_sqlx() as _,
        until.to_sqlx() as _,
    )
    .fetch_all(pool)
    .await?;
    let first_month = lo.first_of_month();
    let plans = sqlx::query!(
        r#"SELECT employment_id, days AS "days: Json<Vec<DayPlan>>"
           FROM plans_copy WHERE person_id = ANY($1) AND month BETWEEN $2 AND $3"#,
        &ids,
        first_month.to_sqlx() as _,
        hi.to_sqlx() as _,
    )
    .fetch_all(pool)
    .await?;
    let absences = sqlx::query!(
        r#"SELECT id, employment_id, data AS "data: Json<AbsenceData>"
           FROM absences_copy WHERE person_id = ANY($1) AND dates && daterange($2, $3, '[]')
           ORDER BY id"#,
        &ids,
        lo.to_sqlx() as _,
        hi.to_sqlx() as _,
    )
    .fetch_all(pool)
    .await?;
    let holidays: Vec<civil::Date> = sqlx::query_scalar!(
        r#"SELECT date AS "date: jiff_sqlx::Date" FROM holidays_copy WHERE date BETWEEN $1 AND $2 ORDER BY date"#,
        lo.to_sqlx() as _,
        hi.to_sqlx() as _,
    )
    .fetch_all(pool)
    .await?
    .into_iter()
    .map(|d| d.to_jiff())
    .collect();

    // Plans and absences into their employments.
    let mut employment_owner: HashMap<Uuid, (Uuid, usize)> = HashMap::new();
    for (person, list) in &by_person {
        for (i, (e, _)) in list.iter().enumerate() {
            employment_owner.insert(e.id.0, (*person, i));
        }
    }
    for row in plans {
        if let Some(&(person, i)) = employment_owner.get(&row.employment_id) {
            let w = windows[&person];
            if let Some(list) = by_person.get_mut(&person) {
                list[i]
                    .0
                    .plans
                    .extend(row.days.0.into_iter().filter(|d| w.contains(d.date)));
            }
        }
    }
    for row in absences {
        if let Some(&(person, i)) = employment_owner.get(&row.employment_id) {
            let w = windows[&person];
            let (first, last) = touched_dates(row.data.0.span);
            if first <= w.end
                && w.start <= last
                && let Some(list) = by_person.get_mut(&person)
            {
                list[i].0.absences.push(Absence {
                    id: AbsenceId(row.id),
                    behaviour: row.data.0.behaviour,
                    span: row.data.0.span,
                });
            }
        }
    }
    for list in by_person.values_mut() {
        for (e, _) in list.iter_mut() {
            e.plans.sort_by_key(|p| p.date);
        }
    }

    let mut events_by_person: HashMap<Uuid, Vec<AttendanceEvent>> = HashMap::new();
    for row in events {
        let kind = parse_kind(&row.kind)
            .ok_or_else(|| LoadError::Data(format!("attendance event kind {:?}", row.kind)))?;
        events_by_person
            .entry(row.person_id)
            .or_default()
            .push(AttendanceEvent {
                id: AttendanceEventId(row.id),
                at: row.at.to_jiff(),
                kind,
                uncertain: row.uncertain,
                remote: row.remote,
            });
    }

    let mut out = Vec::with_capacity(persons.len());
    for person in persons {
        if !known.contains(&person.0) {
            continue;
        }
        let list = by_person.remove(&person.0).unwrap_or_default();
        let (time_zone, conflict) = time_zone(&list, &departments, range)?;
        let w = windows[&person.0];
        let mut attendance_events = events_by_person.remove(&person.0).unwrap_or_default();
        attendance_events.retain(|e| w.contains(time_zone.to_datetime(e.at).date()));
        let issues = conflict
            .then_some(Issue {
                kind: IssueKind::TimeZoneConflict,
                date: range.start,
                employment: None,
                blocks_closing: true,
            })
            .into_iter()
            .collect();
        out.push(Loaded {
            person: *person,
            input: PersonInput {
                time_zone,
                attendance_events,
                corrections: Vec::new(),
                employments: list.into_iter().map(|(e, _)| e).collect(),
                holidays: holidays
                    .iter()
                    .copied()
                    .filter(|d| w.contains(*d))
                    .collect(),
            },
            issues,
        });
    }
    Ok(out)
}

/// Whole settlement periods intersecting `range`, ±1 day.
fn window<'a>(employments: impl Iterator<Item = &'a Employment>, range: DateRange) -> DateRange {
    let (mut start, mut end) = (range.start, range.end);
    for e in employments {
        for p in engine::settlement_periods(e, range) {
            start = start.min(p.start);
            end = end.max(p.end);
        }
    }
    DateRange {
        start: start.saturating_sub(1.day()),
        end: end.saturating_add(1.day()),
    }
}

/// Zone of the earliest employment's department; more than one zone in the range is a conflict (D-040).
fn time_zone(
    employments: &[(Employment, Temporal<Uuid>)],
    departments: &HashMap<Uuid, DepartmentData>,
    range: DateRange,
) -> Result<(TimeZone, bool), LoadError> {
    let mut by_start: Vec<&Temporal<Uuid>> = employments.iter().map(|(_, d)| d).collect();
    by_start.sort_by_key(|d| d.0.iter().map(|v| v.from).min());
    let mut zones: Vec<String> = Vec::new();
    // Simplification: zones checked at both ends of the range only; a change and back inside it goes unnoticed.
    for department in by_start {
        for date in [range.start, range.end] {
            if let Some(id) = department.at(date) {
                let zone = zone_of(*id, date, departments)?;
                if !zones.contains(&zone) {
                    zones.push(zone);
                }
            }
        }
    }
    let Some(first) = zones.first() else {
        return Ok((TimeZone::UTC, false));
    };
    let tz = TimeZone::get(first).map_err(data_error)?;
    Ok((tz, zones.len() > 1))
}

/// IANA zone of a department on `date`, inherited up to the root (D-021).
fn zone_of(
    mut department: Uuid,
    date: civil::Date,
    departments: &HashMap<Uuid, DepartmentData>,
) -> Result<String, LoadError> {
    for _ in 0..64 {
        let d = departments
            .get(&department)
            .ok_or_else(|| LoadError::Data(format!("department {department} missing")))?;
        if let Some(Some(zone)) = d.time_zone.at(date) {
            return Ok(zone.clone());
        }
        match d.parent.at(date) {
            Some(Some(parent)) => department = *parent,
            _ => break,
        }
    }
    Err(LoadError::Data(format!(
        "department {department} has no time zone up to the root on {date}"
    )))
}

/// Policy versions and assignments (D-033): the employment override wins over its direct department.
struct Policies {
    versions: HashMap<Uuid, Vec<(civil::Date, PolicyVersion)>>,
    departments: HashMap<Uuid, Vec<Assignment>>,
    employments: HashMap<Uuid, Vec<Assignment>>,
}

struct Assignment {
    policy: Option<Uuid>,
    from: civil::Date,
    /// Exclusive.
    until: Option<civil::Date>,
}

impl Assignment {
    fn covers(&self, date: civil::Date) -> bool {
        self.from <= date && self.until.is_none_or(|u| date < u)
    }
}

impl Policies {
    async fn load(pool: &PgPool, employments: &[Uuid]) -> Result<Self, LoadError> {
        let mut versions: HashMap<Uuid, Vec<(civil::Date, PolicyVersion)>> = HashMap::new();
        for row in sqlx::query!(
            r#"SELECT policy_id, valid_from AS "valid_from: jiff_sqlx::Date",
                      content AS "content: Json<PolicyVersion>"
               FROM policy_versions ORDER BY policy_id, valid_from"#
        )
        .fetch_all(pool)
        .await?
        {
            versions
                .entry(row.policy_id)
                .or_default()
                .push((row.valid_from.to_jiff(), row.content.0));
        }
        let mut departments: HashMap<Uuid, Vec<Assignment>> = HashMap::new();
        let mut by_employment: HashMap<Uuid, Vec<Assignment>> = HashMap::new();
        for row in sqlx::query!(
            r#"SELECT target_kind, target_id, policy_id,
                      lower(during) AS "from!: jiff_sqlx::Date", upper(during) AS "until: jiff_sqlx::Date"
               FROM policy_assignments
               WHERE target_kind = 'department' OR target_id = ANY($1)"#,
            employments
        )
        .fetch_all(pool)
        .await?
        {
            let a = Assignment {
                policy: row.policy_id,
                from: row.from.to_jiff(),
                until: row.until.map(|d| d.to_jiff()),
            };
            let map = if row.target_kind == "department" {
                &mut departments
            } else {
                &mut by_employment
            };
            map.entry(row.target_id).or_default().push(a);
        }
        Ok(Self {
            versions,
            departments,
            employments: by_employment,
        })
    }

    /// Policy of an employment over time; a gap = no policy (D-033).
    fn resolve(&self, employment: Uuid, department: &Temporal<Uuid>) -> Temporal<PolicyVersion> {
        let own = self
            .employments
            .get(&employment)
            .map_or(&[][..], Vec::as_slice);
        // Every date where something may change.
        let mut bounds: BTreeSet<civil::Date> = BTreeSet::new();
        for v in &department.0 {
            bounds.insert(v.from);
            bounds.extend(v.until.map(|u| u.saturating_add(1.day())));
            for a in self
                .departments
                .get(&v.value)
                .map_or(&[][..], Vec::as_slice)
            {
                bounds.insert(a.from);
                bounds.extend(a.until);
            }
        }
        for a in own {
            bounds.insert(a.from);
            bounds.extend(a.until);
        }
        let policy_at = |date: civil::Date| -> Option<Uuid> {
            if let Some(a) = own.iter().find(|a| a.covers(date))
                && let Some(p) = a.policy
            {
                return Some(p);
            }
            let dept = department.at(date)?;
            self.departments
                .get(dept)?
                .iter()
                .find(|a| a.covers(date))?
                .policy
        };
        for policy in bounds
            .iter()
            .filter_map(|d| policy_at(*d))
            .collect::<BTreeSet<_>>()
        {
            bounds.extend(
                self.versions
                    .get(&policy)
                    .into_iter()
                    .flatten()
                    .map(|(from, _)| *from),
            );
        }

        let mut out: Vec<Validity<PolicyVersion>> = Vec::new();
        let bounds: Vec<civil::Date> = bounds.into_iter().collect();
        for (i, &from) in bounds.iter().enumerate() {
            let until = bounds.get(i + 1).map(|next| next.saturating_sub(1.day()));
            let version = policy_at(from).and_then(|p| {
                self.versions
                    .get(&p)?
                    .iter()
                    .rev()
                    .find(|(valid_from, _)| *valid_from <= from)
                    .map(|(_, v)| v.clone())
            });
            let Some(value) = version else { continue };
            match out.last_mut() {
                Some(last)
                    if last.value == value
                        && last.until.map(|u| u.saturating_add(1.day())) == Some(from) =>
                {
                    last.until = until;
                }
                _ => out.push(Validity { from, until, value }),
            }
        }
        Temporal(out)
    }
}

fn data_error(e: impl std::fmt::Display) -> LoadError {
    LoadError::Data(e.to_string())
}
