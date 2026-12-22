#![allow(clippy::print_stdout, reason = "the report goes to stdout")]

#[path = "common/machine.rs"]
mod machine;

use std::error::Error;
use std::process::Command;
use std::sync::Arc;
use std::time::{Duration, Instant};

use adapters::consumers::{ATTENDANCE_EVENTS, AttendanceEvents};
use infra::events::Consumer;
use sqlx::PgPool;
use sqlx::postgres::PgPoolOptions;
use testcontainers_modules::testcontainers::core::{IntoContainerPort, WaitFor};
use testcontainers_modules::testcontainers::runners::AsyncRunner;
use testcontainers_modules::testcontainers::{GenericImage, ImageExt};
use uuid::Uuid;

const REDPANDA_MEMORY: &str = "2G";
const ORPHANS: i64 = 1_000;
const WINDOW: Duration = Duration::from_secs(10);
const SAMPLE: Duration = Duration::from_secs(1);

#[tokio::main]
async fn main() -> Result<(), Box<dyn Error>> {
    let instance = std::env::var("CLOCKWISE_INSTANCE")?;
    let worktime_url = std::env::var("DATABASE_URL")?;
    let attendance_url = std::env::var("ATTENDANCE_DATABASE_URL")?;
    let attendance_bin = std::env::var("ATTENDANCE_BIN")?;
    let worktime = PgPoolOptions::new()
        .max_connections(4)
        .connect(&worktime_url)
        .await?;
    let attendance = PgPoolOptions::new()
        .max_connections(2)
        .connect(&attendance_url)
        .await?;
    adapters::MIGRATOR.run(&worktime).await?;
    let owned: i64 = sqlx::query_scalar("SELECT count(*) FROM attendance_events")
        .fetch_one(&attendance)
        .await?;
    if owned == 0 {
        return Err(
            "no attendance events in ATTENDANCE_DATABASE_URL; seed it first (kod/attendance.md)"
                .into(),
        );
    }
    let copied = copy_rows(&worktime).await?;
    let window = std::env::args().any(|a| a == "--window");
    let published: i64 = if window {
        sqlx::query_scalar(
            "SELECT count(*) FROM attendance_events
             WHERE changed_at >= (SELECT max(changed_at) FROM attendance_events) - interval '7 days'",
        )
        .fetch_one(&attendance)
        .await?
    } else {
        owned
    };

    let kafka_port = std::net::TcpListener::bind("127.0.0.1:0")?
        .local_addr()?
        .port();
    let _redpanda = GenericImage::new("redpandadata/redpanda", "v26.2.6")
        .with_wait_for(WaitFor::message_on_stderr("Successfully started Redpanda"))
        .with_mapped_port(kafka_port, 9092.tcp())
        .with_env_var("RP_BOOTSTRAP_USER", "bench:bench:SCRAM-SHA-256")
        .with_copy_to(
            "/etc/redpanda/.bootstrap.yaml",
            b"enable_sasl: true\nsuperusers: [bench]\n".to_vec(),
        )
        .with_cmd([
            "redpanda".to_owned(),
            "start".to_owned(),
            "--mode=dev-container".to_owned(),
            "--smp=1".to_owned(),
            format!("--memory={REDPANDA_MEMORY}"),
            "--kafka-addr=0.0.0.0:9092".to_owned(),
            format!("--advertise-kafka-addr=127.0.0.1:{kafka_port}"),
        ])
        .start()
        .await?;
    let brokers = format!("127.0.0.1:{kafka_port}");
    let kafka = infra::events::Kafka::new(&brokers, "bench", "bench");

    machine::report();
    println!(
        "rebuild — instance {instance}, {owned} attendance events owned, {copied} in the worktime copy, \
         redpanda --memory={REDPANDA_MEMORY}, mode {}",
        if window {
            format!("window 7 days ({published} events)")
        } else {
            "full".to_owned()
        }
    );

    let wal_before = wal_bytes(&attendance).await?;
    let started = Instant::now();
    let mut republish = Command::new(&attendance_bin)
        .arg("republish")
        .args(if window {
            &["--since", "auto"][..]
        } else {
            &[]
        })
        .env("CLOCKWISE_INSTANCE", &instance)
        .env("DATABASE_URL", &attendance_url)
        .env("KAFKA_BROKERS", &brokers)
        .env("KAFKA_USERNAME", "bench")
        .env("KAFKA_PASSWORD", "bench")
        .spawn()?;
    let mut outbox_peak = 0_i64;
    let status = loop {
        if let Some(status) = republish.try_wait()? {
            break status;
        }
        let pending: Option<i64> = sqlx::query_scalar("SELECT max(id) - min(id) + 1 FROM outbox")
            .fetch_one(&attendance)
            .await?;
        outbox_peak = outbox_peak.max(pending.unwrap_or(0));
        tokio::time::sleep(SAMPLE).await;
    };
    if !status.success() {
        return Err(format!("attendance republish: {status}").into());
    }
    let republished = started.elapsed().as_secs_f64();
    let wal = wal_bytes(&attendance).await? - wal_before;
    println!(
        "republish: {republished:.1} s, {:.0} events/s, outbox peak {outbox_peak} rows, WAL {} MB (cluster)",
        published as f64 / republished,
        wal / 1_048_576
    );

    let orphans: Vec<Uuid> = sqlx::query_scalar(
        "INSERT INTO attendance_events_copy (id, person_id, at, kind, uncertain, remote, version)
         SELECT gen_random_uuid(), person_id, at + interval '1 minute', kind, uncertain, remote, 1
         FROM attendance_events_copy LIMIT $1
         RETURNING id",
    )
    .bind(if window { 0 } else { ORPHANS })
    .fetch_all(&worktime)
    .await?;
    infra::events::reset_offsets(&worktime, &kafka, ATTENDANCE_EVENTS, window)
        .await
        .map_err(|e| e.to_string())?;
    let target: i64 = if window {
        published
    } else {
        sqlx::query_scalar("SELECT sum(target)::bigint FROM consumer_rebuilds WHERE topic = $1")
            .bind(ATTENDANCE_EVENTS)
            .fetch_one(&worktime)
            .await?
    };

    let consumer = Arc::new(Consumer::new(
        worktime.clone(),
        &kafka,
        ATTENDANCE_EVENTS,
        AttendanceEvents,
    ));
    let (stop, stopped) = tokio::sync::oneshot::channel::<()>();
    let running = consumer.clone();
    let task = tokio::spawn(async move {
        running
            .run(async {
                let _ = stopped.await;
            })
            .await;
    });
    let started = Instant::now();
    let (mut window_start, mut window_offset) = (Instant::now(), 0_i64);
    let mut read_at = None;
    let mut keys_peak = 0_i64;
    loop {
        tokio::time::sleep(SAMPLE).await;
        let offset = consumed(&worktime).await?;
        if read_at.is_none() && offset >= target {
            read_at = Some(started.elapsed().as_secs_f64());
            keys_peak =
                sqlx::query_scalar("SELECT pg_total_relation_size('rebuild_keys') / 1048576")
                    .fetch_one(&worktime)
                    .await?;
        }
        if window_start.elapsed() >= WINDOW {
            println!(
                "  {:>5.0} s  {:>8.0} events/s",
                started.elapsed().as_secs_f64(),
                (offset - window_offset) as f64 / window_start.elapsed().as_secs_f64()
            );
            (window_start, window_offset) = (Instant::now(), offset);
        }
        let rebuilding: i64 = sqlx::query_scalar("SELECT count(*) FROM consumer_rebuilds")
            .fetch_one(&worktime)
            .await?;
        if rebuilding == 0 && offset >= target {
            break;
        }
    }
    let total = started.elapsed().as_secs_f64();
    let _ = stop.send(());
    task.await?;
    let read = read_at.unwrap_or(total);
    let left: i64 =
        sqlx::query_scalar("SELECT count(*) FROM attendance_events_copy WHERE id = ANY($1)")
            .bind(&orphans)
            .fetch_one(&worktime)
            .await?;
    let after = copy_rows(&worktime).await?;
    println!(
        "reset: read {read:.1} s ({:.0} events/s), orphan sweep {:.1} s, total {total:.1} s, \
         rebuild_keys {keys_peak} MB",
        target as f64 / read,
        total - read
    );
    println!(
        "orphans removed {} of {}, copy rows before {copied}, after {after}",
        i64::try_from(orphans.len())? - left,
        orphans.len()
    );
    println!("procedure: {:.1} s", republished + total);
    if left != 0 || after != copied {
        return Err("rebuild left orphans or changed the copy".into());
    }
    Ok(())
}

async fn copy_rows(pool: &PgPool) -> sqlx::Result<i64> {
    sqlx::query_scalar("SELECT count(*) FROM attendance_events_copy")
        .fetch_one(pool)
        .await
}

async fn consumed(pool: &PgPool) -> sqlx::Result<i64> {
    sqlx::query_scalar(
        "SELECT coalesce(sum(next_offset), 0)::bigint FROM consumer_offsets WHERE topic = $1",
    )
    .bind(ATTENDANCE_EVENTS)
    .fetch_one(pool)
    .await
}

async fn wal_bytes(pool: &PgPool) -> sqlx::Result<i64> {
    sqlx::query_scalar("SELECT (wal_bytes)::bigint FROM pg_stat_wal")
        .fetch_one(pool)
        .await
}
