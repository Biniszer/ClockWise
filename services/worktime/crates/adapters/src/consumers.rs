use std::collections::HashMap;
use std::hash::Hash;

use engine::{EmploymentId, Fte, FullTimeNorm, Minutes, PersonId, Temporal, Validity};
use infra::events::{Consumer, Error, Handler, Received};
use infra::health::Check;
use jiff::ToSpan;
use jiff::civil;
use jiff_sqlx::ToSqlx;
use prost::Message;
use sqlx::{PgConnection, PgPool};
use uuid::Uuid;

use crate::copies::{
    self, CopyTable, Department, DepartmentData, Employment, EmploymentData, Versioned,
    upsert_departments, upsert_employments, upsert_persons,
};
use crate::proto::clockwise::attendance::v1 as att;
use crate::proto::clockwise::common::v1 as common;
use crate::proto::clockwise::organization::v1 as org;

pub const PERSONS: &str = "organization.persons";
pub const EMPLOYMENTS: &str = "organization.employments";
pub const DEPARTMENTS: &str = "organization.departments";
pub const HOLIDAYS: &str = "organization.holidays";
pub const IDENTITIES: &str = "organization.identities";

pub struct Persons;
pub struct Employments;
pub struct Departments;
pub struct Holidays;
pub struct Identities;

fn last_per_key(batch: &[Received]) -> HashMap<&[u8], Option<&[u8]>> {
    batch
        .iter()
        .map(|r| (r.key.as_slice(), r.payload.as_deref()))
        .collect()
}

fn deleted(batch: &[Received]) -> Result<Vec<Uuid>, Error> {
    last_per_key(batch)
        .into_iter()
        .filter(|(_, payload)| payload.is_none())
        .map(|(key, _)| uuid(std::str::from_utf8(key)?))
        .collect()
}

fn decoded<M: Message + Default>(batch: &[Received]) -> Result<Vec<M>, Error> {
    let last = last_per_key(batch);
    batch
        .iter()
        .filter(|r| last.get(r.key.as_slice()).is_some_and(Option::is_some))
        .filter_map(|r| r.payload.as_deref())
        .map(|p| M::decode(p).map_err(Error::from))
        .collect()
}

fn newest<K: Hash + Eq, T>(rows: Vec<(K, Versioned<T>)>) -> Vec<Versioned<T>> {
    let mut by_key: HashMap<K, Versioned<T>> = HashMap::with_capacity(rows.len());
    for (key, row) in rows {
        match by_key.get(&key) {
            Some(seen) if seen.version >= row.version => {}
            _ => {
                by_key.insert(key, row);
            }
        }
    }
    by_key.into_values().collect()
}

fn uuid(s: &str) -> Result<Uuid, Error> {
    Uuid::parse_str(s).map_err(|e| format!("invalid id {s:?}: {e}").into())
}

fn date(d: Option<&common::Date>) -> Result<civil::Date, Error> {
    let d = d.ok_or("missing date")?;
    Ok(civil::Date::new(
        i16::try_from(d.year)?,
        i8::try_from(d.month)?,
        i8::try_from(d.day)?,
    )?)
}

fn temporal<T>(
    entries: Vec<(civil::Date, T)>,
    end: Option<civil::Date>,
) -> Result<Temporal<T>, Error> {
    let mut out = Vec::with_capacity(entries.len());
    let mut entries = entries.into_iter().peekable();
    while let Some((from, value)) = entries.next() {
        let until = match entries.peek() {
            Some((next, _)) => Some(next.checked_sub(1.day())?),
            None => end,
        };
        out.push(Validity { from, until, value });
    }
    Ok(Temporal(out))
}

fn minutes(m: i32) -> Minutes {
    Minutes(i64::from(m))
}

fn employment(e: org::Employment) -> Result<(Uuid, Versioned<Employment>), Error> {
    let id = uuid(&e.id)?;
    let end = e.end_date.as_ref().map(|d| date(Some(d))).transpose()?;
    let department = e
        .department
        .iter()
        .map(|d| Ok((date(d.from.as_ref())?, uuid(&d.department_id)?)))
        .collect::<Result<_, Error>>()?;
    let fte = e
        .fte
        .iter()
        .map(|f| {
            let fraction = f.fte.as_ref().ok_or("missing fte")?;
            let fte = Fte::new(
                u32::try_from(fraction.numerator)?,
                u32::try_from(fraction.denominator)?,
            )
            .ok_or("fte outside 0 < n <= d")?;
            Ok((date(f.from.as_ref())?, fte))
        })
        .collect::<Result<_, Error>>()?;
    let full_time_norm = e
        .full_time_norm
        .iter()
        .map(|n| {
            let norm = FullTimeNorm {
                daily: minutes(n.daily_minutes),
                weekly: minutes(n.weekly_minutes),
            };
            Ok((date(n.from.as_ref())?, norm))
        })
        .collect::<Result<_, Error>>()?;
    let threshold = e
        .additional_hours_threshold
        .iter()
        .map(|t| Ok((date(t.from.as_ref())?, t.minutes.map(minutes))))
        .collect::<Result<_, Error>>()?;
    let value = Employment {
        id: EmploymentId(id),
        person: PersonId(uuid(&e.person_id)?),
        data: EmploymentData {
            department: temporal(department, end)?,
            fte: temporal(fte, end)?,
            full_time_norm: temporal(full_time_norm, end)?,
            additional_hours_threshold: temporal(threshold, end)?,
        },
    };
    Ok((
        id,
        Versioned {
            version: e.version,
            value,
        },
    ))
}

