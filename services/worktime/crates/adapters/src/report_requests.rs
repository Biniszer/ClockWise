use std::collections::HashMap;
use std::io::Read;

use engine::{DateRange, PersonId};
use infra::events::{Error, Event, Handler, Received};
use jiff::civil;
use object_store::ObjectStoreExt;
use object_store::aws::AmazonS3;
use object_store::path::Path;
use prost::Message;
use sqlx::{PgConnection, PgPool};
use uuid::Uuid;

use crate::proto::clockwise::common::v1::Date;
use crate::proto::clockwise::reports::v1::{
    Column, Expression, Level, Operator, ReportItem, ReportRequest, column, expression,
};
use crate::proto::clockwise::worktime::v1::{EmploymentResult, ReportOutcome, ReportState};
use crate::reports::{JOBS_CHANNEL, ReportError};

pub const TOPIC_REQUESTS: &str = "reports.report-requests";
pub const TOPIC_RESULTS: &str = "worktime.report-results";
const EVENT_TYPE: &str = "clockwise.worktime.report-outcome.v1";
const SOURCE: &str = "worktime";

pub struct Requests;

impl Handler for Requests {
    async fn handle(&self, conn: &mut PgConnection, batch: &[Received]) -> Result<(), Error> {
        accept(conn, batch.iter().filter_map(|r| r.payload.as_deref())).await
    }
}

pub async fn accept<'a>(
    conn: &mut PgConnection,
    payloads: impl Iterator<Item = &'a [u8]>,
) -> Result<(), Error> {
    let mut added = false;
    for payload in payloads {
        let request = ReportRequest::decode(payload)?;
        let id = Uuid::parse_str(&request.id)
            .map_err(|e| format!("invalid report id {:?}: {e}", request.id))?;
        let inserted = sqlx::query(
            "INSERT INTO report_jobs (id, persons, range, request) VALUES ($1, '{}', 'empty', $2)
             ON CONFLICT (id) DO NOTHING",
        )
        .bind(id)
        .bind(payload)
        .execute(&mut *conn)
        .await?
        .rows_affected();
        added |= inserted == 1;
    }
    if added {
        sqlx::query("SELECT pg_notify($1, '')")
            .bind(JOBS_CHANNEL)
            .execute(&mut *conn)
            .await?;
    }
    Ok(())
}

#[derive(Debug, Clone)]
pub struct Shape {
    allowed: HashMap<String, Vec<DateRange>>,
    columns: Vec<Column>,
    level: Level,
    today: civil::Date,
}

pub struct Prepared {
    pub persons: Vec<PersonId>,
    pub range: DateRange,
    pub shape: Shape,
}

fn civil_date(d: Option<&Date>) -> Option<civil::Date> {
    let d = d?;
    civil::Date::new(
        i16::try_from(d.year).ok()?,
        i8::try_from(d.month).ok()?,
        i8::try_from(d.day).ok()?,
    )
    .ok()
}

fn invalid(what: impl std::fmt::Display) -> ReportError {
    ReportError::Request(what.to_string())
}

pub async fn prepare(
    pool: &PgPool,
    store: &AmazonS3,
    request: &ReportRequest,
    today: civil::Date,
) -> Result<Prepared, ReportError> {
    let level = match Level::try_from(request.level) {
        Ok(Level::Day) => Level::Day,
        Ok(Level::Period) => Level::Period,
        _ => return Err(invalid(format!("level {}", request.level))),
    };
    let compressed = store
        .get(&Path::from(request.items_path.as_str()))
        .await?
        .bytes()
        .await?;
    let mut raw = Vec::new();
    zstd::Decoder::new(compressed.as_ref())?.read_to_end(&mut raw)?;
    let mut buf = raw.as_slice();
    let mut allowed: HashMap<String, Vec<DateRange>> = HashMap::new();
    let mut order: Vec<String> = Vec::new();
    while !buf.is_empty() {
        let item = ReportItem::decode_length_delimited(&mut buf).map_err(invalid)?;
        let (Some(start), Some(end)) =
            (civil_date(item.from.as_ref()), civil_date(item.to.as_ref()))
        else {
            return Err(invalid(format!(
                "item {} without dates",
                item.employment_id
            )));
        };
        if !allowed.contains_key(&item.employment_id) {
            order.push(item.employment_id.clone());
        }
        allowed
            .entry(item.employment_id)
            .or_default()
            .push(DateRange { start, end });
    }
    let employments = order
        .iter()
        .map(|k| Uuid::parse_str(k).map_err(invalid))
        .collect::<Result<Vec<_>, _>>()?;
    let owners: HashMap<Uuid, Uuid> = sqlx::query!(
        "SELECT id, person_id FROM employments_copy WHERE id = ANY($1)",
        &employments
    )
    .fetch_all(pool)
    .await?
    .into_iter()
    .map(|r| (r.id, r.person_id))
    .collect();
    let mut seen = std::collections::HashSet::new();
    let persons: Vec<Uuid> = employments
        .iter()
        .filter_map(|e| owners.get(e).copied())
        .filter(|p| seen.insert(*p))
        .collect();
    let ranges = allowed.values().flatten();
    let range = DateRange {
        start: ranges.clone().map(|r| r.start).min().unwrap_or(today),
        end: ranges.map(|r| r.end).max().unwrap_or(today),
    };
    Ok(Prepared {
        persons: persons.into_iter().map(PersonId).collect(),
        range,
        shape: Shape {
            allowed,
            columns: request.columns.clone(),
            level,
            today,
        },
    })
}

