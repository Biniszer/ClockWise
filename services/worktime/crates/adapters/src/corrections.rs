use std::collections::HashMap;

use engine::{
    AttendanceEvent, AttendanceEventId, AttendanceEventKind, CorrectionId, CorrectionOp, DateRange,
    EmploymentId, OvertimeDestination, PersonId, SegmentKey, SuggestionKey,
};
use jiff::civil::Date;
use jiff::tz::TimeZone;
use jiff::{Timestamp, ToSpan};
use jiff_sqlx::ToSqlx;
use serde::{Deserialize, Serialize};
use sqlx::types::Json;
use sqlx::{PgConnection, PgExecutor, PgPool};
use utoipa::ToSchema;
use uuid::Uuid;

use crate::LoadError;
use crate::copies::EmploymentData;

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub struct NewAttendanceEvent {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    #[schema(read_only)]
    pub id: Option<AttendanceEventId>,
    #[schema(value_type = String, format = DateTime)]
    pub at: Timestamp,
    pub kind: AttendanceEventKind,
    pub remote: bool,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize, ToSchema)]
#[serde(rename_all = "snake_case")]
pub enum OffPlanCategory {
    Overtime,
    MakeUp,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize, ToSchema)]
#[serde(tag = "kind", rename_all = "snake_case")]
pub enum Op {
    AddAttendanceEvent {
        #[serde(rename = "attendanceEvent")]
        attendance_event: NewAttendanceEvent,
    },
    CancelAttendanceEvent {
        #[serde(rename = "attendanceEvent")]
        attendance_event: AttendanceEventId,
    },
    ReplaceAttendanceEvent {
        cancel: AttendanceEventId,
        add: NewAttendanceEvent,
    },
    AssignSegment {
        segment: AttendanceEventId,
        #[serde(rename = "employmentId")]
        employment: EmploymentId,
    },
    AcceptSuggestion {
        anchor: AttendanceEventId,
        missing: AttendanceEventKind,
    },
    ApproveOffPlan {
        #[serde(rename = "employmentId")]
        employment: EmploymentId,
        #[schema(value_type = String, format = DateTime)]
        start: Timestamp,
        #[schema(value_type = String, format = DateTime)]
        end: Timestamp,
        category: OffPlanCategory,
    },
    SetOvertimeDestination {
        #[serde(rename = "employmentId")]
        employment: EmploymentId,
        #[schema(value_type = String, format = Date)]
        date: Date,
        destination: OvertimeDestination,
    },
    AcceptDstWarning {
        #[serde(rename = "employmentId")]
        employment: EmploymentId,
        #[serde(rename = "workingDayStart")]
        #[schema(value_type = String, format = DateTime)]
        working_day_start: Timestamp,
    },
    ConfirmAttendanceEvent {
        #[serde(rename = "attendanceEvent")]
        attendance_event: AttendanceEventId,
    },
    AdjustPeriod {
        #[serde(rename = "employmentId")]
        employment: EmploymentId,
        #[schema(value_type = String, format = Date)]
        date: Date,
        #[schema(value_type = String)]
        measure: engine::Measure,
        #[schema(value_type = i64)]
        minutes: engine::Minutes,
    },
}

impl Op {
    pub fn requestable(self) -> bool {
        !matches!(
            self,
            Self::ApproveOffPlan { .. }
                | Self::SetOvertimeDestination { .. }
                | Self::AdjustPeriod { .. }
        )
    }