fn department(d: org::Department) -> Result<(Uuid, Versioned<Department>), Error> {
    let id = uuid(&d.id)?;
    let parent = d
        .parent
        .iter()
        .map(|p| {
            Ok((
                date(p.from.as_ref())?,
                p.parent_id.as_deref().map(uuid).transpose()?,
            ))
        })
        .collect::<Result<_, Error>>()?;
    let time_zone = d
        .time_zone
        .iter()
        .map(|t| Ok((date(t.from.as_ref())?, t.time_zone.clone())))
        .collect::<Result<_, Error>>()?;
    let value = Department {
        id,
        data: DepartmentData {
            parent: temporal(parent, None)?,
            time_zone: temporal(time_zone, None)?,
        },
    };
    Ok((
        id,
        Versioned {
            version: d.version,
            value,
        },
    ))
}

impl Handler for Persons {
    fn copy_keys(&self) -> Option<&'static str> {
        Some("SELECT id::text FROM persons_copy")
    }

    async fn handle(&self, conn: &mut PgConnection, batch: &[Received]) -> Result<(), Error> {
        let rows = decoded::<org::Person>(batch)?
            .into_iter()
            .map(|p| {
                let id = uuid(&p.id)?;
                Ok((
                    id,
                    Versioned {
                        version: p.version,
                        value: PersonId(id),
                    },
                ))
            })
            .collect::<Result<Vec<_>, Error>>()?;
        upsert_persons(&mut *conn, &newest(rows)).await?;
        copies::forget_persons(conn, &deleted(batch)?).await?;
        Ok(())
    }
}

impl Handler for Employments {
    fn copy_keys(&self) -> Option<&'static str> {
        Some("SELECT id::text FROM employments_copy")
    }

    async fn live(&self, conn: &mut PgConnection, batch: &[Received]) -> Result<(), Error> {
        let persons = decoded::<org::Employment>(batch)?
            .iter()
            .map(|e| uuid(&e.person_id))
            .collect::<Result<Vec<_>, Error>>()?;
        copies::notify_person_changed(conn, &persons).await?;
        Ok(())
    }

    async fn handle(&self, conn: &mut PgConnection, batch: &[Received]) -> Result<(), Error> {
        let rows = decoded::<org::Employment>(batch)?
            .into_iter()
            .map(employment)
            .collect::<Result<Vec<_>, Error>>()?;
        upsert_employments(&mut *conn, &newest(rows)).await?;
        copies::delete_copies(conn, CopyTable::Employments, &deleted(batch)?).await?;
        Ok(())
    }
}

impl Handler for Departments {
    async fn handle(&self, conn: &mut PgConnection, batch: &[Received]) -> Result<(), Error> {
        let rows = decoded::<org::Department>(batch)?
            .into_iter()
            .map(department)
            .collect::<Result<Vec<_>, Error>>()?;
        upsert_departments(conn, &newest(rows)).await?;
        Ok(())
    }
}

impl Handler for Holidays {
    async fn handle(&self, conn: &mut PgConnection, batch: &[Received]) -> Result<(), Error> {
        let years = decoded::<org::Holidays>(batch)?
            .into_iter()
            .map(|h| {
                let dates = h
                    .days
                    .iter()
                    .map(|d| date(d.date.as_ref()))
                    .collect::<Result<Vec<_>, Error>>()?;
                Ok((
                    h.year,
                    Versioned {
                        version: h.version,
                        value: dates,
                    },
                ))
            })
            .collect::<Result<Vec<_>, Error>>()?;
        let mut by_year: HashMap<i32, Versioned<Vec<civil::Date>>> = HashMap::new();
        for (year, row) in years {
            match by_year.get(&year) {
                Some(seen) if seen.version >= row.version => {}
                _ => {
                    by_year.insert(year, row);
                }
            }
        }
        for (year, dates) in by_year {
            replace_year(conn, year, dates).await?;
        }
        Ok(())
    }
}

