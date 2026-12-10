use std::collections::{BTreeMap, BTreeSet, HashMap};
use std::sync::OnceLock;

use engine::{DateRange, EmploymentId, IssueKind, Measure, PersonId, Temporal};
use jiff::civil::Date;
use jiff::{Timestamp, ToSpan};
use jiff_sqlx::ToSqlx;
use prost::Message;
use serde::{Deserialize, Serialize};
use sqlx::types::Json;
use sqlx::{PgConnection, PgPool};
use utoipa::ToSchema;
use uuid::Uuid;

use crate::load::{LoadError, load};
use crate::proto::clockwise::worktime::v1::PeriodMeasures;

pub const PERMISSION_APPROVE: &str = "settlement.approve";
pub const PERMISSION_CLOSE: &str = "period.close";
pub const DEFAULT_DEADLINE_DAYS: i64 = 5;

static DEADLINE_DAYS: OnceLock<i64> = OnceLock::new();

pub fn set_deadline_days(days: i64) {
    let _ = DEADLINE_DAYS.set(days);
}

fn deadline_days() -> i64 {
    DEADLINE_DAYS
        .get()
        .copied()
        .unwrap_or(DEFAULT_DEADLINE_DAYS)
}

#[derive(Debug, thiserror::Error)]
pub enum Error {
    #[error(transparent)]
    Load(#[from] LoadError),
    #[error(transparent)]
    Db(#[from] sqlx::Error),
    #[error("invalid stored measures: {0}")]
    Data(String),
    #[error("closing request: {0}")]
    Closing(String),
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, ToSchema)]
#[serde(rename_all = "snake_case")]
pub enum SettlementState {
    Open,
    Accepted,
    AwaitingHr,
    Closed,
    ChangedAfterClose,
    Reopened,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Serialize, ToSchema)]
#[serde(rename_all = "snake_case")]
pub enum HrReason {
    Policy,
    VerificationRequest,
    ManagerFlag,
    DepartmentChange,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Serialize, ToSchema)]
