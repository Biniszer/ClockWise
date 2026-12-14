use std::collections::{BTreeSet, HashMap};

use engine::{
    Absence, AbsenceId, AttendanceEvent, AttendanceEventId, Correction, CorrectionId, DateRange,
    Employment, EmploymentId, Issue, IssueKind, Minutes, PersonId, PersonInput, PolicyVersion,
    Temporal, Validity,
};
use jiff::ToSpan;
use jiff::civil;
use jiff::tz::TimeZone;
use jiff_sqlx::ToSqlx;
use sqlx::PgPool;
use sqlx::types::Json;
use uuid::Uuid;

use crate::copies::{AbsenceData, DepartmentData, EmploymentData, parse_kind, touched_dates};

#[derive(Debug, Clone)]
pub struct Loaded {
    pub person: PersonId,
    pub input: PersonInput,
    pub issues: Vec<Issue>,
}

impl Loaded {
    pub fn calculate(&self, range: DateRange, now: Option<jiff::Timestamp>) -> engine::Calculation {
        let mut calculation = engine::calculate(&self.input, range, now);
        calculation.issues.extend(self.issues.iter().cloned());
        calculation
    }
}

#[derive(Debug, thiserror::Error)]
pub enum LoadError {
    #[error(transparent)]
    Db(#[from] sqlx::Error),
    #[error("invalid copy data: {0}")]
    Data(String),
}

pub async fn load(
    pool: &PgPool,
    persons: &[PersonId],
    range: DateRange,
) -> Result<Vec<Loaded>, LoadError> {
    let ids: Vec<Uuid> = persons.iter().map(|p| p.0).collect();
    let known: BTreeSet<Uuid> = sqlx::query_scalar!(
        "SELECT c.id FROM unnest($1::uuid[]) AS p(id) JOIN persons_copy c ON c.id = p.id",
        &ids
    )
    .fetch_all(pool)
    .await?
    .into_iter()
    .collect();
    let employments = sqlx::query!(
        r#"SELECT e.id, e.person_id, e.data AS "data: Json<EmploymentData>"
           FROM unnest($1::uuid[]) AS p(id) JOIN employments_copy e ON e.person_id = p.id
           ORDER BY e.id"#,
        &ids
    )
    .fetch_all(pool)
    .await?;
    let departments: HashMap<Uuid, DepartmentData> =
        sqlx::query!(r#"SELECT id, data AS "data: Json<DepartmentData>" FROM departments_copy"#)
            .fetch_all(pool)
            .await?
            .into_iter()
            .map(|r| (r.id, r.data.0))
            .collect();
    let employment_ids: Vec<Uuid> = employments.iter().map(|e| e.id).collect();
    let policies = Policies::load(pool, &employment_ids).await?;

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
    let wanted: Vec<(Uuid, civil::Date)> = by_person
        .values()
        .flatten()
        .filter_map(|(e, _)| {
            engine::settlement_periods(e, range)
                .first()
                .map(|p| (e.id.0, p.start.saturating_sub(1.day())))
        })
        .collect();
    let openings = crate::settlement::openings(pool, &wanted).await?;
    for (e, _) in by_person.values_mut().flatten() {
        if let Some(&carried) = openings.get(&e.id.0) {
            e.time_bank_opening = Minutes(carried);
        }
    }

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
    let from = lo
        .saturating_sub(1.day())
        .to_zoned_datetime(TimeZone::UTC)
        .map_err(data_error)?
        .timestamp();
    let until = hi
        .saturating_add(2.days())
        .to_zoned_datetime(TimeZone::UTC)
        .map_err(data_error)?
        .timestamp();

    let events = sqlx::query!(
        r#"SELECT e.id, e.person_id, e.at AS "at: jiff_sqlx::Timestamp", e.kind, e.uncertain, e.remote
           FROM unnest($1::uuid[]) AS p(id) JOIN attendance_events_copy e ON e.person_id = p.id
           WHERE e.at >= $2 AND e.at < $3"#,
        &ids,
        from.to_sqlx() as _,
        until.to_sqlx() as _,
    )
    .fetch_all(pool)
    .await?;
    let corrections = sqlx::query!(
        r#"SELECT c.id, c.person_id, c.op AS "op: Json<crate::corrections::Op>",
                  c.first_day AS "first_day: jiff_sqlx::Date", c.last_day AS "last_day: jiff_sqlx::Date"
           FROM unnest($1::uuid[]) AS p(id) JOIN corrections c ON c.person_id = p.id
           WHERE c.first_day <= $3 AND c.last_day >= $2
           ORDER BY c.created_at, c.id"#,
        &ids,
        lo.to_sqlx() as _,
        hi.to_sqlx() as _,
    )
    .fetch_all(pool)
    .await?;
    let first_month = lo.first_of_month();
    let plans = sqlx::query!(
        r#"SELECT e.employment_id, e.days
           FROM unnest($1::uuid[]) AS p(id) JOIN plans_copy e ON e.person_id = p.id
           WHERE e.month BETWEEN $2 AND $3"#,
        &ids,
        first_month.to_sqlx() as _,
        hi.to_sqlx() as _,
    )
    .fetch_all(pool)
    .await?;
    let absences = sqlx::query!(
        r#"SELECT e.id, e.employment_id, e.data AS "data: Json<AbsenceData>"
           FROM unnest($1::uuid[]) AS p(id) JOIN absences_copy e ON e.person_id = p.id
           WHERE e.dates && daterange($2, $3, '[]')
           ORDER BY e.id"#,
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

    let mut employment_owner: HashMap<Uuid, (Uuid, usize)> = HashMap::new();
    for (person, list) in &by_person {
        for (i, (e, _)) in list.iter().enumerate() {
            employment_owner.insert(e.id.0, (*person, i));
        }
    }
    for row in plans {
        let days = crate::copies::decode_plan_days(&row.days).map_err(LoadError::Data)?;
        if let Some(&(person, i)) = employment_owner.get(&row.employment_id) {
            let w = windows[&person];
            if let Some(list) = by_person.get_mut(&person) {
                list[i]
                    .0
                    .plans
                    .extend(days.into_iter().filter(|d| w.contains(d.date)));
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

    let mut corrections_by_person: HashMap<Uuid, Vec<(DateRange, Correction)>> = HashMap::new();
    for row in corrections {
        let op = row.op.0.to_engine().ok_or_else(|| {
            LoadError::Data(format!(
                "correction {} without an attendance event id",
                row.id
            ))
        })?;
        corrections_by_person
            .entry(row.person_id)
            .or_default()
            .push((
                DateRange {
                    start: row.first_day.to_jiff(),
                    end: row.last_day.to_jiff(),
                },
                Correction {
                    id: CorrectionId(row.id),
                    op,
                },
            ));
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
                corrections: corrections_by_person
                    .remove(&person.0)
                    .unwrap_or_default()
                    .into_iter()
                    .filter(|(days, _)| days.start <= w.end && w.start <= days.end)
                    .map(|(_, c)| c)
                    .collect(),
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

fn time_zone(
    employments: &[(Employment, Temporal<Uuid>)],
    departments: &HashMap<Uuid, DepartmentData>,
    range: DateRange,
) -> Result<(TimeZone, bool), LoadError> {
    let mut by_start: Vec<&Temporal<Uuid>> = employments.iter().map(|(_, d)| d).collect();
    by_start.sort_by_key(|d| d.0.iter().map(|v| v.from).min());
    let mut zones: Vec<String> = Vec::new();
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

struct Policies {
    versions: HashMap<Uuid, Vec<(civil::Date, PolicyVersion)>>,
    departments: HashMap<Uuid, Vec<Assignment>>,
    employments: HashMap<Uuid, Vec<Assignment>>,
}

struct Assignment {
    policy: Option<Uuid>,
    from: civil::Date,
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

    fn policy_at(
        &self,
        own: &[Assignment],
        department: &Temporal<Uuid>,
        date: civil::Date,
    ) -> Option<Uuid> {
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
    }

    fn bounds(
        &self,
        employment: Uuid,
        department: &Temporal<Uuid>,
        from: civil::Date,
        until: civil::Date,
    ) -> BTreeSet<civil::Date> {
        let mut out = BTreeSet::from([from]);
        for v in &department.0 {
            out.insert(v.from);
            out.extend(v.until.map(|u| u.saturating_add(1.day())));
            for a in self
                .departments
                .get(&v.value)
                .map_or(&[][..], Vec::as_slice)
            {
                out.insert(a.from);
                out.extend(a.until);
            }
        }
        for a in self
            .employments
            .get(&employment)
            .map_or(&[][..], Vec::as_slice)
        {
            out.insert(a.from);
            out.extend(a.until);
        }
        out.retain(|d| *d >= from && *d < until);
        out
    }

    fn resolve(&self, employment: Uuid, department: &Temporal<Uuid>) -> Temporal<PolicyVersion> {
        let own = self
            .employments
            .get(&employment)
            .map_or(&[][..], Vec::as_slice);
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
        let policy_at = |date: civil::Date| self.policy_at(own, department, date);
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

#[derive(Debug, Clone, Copy)]
pub enum PolicyChange {
    Version(Uuid),
    Department(Uuid),
    Employment(Uuid),
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Impact {
    pub employments: i64,
    pub closed_periods: i64,
}

pub async fn policy_impact(
    pool: &PgPool,
    change: PolicyChange,
    from: civil::Date,
    today: civil::Date,
) -> Result<Impact, LoadError> {
    if from >= today {
        return Ok(Impact {
            employments: 0,
            closed_periods: 0,
        });
    }
    let rows =
        sqlx::query!(r#"SELECT id, data AS "data: Json<EmploymentData>" FROM employments_copy"#)
            .fetch_all(pool)
            .await?;
    let ids: Vec<Uuid> = rows.iter().map(|r| r.id).collect();
    let policies = Policies::load(pool, &ids).await?;
    let affected: Vec<Uuid> = rows
        .iter()
        .filter(|r| {
            let department = &r.data.0.department;
            let own = policies
                .employments
                .get(&r.id)
                .map_or(&[][..], Vec::as_slice);
            policies
                .bounds(r.id, department, from, today)
                .into_iter()
                .any(|d| match change {
                    PolicyChange::Version(p) => policies.policy_at(own, department, d) == Some(p),
                    PolicyChange::Department(x) => department.at(d) == Some(&x),
                    PolicyChange::Employment(e) => r.id == e,
                })
        })
        .map(|r| r.id)
        .collect();
    let closed_periods = sqlx::query_scalar!(
        r#"SELECT count(*) AS "n!" FROM closings WHERE state = 'closed' AND employment_id = ANY($1) AND period_end >= $2"#,
        &affected,
        from.to_sqlx() as _,
    )
    .fetch_one(pool)
    .await?;
    Ok(Impact {
        employments: i64::try_from(affected.len()).unwrap_or(i64::MAX),
        closed_periods,
    })
}

pub async fn holiday_impact(
    pool: &PgPool,
    dates: &[civil::Date],
    today: civil::Date,
) -> Result<Impact, LoadError> {
    let past: Vec<civil::Date> = dates.iter().copied().filter(|d| *d < today).collect();
    if past.is_empty() {
        return Ok(Impact {
            employments: 0,
            closed_periods: 0,
        });
    }
    let rows =
        sqlx::query!(r#"SELECT id, data AS "data: Json<EmploymentData>" FROM employments_copy"#)
            .fetch_all(pool)
            .await?;
    let employments = rows
        .iter()
        .filter(|r| past.iter().any(|d| r.data.0.department.at(*d).is_some()))
        .count();
    let days: Vec<String> = past.iter().map(ToString::to_string).collect();
    let closed_periods = sqlx::query_scalar!(
        r#"SELECT count(*) AS "n!" FROM closings c WHERE c.state = 'closed' AND EXISTS (SELECT 1 FROM unnest($1::text[]) AS d(day) WHERE d.day::date BETWEEN c.period_start AND c.period_end)"#,
        &days,
    )
    .fetch_one(pool)
    .await?;
    Ok(Impact {
        employments: i64::try_from(employments).unwrap_or(i64::MAX),
        closed_periods,
    })
}