impl Shape {
    pub fn apply(&self, r: &mut EmploymentResult) -> u64 {
        let ranges = self
            .allowed
            .get(&r.employment_id)
            .map_or(&[][..], Vec::as_slice);
        let inside = |d: Option<civil::Date>| {
            d.is_some_and(|d| ranges.iter().any(|x| x.start <= d && d <= x.end))
        };
        match self.level {
            Level::Period => r.days.clear(),
            _ => r.periods.clear(),
        }
        r.days.retain(|d| inside(civil_date(d.date.as_ref())));
        r.periods
            .retain(|p| inside(civil_date(p.end.as_ref()).map(|e| e.min(self.today))));
        r.issues.retain(|i| inside(civil_date(i.date.as_ref())));
        for d in &mut r.days {
            (d.measures, d.values) = self.project(&d.measures);
        }
        for p in &mut r.periods {
            (p.measures, p.values) = self.project(&p.measures);
        }
        u64::try_from(r.days.len() + r.periods.len()).unwrap_or(u64::MAX)
    }

    fn project(&self, m: &HashMap<String, i64>) -> (HashMap<String, i64>, HashMap<String, f64>) {
        let mut measures = HashMap::new();
        let mut values = HashMap::new();
        for c in &self.columns {
            match &c.kind {
                Some(column::Kind::Measure(code)) => {
                    if let Some(v) = m.get(code) {
                        measures.insert(code.clone(), *v);
                    }
                }
                Some(column::Kind::Expression(e)) => {
                    if let Some(v) = eval(e, m) {
                        values.insert(c.id.clone(), v);
                    }
                }
                None => {}
            }
        }
        (measures, values)
    }
}

#[allow(clippy::cast_precision_loss, reason = "minutes stay far below 2^53")]
pub fn eval(e: &Expression, m: &HashMap<String, i64>) -> Option<f64> {
    match e.kind.as_ref()? {
        expression::Kind::Measure(code) => Some(m.get(code).copied().unwrap_or(0) as f64),
        expression::Kind::Constant(c) => Some(*c),
        expression::Kind::Binary(b) => {
            let left = eval(b.left.as_ref()?, m)?;
            let right = eval(b.right.as_ref()?, m)?;
            match Operator::try_from(b.operator).ok()? {
                Operator::Add => Some(left + right),
                Operator::Subtract => Some(left - right),
                Operator::Multiply => Some(left * right),
                Operator::Divide => (right != 0.0).then(|| left / right),
                Operator::Unspecified => None,
            }
        }
    }
}

pub fn outcome(job: Uuid, state: ReportState, path: &str, rows: i64, error: &str) -> Event {
    Event {
        topic: TOPIC_RESULTS.to_owned(),
        event_type: EVENT_TYPE.to_owned(),
        source: SOURCE.to_owned(),
        key: job.to_string().into_bytes(),
        id: Uuid::now_v7(),
        payload: Some(
            ReportOutcome {
                id: job.to_string(),
                state: state.into(),
                path: path.to_owned(),
                rows,
                error: error.to_owned(),
            }
            .encode_to_vec(),
        ),
    }
}