async fn replace_year(
    conn: &mut PgConnection,
    year: i32,
    dates: Versioned<Vec<civil::Date>>,
) -> Result<(), Error> {
    let start = civil::Date::new(i16::try_from(year)?, 1, 1)?;
    let next = start.checked_add(1.year())?;
    let current = sqlx::query_scalar!(
        "SELECT max(version) FROM holidays_copy WHERE date >= $1 AND date < $2",
        start.to_sqlx() as _,
        next.to_sqlx() as _,
    )
    .fetch_one(&mut *conn)
    .await?;
    if current.is_some_and(|v| v >= dates.version) {
        return Ok(());
    }
    sqlx::query!(
        "DELETE FROM holidays_copy WHERE date >= $1 AND date < $2",
        start.to_sqlx() as _,
        next.to_sqlx() as _,
    )
    .execute(&mut *conn)
    .await?;
    let rows: Vec<_> = dates
        .value
        .into_iter()
        .map(|d| Versioned {
            version: dates.version,
            value: d,
        })
        .collect();
    copies::upsert_holidays(&mut *conn, &rows).await?;
    Ok(())
}

fn spawn<H: Handler + 'static>(
    consumer: Consumer<H>,
    mut stop: tokio::sync::watch::Receiver<bool>,
    checks: &mut Vec<Check>,
) -> tokio::task::JoinHandle<()> {
    checks.push(consumer.readiness());
    tokio::spawn(async move {
        consumer
            .run(async move {
                let _ = stop.wait_for(|stopped| *stopped).await;
            })
            .await;
    })
}

pub fn start(
    pool: &PgPool,
    brokers: &str,
    stop: &tokio::sync::watch::Receiver<bool>,
) -> (Vec<Check>, Vec<tokio::task::JoinHandle<()>>) {
    let mut checks = Vec::new();
    let tasks = vec![
        spawn(
            Consumer::new(pool.clone(), brokers, PERSONS, Persons),
            stop.clone(),
            &mut checks,
        ),
        spawn(
            Consumer::new(pool.clone(), brokers, EMPLOYMENTS, Employments),
            stop.clone(),
            &mut checks,
        ),
        spawn(
            Consumer::new(pool.clone(), brokers, DEPARTMENTS, Departments),
            stop.clone(),
            &mut checks,
        ),
        spawn(
            Consumer::new(pool.clone(), brokers, HOLIDAYS, Holidays),
            stop.clone(),
            &mut checks,
        ),
        spawn(
            Consumer::new(pool.clone(), brokers, IDENTITIES, Identities),
            stop.clone(),
            &mut checks,
        ),
        spawn(
            Consumer::new(pool.clone(), brokers, ROLES, Roles),
            stop.clone(),
            &mut checks,
        ),
        spawn(
            Consumer::new(pool.clone(), brokers, ROLE_ASSIGNMENTS, RoleAssignments),
            stop.clone(),
            &mut checks,
        ),
        spawn(
            Consumer::new(pool.clone(), brokers, ATTENDANCE_EVENTS, AttendanceEvents),
            stop.clone(),
            &mut checks,
        ),
    ];
    (checks, tasks)
}

impl Handler for Identities {
    fn copy_keys(&self) -> Option<&'static str> {
        Some("SELECT person_id::text FROM identities_copy")
    }

    async fn handle(&self, conn: &mut PgConnection, batch: &[Received]) -> Result<(), Error> {
        let rows = decoded::<org::Identities>(batch)?
            .into_iter()
            .map(|i| {
                let id = uuid(&i.person_id)?;
                let value = copies::Identities {
                    person: PersonId(id),
                    subjects: i.subjects,
                };
                Ok((
                    id,
                    Versioned {
                        version: i.version,
                        value,
                    },
                ))
            })
            .collect::<Result<Vec<_>, Error>>()?;
        copies::upsert_identities(conn, &newest(rows)).await?;
        copies::delete_copies(conn, CopyTable::Identities, &deleted(batch)?).await?;
        Ok(())
    }
}

pub const ROLES: &str = "organization.roles";
pub const ROLE_ASSIGNMENTS: &str = "organization.role-assignments";

pub struct Roles;
pub struct RoleAssignments;

impl Handler for Roles {
    fn copy_keys(&self) -> Option<&'static str> {
        Some("SELECT id::text FROM roles_copy")
    }

    async fn handle(&self, conn: &mut PgConnection, batch: &[Received]) -> Result<(), Error> {
        let rows = decoded::<org::Role>(batch)?
            .into_iter()
            .map(|r| {
                let id = uuid(&r.id)?;
                let value = copies::Role {
                    id,
                    permissions: r.permissions,
                };
                Ok((
                    id,
                    Versioned {
                        version: r.version,
                        value,
                    },
                ))
            })
            .collect::<Result<Vec<_>, Error>>()?;
        copies::upsert_roles(conn, &newest(rows)).await?;
        copies::delete_copies(conn, CopyTable::Roles, &deleted(batch)?).await?;
        Ok(())
    }
}

