#![allow(clippy::print_stdout, reason = "the report goes to stdout")]

#[path = "common/machine.rs"]
mod machine;

use std::error::Error;
use std::time::Instant;

use adapters::copies::{self, Role, RoleAssignment, Versioned};
use infra::db::PoolSettings;
use jiff::civil::{Date, date};
use sqlx::PgPool;
use uuid::Uuid;

const YEAR: i16 = 2026;
const ROLE: Uuid = Uuid::from_u128(0x0c10_c000_0000_0000_0000_0000_0000_0046);
const ASSIGNMENT: Uuid = Uuid::from_u128(0x0c10_c000_0000_0000_0000_0000_0000_0047);

#[tokio::main]
async fn main() -> Result<(), Box<dyn Error>> {
    machine::report();
    let args: Vec<String> = std::env::args()
        .skip(1)
        .filter(|a| a != "--bench")
        .collect();
    let pool = infra::db::pool(&std::env::var("DATABASE_URL")?, &PoolSettings::new(9, "0"))?;
    adapters::MIGRATOR.run(&pool).await?;
    if args.iter().any(|a| a == "--cleanup") {
        return cleanup(&pool).await;
    }
    let months: u8 = args
        .iter()
        .find_map(|a| a.strip_prefix("--months=").map(str::parse))
        .transpose()?
        .unwrap_or(11);
    // closes blocked periods too (after the measured run), so bench-reports sees a contiguous closed prefix
    let force = args.iter().any(|a| a == "--force");
    let actor = grant_period_close(&pool).await?;
    let employments: Vec<Uuid> = sqlx::query_scalar("SELECT id FROM employments_copy ORDER BY id")
        .fetch_all(&pool)
        .await?;
    let today = jiff::tz::TimeZone::UTC
        .to_datetime(jiff::Timestamp::now())
        .date();
    println!(
        "employments: {}, months: 1..={months}, today: {today}",
        employments.len()
    );
    println!("month\tclosed\trejected\tseconds\temployments/s");
    let mut times = Vec::new();
    for month in 1..=months {
        let day: Date = date(YEAR, i8::try_from(month)?, 15);
        let started = Instant::now();
        let job = adapters::closings::request(&pool, actor, &employments, day, false).await?;
        while adapters::closings::process_jobs(&pool, today).await? == 0 {}
        let seconds = started.elapsed().as_secs_f64();
        let (closed, rejected): (i64, i64) = sqlx::query_as(
            "SELECT jsonb_array_length(result->'closed')::bigint, jsonb_array_length(result->'rejected')::bigint
             FROM closing_jobs WHERE id = $1",
        )
        .bind(job)
        .fetch_one(&pool)
        .await?;
        #[allow(clippy::cast_precision_loss, reason = "report only")]
        let rate = employments.len() as f64 / seconds;
        println!("{YEAR}-{month:02}\t{closed}\t{rejected}\t{seconds:.1}\t{rate:.0}");
        times.push(seconds);
        if force {
            let blocked: Vec<Uuid> = sqlx::query_scalar(
                "SELECT (r->>'employmentId')::uuid FROM closing_jobs, jsonb_array_elements(result->'rejected') r
                 WHERE id = $1 AND r->>'code' IN ('pending_proposals', 'unaccepted_dst', 'uncertain_segments')",
            )
            .bind(job)
            .fetch_all(&pool)
            .await?;
            let forced =
                adapters::closings::close_ignoring_blocks(&pool, actor, &blocked, day, job, today)
                    .await?;
            println!(
                "{YEAR}-{month:02}\tforced despite blocks: {forced} of {}",
                blocked.len()
            );
        }
    }
    times.sort_by(f64::total_cmp);
    if let Some(median) = times.get(times.len() / 2) {
        println!(
            "median month: {median:.1} s, target (× 2, D-042): {:.1} s",
            median * 2.0
        );
    }
    let reasons: Vec<(String, i64)> = sqlx::query_as(
        "SELECT r->>'code', count(*) FROM closing_jobs, jsonb_array_elements(result->'rejected') r
         GROUP BY 1 ORDER BY 2 DESC",
    )
    .fetch_all(&pool)
    .await?;
    for (code, n) in reasons {
        println!("rejected {code}: {n}");
    }
    println!(
        "closings kept for bench-reports; remove with: cargo bench --bench closing -- --cleanup"
    );
    Ok(())
}

async fn grant_period_close(pool: &PgPool) -> Result<Uuid, Box<dyn Error>> {
    let (employment, person): (Uuid, Uuid) = sqlx::query_as(
        "SELECT id, person_id FROM employments_copy
         WHERE data->'department'->-1->'until' = 'null'::jsonb ORDER BY id LIMIT 1",
    )
    .fetch_one(pool)
    .await?;
    let mut conn = pool.acquire().await?;
    copies::upsert_roles(
        &mut conn,
        &[Versioned {
            version: 1,
            value: Role {
                id: ROLE,
                permissions: vec!["period.close".to_owned()],
            },
        }],
    )
    .await?;
    copies::upsert_role_assignments(
        &mut conn,
        &[Versioned {
            version: 1,
            value: RoleAssignment {
                id: ASSIGNMENT,
                employment,
                role: ROLE,
                scope: infra::scope::Scope::Organization,
            },
        }],
    )
    .await?;
    Ok(person)
}

async fn cleanup(pool: &PgPool) -> Result<(), Box<dyn Error>> {
    let mut tx = pool.begin().await?;
    for q in [
        "DELETE FROM closing_diffs",
        "DELETE FROM closings",
        "DELETE FROM closing_jobs",
        "DELETE FROM outbox WHERE topic = 'worktime.closings'",
        "DELETE FROM role_assignments_copy WHERE id = '0c10c000-0000-0000-0000-000000000047'",
        "DELETE FROM roles_copy WHERE id = '0c10c000-0000-0000-0000-000000000046'",
    ] {
        sqlx::query(q).execute(&mut *tx).await?;
    }
    tx.commit().await?;
    println!("closings removed");
    Ok(())
}