    pub fn permission(self, own: bool) -> &'static str {
        match self {
            Self::SetOvertimeDestination { .. } => "time_bank.assign",
            Self::AdjustPeriod { .. } => "period.close",
            Self::ApproveOffPlan { .. } => "off_plan.approve",
            _ if own => "attendance_event.correct_own",
            _ => "attendance_event.correct",
        }
    }

    pub fn employment(self) -> Option<EmploymentId> {
        match self {
            Self::AssignSegment { employment, .. }
            | Self::ApproveOffPlan { employment, .. }
            | Self::SetOvertimeDestination { employment, .. }
            | Self::AcceptDstWarning { employment, .. }
            | Self::AdjustPeriod { employment, .. } => Some(employment),
            _ => None,
        }
    }

    pub fn valid(self) -> bool {
        match self {
            Self::ApproveOffPlan { start, end, .. } => start < end,
            _ => true,
        }
    }

    fn targets(self) -> Option<AttendanceEventId> {
        match self {
            Self::CancelAttendanceEvent {
                attendance_event: id,
            }
            | Self::ReplaceAttendanceEvent { cancel: id, .. }
            | Self::ConfirmAttendanceEvent {
                attendance_event: id,
            }
            | Self::AssignSegment { segment: id, .. }
            | Self::AcceptSuggestion { anchor: id, .. } => Some(id),
            _ => None,
        }
    }

    fn cancels(self) -> Option<AttendanceEventId> {
        match self {
            Self::CancelAttendanceEvent {
                attendance_event: id,
            }
            | Self::ReplaceAttendanceEvent { cancel: id, .. } => Some(id),
            _ => None,
        }
    }

    fn adds(self) -> Option<NewAttendanceEvent> {
        match self {
            Self::AddAttendanceEvent {
                attendance_event: e,
            }
            | Self::ReplaceAttendanceEvent { add: e, .. } => Some(e),
            _ => None,
        }
    }

    fn with_added_id(self, id: Option<AttendanceEventId>) -> Self {
        match self {
            Self::AddAttendanceEvent {
                attendance_event: e,
            } => Self::AddAttendanceEvent {
                attendance_event: NewAttendanceEvent { id, ..e },
            },
            Self::ReplaceAttendanceEvent { cancel, add } => Self::ReplaceAttendanceEvent {
                cancel,
                add: NewAttendanceEvent { id, ..add },
            },
            other => other,
        }
    }

    pub fn with_new_ids(self) -> Self {
        self.with_added_id(Some(AttendanceEventId(Uuid::now_v7())))
    }

    pub fn same_as(self, other: Self) -> bool {
        self.with_added_id(None) == other.with_added_id(None)
    }

    pub fn to_engine(self) -> Option<CorrectionOp> {
        let event = |e: NewAttendanceEvent| {
            Some(AttendanceEvent {
                id: e.id?,
                at: e.at,
                kind: e.kind,
                uncertain: false,
                remote: e.remote,
            })
        };
        Some(match self {
            Self::AddAttendanceEvent { attendance_event } => {
                CorrectionOp::AddAttendanceEvent(event(attendance_event)?)
            }
            Self::CancelAttendanceEvent { attendance_event } => {
                CorrectionOp::CancelAttendanceEvent(attendance_event)
            }
            Self::ReplaceAttendanceEvent { cancel, add } => CorrectionOp::ReplaceAttendanceEvent {
                cancel,
                add: event(add)?,
            },
            Self::AssignSegment {
                segment,
                employment,
            } => CorrectionOp::AssignSegment {
                segment: SegmentKey(segment),
                employment,
            },
            Self::AcceptSuggestion { anchor, missing } => {
                CorrectionOp::AcceptSuggestion(SuggestionKey { anchor, missing })
            }
            Self::ApproveOffPlan {
                employment,
                start,
                end,
                category,
            } => CorrectionOp::ApproveOffPlan {
                employment,
                start,
                end,
                category: match category {
                    OffPlanCategory::Overtime => engine::OffPlanCategory::Overtime,
                    OffPlanCategory::MakeUp => engine::OffPlanCategory::MakeUp,
                },
            },
            Self::SetOvertimeDestination {
                employment,
                date,
                destination,
            } => CorrectionOp::SetOvertimeDestination {
                employment,
                date,
                destination,
            },
            Self::AcceptDstWarning {
                employment,
                working_day_start,
            } => CorrectionOp::AcceptDstWarning {
                employment,
                working_day_start,
            },
            Self::ConfirmAttendanceEvent { attendance_event } => {
                CorrectionOp::ConfirmAttendanceEvent(attendance_event)
            }
            Self::AdjustPeriod {
                employment,
                date,
                measure,
                minutes,
            } => CorrectionOp::AdjustPeriod {
                employment,
                date,
                measure,
                minutes,
            },
        })
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Days {
    pub first: Date,
    pub last: Date,
}

impl Days {
    pub fn both(self) -> [Date; 2] {
        [self.first, self.last]
    }

    pub fn overlaps(self, range: DateRange) -> bool {
        self.first <= range.end && range.start <= self.last
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Invalid {
    PersonNotFound,
    UnknownAttendanceEvent,
    UnknownEmployment,
}

pub async fn check(
    pool: &PgPool,
    person: PersonId,
    op: Op,
) -> Result<Result<Days, Invalid>, LoadError> {
    let exists = sqlx::query_scalar!(
        r#"SELECT EXISTS (SELECT 1 FROM persons_copy WHERE id = $1) AS "exists!""#,
        person.0
    )
    .fetch_one(pool)
    .await?;
    if !exists {
        return Ok(Err(Invalid::PersonNotFound));
    }
    let mut instants = Vec::new();
    if let Some(target) = op.targets() {
        let Some(at) = effective_event(pool, person, target).await? else {
            return Ok(Err(Invalid::UnknownAttendanceEvent));
        };
        instants.push(at);
    }
    instants.extend(op.adds().map(|e| e.at));
    let mut dates = Vec::new();
    match op {
        Op::ApproveOffPlan { start, end, .. } => instants.extend([start, end]),
        Op::AcceptDstWarning {
            working_day_start, ..
        } => instants.push(working_day_start),
        Op::SetOvertimeDestination { date, .. } => dates.push(date),
        Op::AdjustPeriod { date, .. } => dates.push(date),
        _ => {}
    }
    let utc: Vec<Date> = instants
        .iter()
        .map(|t| t.to_zoned_datetime(TimeZone::UTC).date())
        .chain(dates.iter().copied())
        .collect();
    let (Some(lo), Some(hi)) = (utc.iter().min(), utc.iter().max()) else {
        return Err(LoadError::Data("operation without a day".to_owned()));
    };
    let range = DateRange {
        start: lo.saturating_sub(1.day()),
        end: hi.saturating_add(1.day()),
    };
    let Some(loaded) = crate::load(pool, &[person], range).await?.pop() else {
        return Ok(Err(Invalid::PersonNotFound));
    };
    if let Some(e) = op.employment()
        && !loaded.input.employments.iter().any(|x| x.id == e)
    {
        return Ok(Err(Invalid::UnknownEmployment));
    }
    let tz = &loaded.input.time_zone;
    let days: Vec<Date> = instants
        .iter()
        .map(|t| tz.to_datetime(*t).date())
        .chain(dates)
        .collect();
    match (days.iter().min(), days.iter().max()) {
        (Some(&first), Some(&last)) => Ok(Ok(Days { first, last })),
        _ => Err(LoadError::Data("operation without a day".to_owned())),
    }
}

async fn effective_event(
    pool: &PgPool,
    person: PersonId,
    id: AttendanceEventId,
) -> sqlx::Result<Option<Timestamp>> {
    let ops = sqlx::query_scalar!(
        r#"SELECT op AS "op: Json<Op>" FROM corrections WHERE person_id = $1"#,
        person.0
    )
    .fetch_all(pool)
    .await?;
    if ops.iter().any(|op| op.0.cancels() == Some(id)) {
        return Ok(None);
    }
    if let Some(e) = ops
        .iter()
        .filter_map(|op| op.0.adds())
        .find(|e| e.id == Some(id))
    {
        return Ok(Some(e.at));
    }
    Ok(sqlx::query_scalar!(
        r#"SELECT at AS "at: jiff_sqlx::Timestamp" FROM attendance_events_copy WHERE person_id = $1 AND id = $2"#,
        person.0,
        id.0,
    )
    .fetch_optional(pool)
    .await?
    .map(|at| at.to_jiff()))
}

pub async fn employments_of(
    ex: impl PgExecutor<'_>,
    persons: &[Uuid],
) -> sqlx::Result<HashMap<Uuid, Vec<Uuid>>> {
    let mut out: HashMap<Uuid, Vec<Uuid>> = HashMap::new();
    for r in sqlx::query!(
        "SELECT id, person_id FROM employments_copy WHERE person_id = ANY($1) ORDER BY id",
        persons
    )
    .fetch_all(ex)
    .await?
    {
        out.entry(r.person_id).or_default().push(r.id);
    }
    Ok(out)
}

pub async fn active_on(ex: impl PgExecutor<'_>, person: Uuid, day: Date) -> sqlx::Result<bool> {
    Ok(sqlx::query_scalar!(
        r#"SELECT data AS "data: Json<EmploymentData>" FROM employments_copy WHERE person_id = $1"#,
        person
    )
    .fetch_all(ex)
    .await?
    .iter()
    .any(|d| d.0.department.at(day).is_some()))
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub struct Correction {
    pub id: CorrectionId,
    pub person_id: PersonId,
    pub op: Op,
    pub reason: String,
    pub author_person_id: PersonId,
    pub request_id: Option<Uuid>,
    #[schema(value_type = String, format = DateTime)]
    pub created_at: Timestamp,
    #[serde(skip)]
    #[schema(ignore)]
    pub days: Days,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize, ToSchema)]
#[serde(rename_all = "snake_case")]
pub enum State {
    Submitted,
    Approved,
    Rejected,
    Withdrawn,
}

impl State {
    fn code(self) -> &'static str {
        match self {
            Self::Submitted => "submitted",
            Self::Approved => "approved",
            Self::Rejected => "rejected",
            Self::Withdrawn => "withdrawn",
        }
    }

    fn parse(s: &str) -> Self {
        match s {
            "approved" => Self::Approved,
            "rejected" => Self::Rejected,
            "withdrawn" => Self::Withdrawn,
            _ => Self::Submitted,
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub struct CorrectionRequest {
    pub id: Uuid,
    pub person_id: PersonId,
    pub op: Op,
    pub reason: String,
    pub state: State,
    pub version: i64,
    pub decided_by: Option<PersonId>,
    #[schema(value_type = Option<String>, format = DateTime)]
    pub decided_at: Option<Timestamp>,
    pub correction_id: Option<CorrectionId>,
    pub rejection_reason: Option<String>,
    #[schema(value_type = String, format = DateTime)]
    pub created_at: Timestamp,
    #[serde(skip)]
    #[schema(ignore)]
    pub days: Days,
}

pub async fn id_taken(ex: impl PgExecutor<'_>, id: Uuid) -> sqlx::Result<bool> {
    sqlx::query_scalar!(
        r#"SELECT EXISTS (SELECT 1 FROM corrections WHERE id = $1)
              OR EXISTS (SELECT 1 FROM correction_requests WHERE id = $1) AS "taken!""#,
        id
    )
    .fetch_one(ex)
    .await
}

pub async fn correction(ex: impl PgExecutor<'_>, id: Uuid) -> sqlx::Result<Option<Correction>> {
    Ok(sqlx::query!(
        r#"SELECT id, person_id, op AS "op: Json<Op>", reason, author_person_id, request_id,
                  first_day AS "first_day: jiff_sqlx::Date", last_day AS "last_day: jiff_sqlx::Date",
                  created_at AS "created_at: jiff_sqlx::Timestamp"
           FROM corrections WHERE id = $1"#,
        id
    )
    .fetch_optional(ex)
    .await?
    .map(|r| Correction {
        id: CorrectionId(r.id),
        person_id: PersonId(r.person_id),
        op: r.op.0,
        reason: r.reason,
        author_person_id: PersonId(r.author_person_id),
        request_id: r.request_id,
        created_at: r.created_at.to_jiff(),
        days: Days {
            first: r.first_day.to_jiff(),
            last: r.last_day.to_jiff(),
        },
    }))
}

pub async fn insert_correction(conn: &mut PgConnection, c: &Correction) -> sqlx::Result<bool> {
    let inserted = sqlx::query!(
        "INSERT INTO corrections (id, person_id, op, reason, author_person_id, request_id, first_day, last_day, created_at)
         VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) ON CONFLICT (id, first_day) DO NOTHING",
        c.id.0,
        c.person_id.0,
        Json(c.op) as _,
        c.reason,
        c.author_person_id.0,
        c.request_id,
        c.days.first.to_sqlx() as _,
        c.days.last.to_sqlx() as _,
        c.created_at.to_sqlx() as _,
    )
    .execute(&mut *conn)
    .await?
    .rows_affected();
    if inserted == 1 {
        crate::copies::persons_changed(
            conn,
            &[c.person_id.0],
            crate::copies::ChangeSource::Correction,
        )
        .await?;
    }
    Ok(inserted == 1)
}

pub async fn corrections_of(
    pool: &PgPool,
    person: PersonId,
    range: DateRange,
    after: Option<(Timestamp, Uuid)>,
    limit: i64,
) -> sqlx::Result<Vec<Correction>> {
    let (after_at, after_id) = after.unzip();
    Ok(sqlx::query!(
        r#"SELECT id, person_id, op AS "op: Json<Op>", reason, author_person_id, request_id,
                  first_day AS "first_day: jiff_sqlx::Date", last_day AS "last_day: jiff_sqlx::Date",
                  created_at AS "created_at: jiff_sqlx::Timestamp"
           FROM corrections
           WHERE person_id = $1 AND first_day <= $3 AND last_day >= $2
             AND ($4::timestamptz IS NULL OR (created_at, id) > ($4, $5))
           ORDER BY created_at, id
           LIMIT $6"#,
        person.0,
        range.start.to_sqlx() as _,
        range.end.to_sqlx() as _,
        after_at.map(|t| t.to_sqlx()) as _,
        after_id as _,
        limit,
    )
    .fetch_all(pool)
    .await?
    .into_iter()
    .map(|r| Correction {
        id: CorrectionId(r.id),
        person_id: PersonId(r.person_id),
        op: r.op.0,
        reason: r.reason,
        author_person_id: PersonId(r.author_person_id),
        request_id: r.request_id,
        created_at: r.created_at.to_jiff(),
        days: Days {
            first: r.first_day.to_jiff(),
            last: r.last_day.to_jiff(),
        },
    })
    .collect())
}

pub async fn request(ex: impl PgExecutor<'_>, id: Uuid) -> sqlx::Result<Option<CorrectionRequest>> {
    Ok(requests(ex, Some(id), None, 1).await?.pop())
}

pub async fn requests_page(
    ex: impl PgExecutor<'_>,
    after: Option<(bool, Timestamp, Uuid)>,
    limit: i64,
) -> sqlx::Result<Vec<CorrectionRequest>> {
    requests(ex, None, after, limit).await
}

async fn requests(
    ex: impl PgExecutor<'_>,
    id: Option<Uuid>,
    after: Option<(bool, Timestamp, Uuid)>,
    limit: i64,
) -> sqlx::Result<Vec<CorrectionRequest>> {
    let (decided, at, after_id) = match after {
        Some((d, t, i)) => (Some(d), Some(t.to_sqlx()), Some(i)),
        None => (None, None, None),
    };
    Ok(sqlx::query!(
        r#"SELECT id, person_id, op AS "op: Json<Op>", reason, state, version, decided_by,
                  decided_at AS "decided_at: jiff_sqlx::Timestamp", correction_id, rejection_reason,
                  first_day AS "first_day: jiff_sqlx::Date", last_day AS "last_day: jiff_sqlx::Date",
                  created_at AS "created_at: jiff_sqlx::Timestamp"
           FROM correction_requests
           WHERE ($1::uuid IS NULL OR id = $1)
             AND ($2::boolean IS NULL
                  OR (state <> 'submitted') > $2
                  OR ((state <> 'submitted') = $2 AND (created_at, id) < ($3, $4)))
           ORDER BY (state <> 'submitted'), created_at DESC, id DESC
           LIMIT $5"#,
        id as _,
        decided as _,
        at as _,
        after_id as _,
        limit,
    )
    .fetch_all(ex)
    .await?
    .into_iter()
    .map(|r| CorrectionRequest {
        id: r.id,
        person_id: PersonId(r.person_id),
        op: r.op.0,
        reason: r.reason,
        state: State::parse(&r.state),
        version: r.version,
        decided_by: r.decided_by.map(PersonId),
        decided_at: r.decided_at.map(|t| t.to_jiff()),
        correction_id: r.correction_id.map(CorrectionId),
        rejection_reason: r.rejection_reason,
        created_at: r.created_at.to_jiff(),
        days: Days {
            first: r.first_day.to_jiff(),
            last: r.last_day.to_jiff(),
        },
    })
    .collect())
}

pub async fn insert_request(ex: impl PgExecutor<'_>, r: &CorrectionRequest) -> sqlx::Result<bool> {
    let inserted = sqlx::query!(
        "INSERT INTO correction_requests (id, person_id, op, reason, first_day, last_day, state, version, created_at)
         VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) ON CONFLICT (id) DO NOTHING",
        r.id,
        r.person_id.0,
        Json(r.op) as _,
        r.reason,
        r.days.first.to_sqlx() as _,
        r.days.last.to_sqlx() as _,
        r.state.code(),
        r.version,
        r.created_at.to_sqlx() as _,
    )
    .execute(ex)
    .await?
    .rows_affected();
    Ok(inserted == 1)
}

pub struct Verdict<'a> {
    pub state: State,
    pub by: PersonId,
    pub at: Timestamp,
    pub correction: Option<CorrectionId>,
    pub rejection_reason: Option<&'a str>,
}

pub async fn decide(
    conn: &mut PgConnection,
    id: Uuid,
    version: i64,
    verdict: Verdict<'_>,
) -> sqlx::Result<bool> {
    let Verdict {
        state,
        by,
        at,
        correction,
        rejection_reason,
    } = verdict;
    let decided = sqlx::query_scalar!(
        "UPDATE correction_requests
         SET state = $3, version = version + 1, decided_by = $4, decided_at = $5, correction_id = $6,
             rejection_reason = $7
         WHERE id = $1 AND version = $2 AND state = 'submitted'
         RETURNING person_id",
        id,
        version,
        state.code(),
        by.0,
        at.to_sqlx() as _,
        correction.map(|c| c.0),
        rejection_reason,
    )
    .fetch_optional(&mut *conn)
    .await?;
    if let Some(person) = decided {
        crate::copies::persons_changed(conn, &[person], crate::copies::ChangeSource::Correction)
            .await?;
    }
    Ok(decided.is_some())
}