fn scope(s: Option<org::Scope>) -> Result<infra::scope::Scope, Error> {
    use org::scope::Kind;
    match s.and_then(|s| s.kind).ok_or("missing scope")? {
        Kind::Self_(_) => Ok(infra::scope::Scope::Own),
        Kind::Organization(_) => Ok(infra::scope::Scope::Organization),
        Kind::Departments(d) => Ok(infra::scope::Scope::Departments {
            departments: d
                .entries
                .iter()
                .map(|e| {
                    Ok(infra::scope::DepartmentScope {
                        department: uuid(&e.department_id)?,
                        include_subtree: e.include_subtree,
                    })
                })
                .collect::<Result<_, Error>>()?,
        }),
    }
}

impl Handler for RoleAssignments {
    fn copy_keys(&self) -> Option<&'static str> {
        Some("SELECT id::text FROM role_assignments_copy")
    }

    async fn handle(&self, conn: &mut PgConnection, batch: &[Received]) -> Result<(), Error> {
        let rows = decoded::<org::RoleAssignment>(batch)?
            .into_iter()
            .map(|a| {
                let id = uuid(&a.id)?;
                let value = copies::RoleAssignment {
                    id,
                    employment: uuid(&a.employment_id)?,
                    role: uuid(&a.role_id)?,
                    scope: scope(a.scope)?,
                };
                Ok((
                    id,
                    Versioned {
                        version: a.version,
                        value,
                    },
                ))
            })
            .collect::<Result<Vec<_>, Error>>()?;
        copies::upsert_role_assignments(conn, &newest(rows)).await?;
        copies::delete_copies(conn, CopyTable::RoleAssignments, &deleted(batch)?).await?;
        Ok(())
    }
}

pub const ATTENDANCE_EVENTS: &str = "attendance.events";

pub const CONSUMED: [&str; 8] = [
    PERSONS,
    EMPLOYMENTS,
    DEPARTMENTS,
    HOLIDAYS,
    IDENTITIES,
    ROLES,
    ROLE_ASSIGNMENTS,
    ATTENDANCE_EVENTS,
];

pub struct AttendanceEvents;

type EventRow = (Uuid, Versioned<(PersonId, engine::AttendanceEvent)>);

fn attendance_event(e: &att::AttendanceEvent) -> Result<EventRow, Error> {
    use att::{AttendanceEventKind as K, AttendanceFlag as F};
    let id = uuid(&e.id)?;
    let at = e.at.as_ref().ok_or("missing at")?;
    let kind = match e.kind() {
        K::Unspecified => {
            return Err(format!("attendance event {id}: unknown kind {}", e.kind).into());
        }
        K::In => engine::AttendanceEventKind::In,
        K::Out => engine::AttendanceEventKind::Out,
        K::PrivateOut => engine::AttendanceEventKind::PrivateOut,
        K::PrivateReturn => engine::AttendanceEventKind::PrivateReturn,
        K::BusinessOut => engine::AttendanceEventKind::BusinessOut,
        K::BusinessReturn => engine::AttendanceEventKind::BusinessReturn,
        K::BreakStart => engine::AttendanceEventKind::BreakStart,
        K::BreakEnd => engine::AttendanceEventKind::BreakEnd,
    };
    let uncertain = e
        .flags()
        .any(|f| matches!(f, F::UncertainTime | F::BadgeRevoked | F::UnknownBadge));
    let value = engine::AttendanceEvent {
        id: engine::AttendanceEventId(id),
        at: jiff::Timestamp::new(at.seconds, at.nanos)?,
        kind,
        uncertain,
        remote: e.remote,
    };
    Ok((
        id,
        Versioned {
            version: e.version,
            value: (PersonId(uuid(&e.person_id)?), value),
        },
    ))
}

impl Handler for AttendanceEvents {
    fn copy_keys(&self) -> Option<&'static str> {
        Some("SELECT id::text FROM attendance_events_copy")
    }

    async fn live(&self, conn: &mut PgConnection, batch: &[Received]) -> Result<(), Error> {
        let persons = decoded::<att::AttendanceEvent>(batch)?
            .iter()
            .map(|e| uuid(&e.person_id))
            .collect::<Result<Vec<_>, Error>>()?;
        copies::notify_person_changed(conn, &persons).await?;
        Ok(())
    }

    async fn handle(&self, conn: &mut PgConnection, batch: &[Received]) -> Result<(), Error> {
        let rows = decoded::<att::AttendanceEvent>(batch)?
            .iter()
            .map(attendance_event)
            .collect::<Result<Vec<_>, Error>>()?;
        copies::upsert_attendance_events(&mut *conn, &newest(rows)).await?;
        copies::delete_copies(conn, CopyTable::AttendanceEvents, &deleted(batch)?).await?;
        Ok(())
    }
}