#[serde(rename_all = "snake_case")]
pub enum Warning {
    OffPlanUnapproved,
    CompensatoryDaysDue,
    Rest,
    BreakOverrun,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub struct Blocking {
    pub code: String,
    pub issue: String,
    #[schema(value_type = String, format = Date)]
    pub date: Date,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub struct Diff {
    pub measure: String,
    pub before: i64,
    pub after: i64,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub struct Approval {
    pub id: Uuid,
    pub author: Uuid,
    #[schema(value_type = String, format = DateTime)]
    pub at: Timestamp,
    pub to_hr: bool,
    pub comment: Option<String>,
    pub expired: bool,
    #[schema(value_type = Option<String>, format = DateTime)]
    pub expired_at: Option<Timestamp>,
    pub diff: Vec<Diff>,
    pub measures: BTreeMap<String, i64>,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub struct PeriodView {
    pub employment_id: Uuid,
    pub person_id: Uuid,
    #[schema(value_type = String, format = Date)]
    pub period_start: Date,
    #[schema(value_type = String, format = Date)]
    pub period_end: Date,
    pub partial: bool,
    pub state: SettlementState,
    pub overdue: bool,
    pub measures: BTreeMap<String, i64>,
    pub blocking: Vec<Blocking>,
    pub warnings: Vec<Warning>,
    pub hr_required: Vec<HrReason>,
    pub last_approval: Option<Approval>,
}

fn refusal(kind: &IssueKind) -> &'static str {
    match kind {
        IssueKind::UncertainAttendanceEvent { .. } | IssueKind::UncertainSegment { .. } => {
            "uncertain_segments"
        }
        IssueKind::DstWorkingDay { .. } => "unaccepted_dst",
        IssueKind::NoPolicy => "missing_policy",
        _ => "pending_proposals",
    }
}

fn issue_code(kind: &IssueKind) -> String {
    serde_json::to_value(kind)
        .ok()
        .and_then(|v| v.get("code").and_then(|c| c.as_str()).map(str::to_owned))
        .unwrap_or_default()
}

pub fn measures_of(m: &engine::Measures) -> BTreeMap<String, i64> {
    m.0.iter()
        .map(|(k, v)| (k.code().to_owned(), v.0))
        .collect()
}

fn warnings_of(m: &engine::Measures) -> Vec<Warning> {
    let mut out = BTreeSet::new();
    let positive = |x: Measure| m.get(x).0 > 0;
    if positive(Measure::OffPlanUnapproved) {
        out.insert(Warning::OffPlanUnapproved);
    }
    if positive(Measure::CompensatoryDaysDue) {
        out.insert(Warning::CompensatoryDaysDue);
    }
    if positive(Measure::DailyRestViolation) || positive(Measure::WeeklyRestViolation) {
        out.insert(Warning::Rest);
    }
    if positive(Measure::BreakOverrun) {
        out.insert(Warning::BreakOverrun);
    }
    out.into_iter().collect()
}

pub fn encode(range: DateRange, partial: bool, measures: &BTreeMap<String, i64>) -> Vec<u8> {
    PeriodMeasures {
        start: Some(proto_date(range.start)),
        end: Some(proto_date(range.end)),
        partial,
        measures: measures.iter().map(|(k, v)| (k.clone(), *v)).collect(),
        values: Default::default(),
    }
    .encode_to_vec()
}

fn decode(raw: &[u8]) -> Result<BTreeMap<String, i64>, Error> {
    PeriodMeasures::decode(raw)
        .map(|p| p.measures.into_iter().collect())
        .map_err(|e| Error::Data(e.to_string()))
}

fn proto_date(d: Date) -> crate::proto::clockwise::common::v1::Date {
    crate::proto::clockwise::common::v1::Date {
        year: i32::from(d.year()),
        month: i32::from(d.month()),
        day: i32::from(d.day()),
    }
}

pub fn diff(before: &BTreeMap<String, i64>, after: &BTreeMap<String, i64>) -> Vec<Diff> {
    let keys: BTreeSet<&String> = before.keys().chain(after.keys()).collect();
    keys.into_iter()
        .filter_map(|k| {
            let (b, a) = (
                before.get(k).copied().unwrap_or(0),
                after.get(k).copied().unwrap_or(0),
            );
            (b != a).then(|| Diff {
                measure: k.clone(),
                before: b,
                after: a,
            })
        })
        .collect()
}

pub struct Evaluated {
    pub view: PeriodView,
    pub result: crate::proto::clockwise::worktime::v1::EmploymentResult,
    pub opening: i64,
    pub balance: i64,
    pub payout: i64,
}

pub async fn views(
    pool: &PgPool,
    items: &[(Uuid, Date)],
    today: Date,
) -> Result<Vec<PeriodView>, Error> {
    Ok(evaluate(pool, items, today, false)
        .await?
        .into_iter()
        .map(|e| e.view)
        .collect())
}

pub async fn evaluate(
    pool: &PgPool,
    items: &[(Uuid, Date)],
    today: Date,
    with_results: bool,
) -> Result<Vec<Evaluated>, Error> {
    let employment_ids: Vec<Uuid> = items.iter().map(|i| i.0).collect();
    let rows = sqlx::query!(
        r#"SELECT id, person_id, data AS "data: Json<crate::copies::EmploymentData>"
           FROM employments_copy WHERE id = ANY($1)"#,
        &employment_ids
    )
    .fetch_all(pool)
    .await?;
    let employments: HashMap<Uuid, (Uuid, Temporal<Uuid>)> = rows
        .into_iter()
        .map(|r| (r.id, (r.person_id, r.data.0.department)))
        .collect();
    let mut by_date: BTreeMap<Date, Vec<Uuid>> = BTreeMap::new();
    for (e, d) in items {
        if employments.contains_key(e) {
            by_date.entry(*d).or_default().push(*e);
        }
    }
    let mut out = Vec::new();
    for (date, wanted) in by_date {
        let persons: Vec<PersonId> = wanted
            .iter()
            .filter_map(|e| employments.get(e).map(|(p, _)| PersonId(*p)))
            .collect::<BTreeSet<_>>()
            .into_iter()
            .collect();
        let range = DateRange {
            start: date,
            end: date,
        };
        let wanted: BTreeSet<Uuid> = wanted.into_iter().collect();
        for loaded in load(pool, &persons, range).await? {
            let full = loaded
                .input
                .employments
                .iter()
                .flat_map(|e| engine::settlement_periods(e, range))
                .fold(range, |r, p| DateRange {
                    start: r.start.min(p.start),
                    end: r.end.max(p.end),
                });
            let calculation = loaded.calculate(full, None);
            let protos = if with_results {
                crate::reports::to_proto(loaded.person, &calculation)
            } else {
                Vec::new()
            };
            for p in &calculation.periods {
                if !wanted.contains(&p.employment.0)
                    || !(p.period.start <= date && date <= p.period.end)
                {
                    continue;
                }
                let blocking = calculation
                    .issues
                    .iter()
                    .filter(|i| {
                        i.blocks_closing
                            && p.period.start <= i.date
                            && i.date <= p.period.end
                            && i.employment.is_none_or(|e| e == p.employment)
                    })
                    .map(|i| Blocking {
                        code: refusal(&i.kind).to_owned(),
                        issue: issue_code(&i.kind),
                        date: i.date,
                    })
                    .collect();
                let mut hr = BTreeSet::new();
                let input = loaded
                    .input
                    .employments
                    .iter()
                    .find(|e| e.id == p.employment);
                if input
                    .and_then(|e| e.policy.at(p.period.end))
                    .is_some_and(|v| v.closing_requires_hr)
                {
                    hr.insert(HrReason::Policy);
                }
                if let Some((_, department)) = employments.get(&p.employment.0)
                    && department
                        .0
                        .iter()
                        .any(|v| p.period.start < v.from && v.from <= p.period.end)
                {
                    hr.insert(HrReason::DepartmentChange);
                }
                let view = PeriodView {
                    employment_id: p.employment.0,
                    person_id: loaded.person.0,
                    period_start: p.period.start,
                    period_end: p.period.end,
                    partial: p.partial,
                    state: SettlementState::Open,
                    overdue: false,
                    measures: measures_of(&p.measures),
                    blocking,
                    warnings: warnings_of(&p.measures),
                    hr_required: hr.into_iter().collect(),
                    last_approval: None,
                };
                let in_period = |d: Option<&crate::proto::clockwise::common::v1::Date>| {
                    d.and_then(civil)
                        .is_some_and(|d| p.period.start <= d && d <= p.period.end)
                };
                let result = protos
                    .iter()
                    .find(|r| r.employment_id == p.employment.0.to_string())
                    .map(
                        |r| crate::proto::clockwise::worktime::v1::EmploymentResult {
                            employment_id: r.employment_id.clone(),
                            person_id: r.person_id.clone(),
                            days: r
                                .days
                                .iter()
                                .filter(|d| in_period(d.date.as_ref()))
                                .cloned()
                                .collect(),
                            periods: r
                                .periods
                                .iter()
                                .filter(|x| {
                                    x.start.as_ref().and_then(civil) == Some(p.period.start)
                                })
                                .cloned()
                                .collect(),
                            issues: r
                                .issues
                                .iter()
                                .filter(|i| in_period(i.date.as_ref()))
                                .cloned()
                                .collect(),
                        },
                    )
                    .unwrap_or_default();
                let opening = calculation
                    .periods
                    .iter()
                    .filter(|x| x.employment == p.employment && x.period.end < p.period.start)
                    .max_by_key(|x| x.period.end)
                    .map_or_else(
                        || input.map_or(0, |e| e.time_bank_opening.0),
                        |x| {
                            x.measures.get(Measure::TimeBankBalance).0
                                - x.measures.get(Measure::TimeBankPayout).0
                        },
                    );
                out.push(Evaluated {
                    view,
                    result,
                    opening,
                    balance: p.measures.get(Measure::TimeBankBalance).0,
                    payout: p.measures.get(Measure::TimeBankPayout).0,
                });
            }
        }
    }
    let mut views: Vec<PeriodView> = out.iter().map(|e| e.view.clone()).collect();
    attach(pool, &mut views, today).await?;
    for (e, v) in out.iter_mut().zip(views) {
        e.view = v;
    }
    Ok(out)
}

fn civil(d: &crate::proto::clockwise::common::v1::Date) -> Option<Date> {
    Date::new(
        i16::try_from(d.year).ok()?,
        i8::try_from(d.month).ok()?,
        i8::try_from(d.day).ok()?,
    )
    .ok()
}

async fn attach(pool: &PgPool, views: &mut [PeriodView], today: Date) -> Result<(), Error> {
    let employments: Vec<Uuid> = views.iter().map(|v| v.employment_id).collect();
    let starts: Vec<jiff_sqlx::Date> = views.iter().map(|v| v.period_start.to_sqlx()).collect();
    let approvals = sqlx::query!(
        r#"SELECT DISTINCT ON (a.employment_id, a.period_start)
                  a.id, a.employment_id, a.period_start AS "period_start: jiff_sqlx::Date", a.author,
                  a.at AS "at: jiff_sqlx::Timestamp", a.measures, a.to_hr, a.comment, a.state,
                  a.expired_at AS "expired_at: jiff_sqlx::Timestamp", a.diff AS "diff: Json<Vec<Diff>>"
           FROM unnest($1::uuid[], $2::date[]) AS w(employment_id, period_start)
           JOIN settlement_approvals a ON a.employment_id = w.employment_id AND a.period_start = w.period_start
           ORDER BY a.employment_id, a.period_start, a.at DESC, a.id DESC"#,
        &employments,
        &starts as _,
    )
    .fetch_all(pool)
    .await?;
    let mut last: HashMap<(Uuid, Date), Approval> = HashMap::new();
    for a in approvals {
        last.insert(
            (a.employment_id, a.period_start.to_jiff()),
            Approval {
                id: a.id,
                author: a.author,
                at: a.at.to_jiff(),
                to_hr: a.to_hr,
                comment: a.comment,
                expired: a.state == "expired",
                expired_at: a.expired_at.map(|t| t.to_jiff()),
                diff: a.diff.map(|d| d.0).unwrap_or_default(),
                measures: decode(&a.measures)?,
            },
        );
    }
    let requested: BTreeSet<(Uuid, Date)> = sqlx::query!(
        r#"SELECT r.employment_id, r.period_start AS "period_start: jiff_sqlx::Date"
           FROM unnest($1::uuid[], $2::date[]) AS w(employment_id, period_start)
           JOIN verification_requests r ON r.employment_id = w.employment_id AND r.period_start = w.period_start
           WHERE r.resolved_at IS NULL"#,
        &employments,
        &starts as _,
    )
    .fetch_all(pool)
    .await?
    .into_iter()
    .map(|r| (r.employment_id, r.period_start.to_jiff()))
    .collect();
    let closed: HashMap<(Uuid, Date), String> = sqlx::query!(
        r#"SELECT c.employment_id, c.period_start AS "period_start: jiff_sqlx::Date", c.state
           FROM unnest($1::uuid[], $2::date[]) AS w(employment_id, period_start)
           JOIN closings c ON c.employment_id = w.employment_id AND c.period_start = w.period_start"#,
        &employments,
        &starts as _,
    )
    .fetch_all(pool)
    .await?
    .into_iter()
    .map(|r| ((r.employment_id, r.period_start.to_jiff()), r.state))
    .collect();
    let deadline = deadline_days();
    for v in views.iter_mut() {
        let key = (v.employment_id, v.period_start);
        let mut hr: BTreeSet<HrReason> = v.hr_required.iter().copied().collect();
        if requested.contains(&key) {
            hr.insert(HrReason::VerificationRequest);
        }
        v.last_approval = last.remove(&key);
        let active = v.last_approval.as_ref().filter(|a| !a.expired);
        if active.is_some_and(|a| a.to_hr) {
            hr.insert(HrReason::ManagerFlag);
        }
        v.hr_required = hr.into_iter().collect();
        v.state = match (closed.get(&key).map(String::as_str), active) {
            (Some("closed"), _) => SettlementState::Closed,
            (Some("changed_after_close"), _) => SettlementState::ChangedAfterClose,
            (_, Some(_)) if v.hr_required.is_empty() => SettlementState::Accepted,
            (_, Some(_)) => SettlementState::AwaitingHr,
            (Some(_), None) => SettlementState::Reopened,
            (None, None) => SettlementState::Open,
        };
        v.overdue = v.state == SettlementState::Open
            && v.period_end.saturating_add(deadline.days()) < today;
    }
    Ok(())
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub struct Outcome {
    pub employment_id: Uuid,
    #[schema(value_type = String, format = Date)]
    pub period_start: Date,
    pub approved: bool,
    pub code: Option<String>,
    pub blocking: Vec<Blocking>,
    pub closing_job: Option<Uuid>,
}

pub struct ApprovalRequest<'a> {
    pub actor: Uuid,
    pub items: &'a [(Uuid, Date)],
    pub to_hr: bool,
    pub comment: Option<&'a str>,
    pub accept_warnings: bool,
    pub today: Date,
}

pub async fn approve(pool: &PgPool, req: &ApprovalRequest<'_>) -> Result<Vec<Outcome>, Error> {
    let views = views(pool, req.items, req.today).await?;
    let persons: Vec<Uuid> = views.iter().map(|v| v.person_id).collect();
    let model = crate::access::model(pool, req.actor, &persons).await?;
    let single = req.items.len() == 1;
    let mut out = Vec::new();
    for &(employment, start) in req.items {
        let refuse = |code: &str, blocking: Vec<Blocking>| Outcome {
            employment_id: employment,
            period_start: start,
            approved: false,
            code: Some(code.to_owned()),
            blocking,
            closing_job: None,
        };
        let Some(v) = views
            .iter()
            .find(|v| v.employment_id == employment && v.period_start == start)
        else {
            out.push(refuse("unknown_period", Vec::new()));
            continue;
        };
        let allowed = [PERMISSION_APPROVE, PERMISSION_CLOSE]
            .iter()
            .any(|p| model.covers_day(req.actor, p, employment, v.period_end));
        let outcome = if v.person_id == req.actor {
            refuse("own_settlement", Vec::new())
        } else if !allowed {
            refuse("forbidden", Vec::new())
        } else if v.period_end >= req.today {
            refuse("period_not_ended", Vec::new())
        } else if matches!(
            v.state,
            SettlementState::Closed | SettlementState::ChangedAfterClose
        ) {
            refuse("already_closed", Vec::new())
        } else if let Some(first) = v.blocking.first() {
            refuse(&first.code, v.blocking.clone())
        } else if !v.warnings.is_empty() && !(single && req.accept_warnings) {
            refuse("warnings_not_accepted", Vec::new())
        } else if v.last_approval.as_ref().is_some_and(|a| !a.expired) {
            refuse("already_accepted", Vec::new())
        } else {
            let mut tx = pool.begin().await?;
            insert(&mut tx, req, v).await?;
            crate::copies::notify_persons(&mut *tx, &[v.person_id]).await?;
            tx.commit().await?;
            let closing_job = if v.hr_required.is_empty() && !req.to_hr {
                Some(
                    crate::closings::request(pool, req.actor, &[employment], start, true)
                        .await
                        .map_err(|e| Error::Closing(e.to_string()))?,
                )
            } else {
                None
            };
            Outcome {
                employment_id: employment,
                period_start: start,
                approved: true,
                code: None,
                blocking: Vec::new(),
                closing_job,
            }
        };
        out.push(outcome);
    }
    Ok(out)
}

async fn insert(
    conn: &mut PgConnection,
    req: &ApprovalRequest<'_>,
    v: &PeriodView,
) -> sqlx::Result<()> {
    let range = DateRange {
        start: v.period_start,
        end: v.period_end,
    };
    sqlx::query!(
        "INSERT INTO settlement_approvals
           (id, employment_id, person_id, period_start, period_end, author, measures, to_hr, comment, state)
         VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, 'active')
         ON CONFLICT (employment_id, period_start) WHERE state = 'active' DO NOTHING",
        Uuid::now_v7(),
        v.employment_id,
        v.person_id,
        v.period_start.to_sqlx() as _,
        v.period_end.to_sqlx() as _,
        req.actor,
        encode(range, v.partial, &v.measures),
        req.to_hr,
        req.comment,
    )
    .execute(conn)
    .await?;
    Ok(())
}

pub async fn request_verification(
    pool: &PgPool,
    actor: Uuid,
    employment: Uuid,
    start: Date,
    comment: &str,
    today: Date,
) -> Result<Option<&'static str>, Error> {
    let views = views(pool, &[(employment, start)], today).await?;
    let Some(v) = views.iter().find(|v| v.period_start == start) else {
        return Ok(Some("unknown_period"));
    };
    let model = crate::access::model(pool, actor, &[v.person_id]).await?;
    if v.person_id == actor {
        return Ok(Some("own_settlement"));
    }
    if !model.covers_day(actor, PERMISSION_CLOSE, employment, v.period_end) {
        return Ok(Some("forbidden"));
    }
    let mut tx = pool.begin().await?;
    sqlx::query!(
        "INSERT INTO verification_requests (id, employment_id, person_id, period_start, author, comment)
         VALUES ($1, $2, $3, $4, $5, $6)",
        Uuid::now_v7(),
        employment,
        v.person_id,
        start.to_sqlx() as _,
        actor,
        comment,
    )
    .execute(&mut *tx)
    .await?;
    crate::copies::notify_persons(&mut *tx, &[v.person_id]).await?;
    tx.commit().await?;
    Ok(None)
}

pub async fn expire_changed(
    conn: &mut PgConnection,
    periods: &[(EmploymentId, DateRange, BTreeMap<String, i64>)],
) -> Result<Vec<Uuid>, Error> {
    let employments: Vec<Uuid> = periods.iter().map(|p| p.0.0).collect();
    let active = sqlx::query!(
        r#"SELECT id, employment_id, person_id, period_start AS "period_start: jiff_sqlx::Date", measures
           FROM settlement_approvals WHERE state = 'active' AND employment_id = ANY($1)"#,
        &employments
    )
    .fetch_all(&mut *conn)
    .await?;
    let current: HashMap<(Uuid, Date), &BTreeMap<String, i64>> = periods
        .iter()
        .map(|(e, r, m)| ((e.0, r.start), m))
        .collect();
    let mut persons = Vec::new();
    for a in active {
        let Some(now) = current.get(&(a.employment_id, a.period_start.to_jiff())) else {
            continue;
        };
        let changes = diff(&decode(&a.measures)?, now);
        if changes.is_empty() {
            continue;
        }
        sqlx::query!(
            "UPDATE settlement_approvals SET state = 'expired', expired_at = now(), diff = $2 WHERE id = $1",
            a.id,
            Json(&changes) as _,
        )
        .execute(&mut *conn)
        .await?;
        persons.push(a.person_id);
    }
    Ok(persons)
}

pub async fn history(
    pool: &PgPool,
    employment: Uuid,
    start: Date,
) -> Result<(Vec<Approval>, Vec<VerificationRequest>), Error> {
    let approvals = sqlx::query!(
        r#"SELECT id, author, at AS "at: jiff_sqlx::Timestamp", measures, to_hr, comment, state,
                  expired_at AS "expired_at: jiff_sqlx::Timestamp", diff AS "diff: Json<Vec<Diff>>"
           FROM settlement_approvals WHERE employment_id = $1 AND period_start = $2 ORDER BY at, id"#,
        employment,
        start.to_sqlx() as _,
    )
    .fetch_all(pool)
    .await?
    .into_iter()
    .map(|a| {
        Ok(Approval {
            id: a.id,
            author: a.author,
            at: a.at.to_jiff(),
            to_hr: a.to_hr,
            comment: a.comment,
            expired: a.state == "expired",
            expired_at: a.expired_at.map(|t| t.to_jiff()),
            diff: a.diff.map(|d| d.0).unwrap_or_default(),
            measures: decode(&a.measures)?,
        })
    })
    .collect::<Result<Vec<_>, Error>>()?;
    let requests = sqlx::query!(
        r#"SELECT id, author, at AS "at: jiff_sqlx::Timestamp", comment,
                  resolved_at AS "resolved_at: jiff_sqlx::Timestamp"
           FROM verification_requests WHERE employment_id = $1 AND period_start = $2 ORDER BY at, id"#,
        employment,
        start.to_sqlx() as _,
    )
    .fetch_all(pool)
    .await?
    .into_iter()
    .map(|r| VerificationRequest {
        id: r.id,
        author: r.author,
        at: r.at.to_jiff(),
        comment: r.comment,
        resolved_at: r.resolved_at.map(|t| t.to_jiff()),
    })
    .collect();
    Ok((approvals, requests))
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub struct VerificationRequest {
    pub id: Uuid,
    pub author: Uuid,
    #[schema(value_type = String, format = DateTime)]
    pub at: Timestamp,
    pub comment: String,
    #[schema(value_type = Option<String>, format = DateTime)]
    pub resolved_at: Option<Timestamp>,
}
