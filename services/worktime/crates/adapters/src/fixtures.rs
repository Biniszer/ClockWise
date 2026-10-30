//! Synthetic people into the copies through the same upserts the consumers use (D-030, D-038).
//!
//! One root department in `Europe/Warsaw`; one child department and one policy per distinct policy version,
//! assigned to the department. Synthetic data only.

use std::collections::BTreeMap;

use engine::{PersonId, PersonInput, PolicyVersion, Temporal};
use jiff::civil;
use sqlx::{PgConnection, PgExecutor};
use uuid::Uuid;

use crate::copies::{
    self, Department, DepartmentData, Employment, EmploymentAbsence, EmploymentData, PlanMonth,
    Versioned,
};

const ROOT: Uuid = Uuid::from_u128(0xC10C_0000_0000_0000_0000_0000_0000_0001);
const VERSION: i64 = 1;
/// Rows per statement; keeps the bound arrays small.
const CHUNK: usize = 50_000;

/// Fixture data is inconsistent.
#[derive(Debug, thiserror::Error)]
pub enum FixtureError {
    /// Database error.
    #[error(transparent)]
    Db(#[from] sqlx::Error),
    /// The generator produced something the fixture cannot store.
    #[error("{0}")]
    Unsupported(String),
}

/// Inserts people with their facts; call inside one transaction per batch.
pub async fn insert(
    conn: &mut PgConnection,
    people: &[(PersonId, &PersonInput)],
) -> Result<(), FixtureError> {
    let mut policies: BTreeMap<String, (Uuid, PolicyVersion)> = BTreeMap::new();
    let mut employments = Vec::new();
    let mut plans = Vec::new();
    let mut absences = Vec::new();
    let mut events = Vec::new();
    let mut holidays = BTreeMap::new();
    for (person, input) in people {
        holidays.extend(input.holidays.iter().map(|d| (*d, ())));
        events.extend(input.attendance_events.iter().map(|e| Versioned {
            version: VERSION,
            value: (*person, *e),
        }));
        for e in &input.employments {
            let [validity] = e.policy.0.as_slice() else {
                return Err(FixtureError::Unsupported(format!(
                    "employment {:?} needs exactly one policy validity",
                    e.id
                )));
            };
            let key = serde_json::to_string(&validity.value)
                .map_err(|err| FixtureError::Unsupported(err.to_string()))?;
            let department = policies
                .entry(key.clone())
                .or_insert_with(|| (id_of(&key), validity.value.clone()))
                .0;
            employments.push(Versioned {
                version: VERSION,
                value: Employment {
                    id: e.id,
                    person: *person,
                    data: EmploymentData {
                        department: Temporal::from(validity.from, department),
                        fte: e.fte.clone(),
                        full_time_norm: e.full_time_norm.clone(),
                        additional_hours_threshold: e.additional_hours_threshold.clone(),
                    },
                },
            });
            let mut months: BTreeMap<civil::Date, Vec<_>> = BTreeMap::new();
            for day in &e.plans {
                months
                    .entry(day.date.first_of_month())
                    .or_default()
                    .push(day.clone());
            }
            plans.extend(months.into_iter().map(|(month, days)| Versioned {
                version: VERSION,
                value: PlanMonth {
                    employment: e.id,
                    person: *person,
                    month,
                    days,
                },
            }));
            absences.extend(e.absences.iter().map(|a| Versioned {
                version: VERSION,
                value: EmploymentAbsence {
                    employment: e.id,
                    person: *person,
                    absence: *a,
                },
            }));
        }
    }

    let mut departments = vec![Versioned {
        version: VERSION,
        value: Department {
            id: ROOT,
            data: DepartmentData {
                parent: Temporal::from(civil::date(2000, 1, 1), None),
                time_zone: Temporal::from(
                    civil::date(2000, 1, 1),
                    Some("Europe/Warsaw".to_owned()),
                ),
            },
        },
    }];
    for (id, version) in policies.values() {
        departments.push(Versioned {
            version: VERSION,
            value: Department {
                id: *id,
                data: DepartmentData {
                    parent: Temporal::from(civil::date(2000, 1, 1), Some(ROOT)),
                    time_zone: Temporal::from(civil::date(2000, 1, 1), None),
                },
            },
        });
        insert_policy(&mut *conn, *id, version).await?;
    }

    let persons: Vec<_> = people
        .iter()
        .map(|(p, _)| Versioned {
            version: VERSION,
            value: *p,
        })
        .collect();
    let holidays: Vec<_> = holidays
        .into_keys()
        .map(|d| Versioned {
            version: VERSION,
            value: d,
        })
        .collect();
    copies::upsert_persons(&mut *conn, &persons).await?;
    copies::upsert_holidays(&mut *conn, &holidays).await?;
    copies::upsert_departments(&mut *conn, &departments).await?;
    copies::upsert_employments(&mut *conn, &employments).await?;
    for chunk in plans.chunks(CHUNK) {
        copies::upsert_plans(&mut *conn, chunk).await?;
    }
    for chunk in absences.chunks(CHUNK) {
        copies::upsert_absences(&mut *conn, chunk).await?;
    }
    for chunk in events.chunks(CHUNK) {
        copies::upsert_attendance_events(&mut *conn, chunk).await?;
    }
    Ok(())
}

/// Policy, its only version and the assignment to the department with the same id; idempotent.
async fn insert_policy(
    conn: &mut PgConnection,
    id: Uuid,
    version: &PolicyVersion,
) -> Result<(), FixtureError> {
    let content =
        serde_json::to_value(version).map_err(|e| FixtureError::Unsupported(e.to_string()))?;
    let start = jiff_sqlx::Date::from(civil::date(2000, 1, 1));
    sqlx::query!(
        "INSERT INTO policies (id, name, status) VALUES ($1, $2, 'active') ON CONFLICT DO NOTHING",
        id,
        format!("synthetic {id}"),
    )
    .execute(&mut *conn)
    .await?;
    sqlx::query!(
        "INSERT INTO policy_versions (policy_id, valid_from, content) VALUES ($1, $2, $3)
         ON CONFLICT DO NOTHING",
        id,
        start as _,
        content,
    )
    .execute(&mut *conn)
    .await?;
    assign_department(&mut *conn, id, id, start).await?;
    Ok(())
}

async fn assign_department(
    ex: impl PgExecutor<'_>,
    department: Uuid,
    policy: Uuid,
    from: jiff_sqlx::Date,
) -> sqlx::Result<()> {
    sqlx::query!(
        "INSERT INTO policy_assignments (id, target_kind, target_id, policy_id, during)
         VALUES ($1, 'department', $1, $2, daterange($3, NULL))
         ON CONFLICT DO NOTHING",
        department,
        policy,
        from as _,
    )
    .execute(ex)
    .await?;
    Ok(())
}

/// Stable id from the policy content (FNV-1a), so batches and reruns share departments and policies.
fn id_of(key: &str) -> Uuid {
    let hash = key.bytes().fold(0xCBF2_9CE4_8422_2325_u64, |h, b| {
        (h ^ u64::from(b)).wrapping_mul(0x0100_0000_01B3)
    });
    Uuid::from_u128((0xC10C_u128 << 112) | u128::from(hash))
}
