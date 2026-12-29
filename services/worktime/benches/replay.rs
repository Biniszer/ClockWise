#![allow(clippy::print_stdout, reason = "the report goes to stdout")]

#[path = "common/machine.rs"]
mod machine;

use std::collections::BTreeMap;
use std::error::Error;
use std::process::Command;
use std::str::FromStr;
use std::time::{Duration, Instant};

use adapters::consumers::{
    self, ATTENDANCE_EVENTS, DEPARTMENTS, EMPLOYMENTS, HOLIDAYS, IDENTITIES, PERSONS,
    ROLE_ASSIGNMENTS, ROLES,
};
use adapters::proto::clockwise::absences::v1 as abs;
use adapters::proto::clockwise::attendance::v1 as att;
use adapters::proto::clockwise::common::v1 as common;
use adapters::proto::clockwise::organization::v1 as org;
use adapters::proto::clockwise::schedules::v1 as sch;
use jiff::ToSpan;
use jiff::civil::{Date, date};
use prost::Message;
use rdkafka::producer::FutureRecord;
use sqlx::PgPool;
use sqlx::postgres::{PgConnectOptions, PgPoolOptions};
use testcontainers_modules::postgres::Postgres;
use testcontainers_modules::testcontainers::core::{IntoContainerPort, Mount, WaitFor};
use testcontainers_modules::testcontainers::runners::AsyncRunner;
use testcontainers_modules::testcontainers::{GenericImage, ImageExt};
use tokio::sync::watch;
use tokio::time::MissedTickBehavior;
use uuid::Uuid;

const DEPARTMENT_COUNT: u64 = 500;
const MONITOR: &str = "bench-monitor";
const WAITS: &str = "SELECT coalesce(wait_event_type || ':' || wait_event, 'CPU') FROM pg_stat_activity \
    WHERE state = 'active' AND backend_type = 'client backend' AND datname = current_database() \
    AND application_name <> 'bench-monitor'";
const WINDOW: &str = "SELECT n_tup_ins + n_tup_upd, pg_table_size(relid) / 1048576, pg_indexes_size(relid) / 1048576 \
    FROM pg_stat_user_tables WHERE relname = 'attendance_events_copy'";
const IO: &str = "SELECT backend_type, object, context, coalesce(reads, 0), (coalesce(read_bytes, 0) / 1048576)::bigint, \
    coalesce(writes, 0), (coalesce(write_bytes, 0) / 1048576)::bigint, coalesce(extends, 0), coalesce(hits, 0), \
    coalesce(evictions, 0), coalesce(fsyncs, 0) FROM pg_stat_io \
    WHERE coalesce(reads, 0) + coalesce(writes, 0) + coalesce(extends, 0) + coalesce(hits, 0) + coalesce(fsyncs, 0) > 0 \
    ORDER BY backend_type, object, context";
const INDEXES: &str = "SELECT indexrelname::text, idx_blks_read, idx_blks_hit FROM pg_statio_user_indexes \
    WHERE relname = 'attendance_events_copy' ORDER BY indexrelname";
const WAL: &str =
    "SELECT wal_records, wal_fpi, (wal_bytes / 1048576)::bigint, wal_buffers_full FROM pg_stat_wal";
const CHECKPOINTS: &str =
    "SELECT num_timed, num_requested, sync_time::float8 / 1000 FROM pg_stat_checkpointer";

type Io = (
    String,
    String,
    String,
    i64,
    i64,
    i64,
    i64,
    i64,
    i64,
    i64,
    i64,
);

struct Window {
    at: f64,
    rate: f64,
    table_mb: i64,
    indexes_mb: i64,
    postgres: String,
    redpanda: String,
}
const START: Date = date(2024, 1, 1);

type Events = Vec<(String, Vec<u8>)>;

struct Rng(u64);

impl Rng {
    fn below(&mut self, n: u64) -> u64 {
        self.0 ^= self.0 << 13;
        self.0 ^= self.0 >> 7;
        self.0 ^= self.0 << 17;
        self.0 % n
    }
}

fn pb(d: Date) -> Option<common::Date> {
    Some(common::Date {
        year: i32::from(d.year()),
        month: i32::from(d.month()),
        day: i32::from(d.day()),
    })
}

fn department_id(n: u64) -> Uuid {
    Uuid::from_u64_pair(1, n)
}

fn departments() -> Events {
    let root = department_id(0);
    let reorganised = START.checked_add(1.year()).unwrap_or(START);
    let mut out = Vec::new();
    for n in 0..DEPARTMENT_COUNT {
        let id = department_id(n);
        let parent = (n > 0).then(|| department_id((n - 1) / 10).to_string());
        let mut d = org::Department {
            id: id.to_string(),
            name: format!("Dział {n}"),
            start_date: pb(START),
            parent: vec![org::ParentEntry {
                from: pb(START),
                parent_id: parent,
            }],
            time_zone: vec![org::TimeZoneEntry {
                from: pb(START),
                time_zone: (n == 0).then(|| "Europe/Warsaw".to_owned()),
            }],
            version: 1,
        };
        out.push((id.to_string(), d.encode_to_vec()));
        if n > 0 && n % 2 == 0 {
            d.parent.push(org::ParentEntry {
                from: pb(reorganised),
                parent_id: Some(root.to_string()),
            });
            d.version = 2;
            out.push((id.to_string(), d.encode_to_vec()));
        }
    }
    out
}

fn people(rng: &mut Rng, count: u64) -> (Events, Events) {
    let (mut persons, mut employments) = (Vec::new(), Vec::new());
    for p in 0..count {
        let person = Uuid::from_u64_pair(2, p);
        persons.push((
            person.to_string(),
            org::Person {
                id: person.to_string(),
                first_name: "Imię".to_owned(),
                last_name: format!("Nazwisko {p}"),
                version: 1,
                ..Default::default()
            }
            .encode_to_vec(),
        ));
        let two = rng.below(10) < 3;
        let count: u64 = if two { 2 } else { 1 };
        for e in 0..count {
            let id = Uuid::from_u64_pair(3, p * 2 + e);
            let start = START
                .checked_add(i64::try_from(rng.below(365)).unwrap_or(0).days())
                .unwrap_or(START);
            let mut emp = org::Employment {
                id: id.to_string(),
                person_id: person.to_string(),
                start_date: pb(start),
                end_date: None,
                department: vec![org::DepartmentEntry {
                    from: pb(start),
                    department_id: department_id(rng.below(DEPARTMENT_COUNT)).to_string(),
                }],
                fte: vec![org::FteEntry {
                    from: pb(start),
                    fte: Some(common::Fte {
                        numerator: 1,
                        denominator: if two { 2 } else { 1 },
                    }),
                }],
                full_time_norm: vec![org::FullTimeNormEntry {
                    from: pb(start),
                    daily_minutes: 480,
                    weekly_minutes: 2400,
                }],
                additional_hours_threshold: vec![org::ThresholdEntry {
                    from: pb(start),
                    minutes: None,
                }],
                version: 1,
            };
            employments.push((id.to_string(), emp.encode_to_vec()));
            let moved = start.checked_add(1.year()).unwrap_or(start);
            emp.department.push(org::DepartmentEntry {
                from: pb(moved),
                department_id: department_id(rng.below(DEPARTMENT_COUNT)).to_string(),
            });
            emp.version = 2;
            employments.push((id.to_string(), emp.encode_to_vec()));
            let changed = start.checked_add(2.years()).unwrap_or(start);
            emp.full_time_norm.push(org::FullTimeNormEntry {
                from: pb(changed),
                daily_minutes: 420,
                weekly_minutes: 2100,
            });
            emp.version = 3;
            employments.push((id.to_string(), emp.encode_to_vec()));
        }
    }
    (persons, employments)
}

fn holidays() -> Events {
    (START.year()..START.year() + 3)
        .map(|year| {
            let days = [
                (1, 1),
                (5, 1),
                (5, 3),
                (8, 15),
                (11, 1),
                (11, 11),
                (12, 25),
                (12, 26),
            ]
            .into_iter()
            .map(|(m, d)| org::Holiday {
                date: pb(date(year, m, d)),
                name: "Święto".to_owned(),
                ..Default::default()
            })
            .collect();
            let message = org::Holidays {
                year: i32::from(year),
                days,
                version: 1,
            };
            (year.to_string(), message.encode_to_vec())
        })
        .collect()
}

fn data_dir(variable: &str) -> Result<Option<String>, Box<dyn Error>> {
    let Ok(dir) = std::env::var(variable) else {
        return Ok(None);
    };
    let mut entries = std::fs::read_dir(&dir).map_err(|e| format!("{variable}={dir}: {e}"))?;
    if entries.next().is_some() {
        return Err(format!("{variable}={dir}: directory is not empty").into());
    }
    Ok(Some(dir))
}

fn dips(windows: &[Window]) -> Option<(f64, f64, f64, f64)> {
    let mut rates: Vec<f64> = windows.iter().map(|w| w.rate).collect();
    rates.sort_by(f64::total_cmp);
    let lowest = *rates.first()?;
    let median = rates[rates.len() / 2];
    #[allow(clippy::cast_precision_loss, reason = "report only")]
    let count = rates.len() as f64;
    let mean = rates.iter().sum::<f64>() / count;
    #[allow(clippy::cast_precision_loss, reason = "report only")]
    let below = rates.iter().filter(|r| **r < median * 0.8).count() as f64 * 100.0 / count;
    Some((median, mean, below, lowest))
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn Error>> {
    machine::report();
    let max_wal_size = std::env::var("BENCH_PG_MAX_WAL_SIZE").unwrap_or_else(|_| "4GB".to_owned());
    let checkpoint_timeout = std::env::var("BENCH_PG_CHECKPOINT_TIMEOUT").ok();
    let pg_data = data_dir("BENCH_PG_DATA_DIR")?;
    let redpanda_data = data_dir("BENCH_REDPANDA_DATA_DIR")?;
    let autovacuum_after = std::env::var("BENCH_AUTOVACUUM_AFTER").is_ok_and(|v| v == "1");
    let port = std::net::TcpListener::bind("127.0.0.1:0")?
        .local_addr()?
        .port();
    let shared_buffers =
        std::env::var("BENCH_PG_SHARED_BUFFERS").unwrap_or_else(|_| "1GB".to_owned());
    let redpanda_memory =
        std::env::var("BENCH_REDPANDA_MEMORY").unwrap_or_else(|_| "4G".to_owned());
    let covering_after = std::env::var("BENCH_COVERING_AFTER").is_ok_and(|v| v == "1");
    let mut redpanda_cmd = vec![
        "redpanda".to_owned(),
        "start".to_owned(),
        "--mode=dev-container".to_owned(),
        "--smp=2".to_owned(),
        "--kafka-addr=0.0.0.0:9092".to_owned(),
        format!("--advertise-kafka-addr=127.0.0.1:{port}"),
    ];
    redpanda_cmd.push(format!("--memory={redpanda_memory}"));
    let mut redpanda = GenericImage::new("redpandadata/redpanda", "v26.2.6")
        .with_wait_for(WaitFor::message_on_stderr("Successfully started Redpanda"))
        .with_mapped_port(port, 9092.tcp())
        .with_cmd(redpanda_cmd);
    if let Some(dir) = &redpanda_data {
        redpanda = redpanda.with_mount(Mount::bind_mount(dir, "/var/lib/redpanda/data"));
    }
    let redpanda = redpanda.start().await?;
    let brokers = format!("127.0.0.1:{port}");
    let kafka = infra::events::Kafka::without_password(&brokers);
    let mut pg_cmd = vec![
        "-c".to_owned(),
        format!("shared_buffers={shared_buffers}"),
        "-c".to_owned(),
        format!("max_wal_size={max_wal_size}"),
    ];
    if let Some(timeout) = &checkpoint_timeout {
        pg_cmd.extend(["-c".to_owned(), format!("checkpoint_timeout={timeout}")]);
    }
    let mut pg = Postgres::default().with_tag("18.6").with_cmd(pg_cmd);
    if let Some(dir) = &pg_data {
        pg = pg.with_mount(Mount::bind_mount(dir, "/var/lib/postgresql"));
    }
    let pg = pg.start().await?;
    let pg_port = pg.get_host_port_ipv4(5432).await?;
    let url = format!("postgres://postgres:postgres@127.0.0.1:{pg_port}/postgres");
    let pool = PgPoolOptions::new()
        .max_connections(8)
        .connect(&url)
        .await?;
    adapters::MIGRATOR.run(&pool).await?;
    let monitor = PgPoolOptions::new()
        .max_connections(2)
        .connect_with(PgConnectOptions::from_str(&url)?.application_name(MONITOR))
        .await?;

    let people_count: u64 = std::env::args()
        .skip(1)
        .find(|a| a != "--bench")
        .map_or(Ok(100_000), |a| a.parse())?;
    let mut rng = Rng(0x9E37_79B9_7F4A_7C15);
    let (persons, employments) = people(&mut rng, people_count);
    let nothing = || vec![(Uuid::nil().to_string(), Vec::new())];
    let topics = [
        (PERSONS, persons),
        (EMPLOYMENTS, employments),
        (DEPARTMENTS, departments()),
        (HOLIDAYS, holidays()),
        (IDENTITIES, nothing()),
        (ROLES, nothing()),
        (ROLE_ASSIGNMENTS, nothing()),
    ];
    let producer = infra::events::producer(&kafka)?;
    let produced = Instant::now();
    for (topic, events) in &topics {
        for chunk in events.chunks(10_000) {
            let mut pending = Vec::with_capacity(chunk.len());
            for (key, payload) in chunk {
                let mut record = FutureRecord::to(topic).key(key.as_bytes());
                if !payload.is_empty() {
                    record = record.payload(payload.as_slice());
                }
                pending.push(producer.send_result(record).map_err(|(e, _)| e)?);
            }
            for delivery in pending {
                delivery.await?.map_err(|(e, _)| e)?;
            }
        }
    }
    let organization: usize = topics.iter().map(|(_, e)| e.len()).sum();
    let punches = produce_attendance(&producer, people_count).await?;
    let (plans, absences) = produce_plans_and_absences(&producer, people_count).await?;
    println!(
        "replay — {people_count} people, 3 years: {organization} organization events, {punches} attendance events, {plans} plan months, {absences} absences (produced in {:.0} s)",
        produced.elapsed().as_secs_f64()
    );

    let covering = if covering_after {
        let definition: String = sqlx::query_scalar(
            "SELECT pg_get_indexdef('attendance_events_copy_covering'::regclass)",
        )
        .fetch_one(&pool)
        .await?;
        sqlx::query("DROP INDEX attendance_events_copy_covering")
            .execute(&pool)
            .await?;
        Some(definition)
    } else {
        None
    };
    if autovacuum_after {
        sqlx::query("ALTER TABLE attendance_events_copy SET (autovacuum_enabled = false)")
            .execute(&pool)
            .await?;
    }
    sqlx::query(
        "SELECT pg_stat_reset(), pg_stat_reset_shared('io'), pg_stat_reset_shared('wal'), \
         pg_stat_reset_shared('checkpointer')",
    )
    .execute(&pool)
    .await?;

    let (stop_tx, stop) = watch::channel(false);
    let started = Instant::now();
    let waits = tokio::spawn(sample_waits(monitor.clone(), stop.clone()));
    let windows = tokio::spawn(sample_windows(
        monitor.clone(),
        [pg.id().to_owned(), redpanda.id().to_owned()],
        started,
        stop.clone(),
    ));
    let (checks, tasks) = consumers::start(&pool, &kafka, &stop);
    let mut done: Vec<Option<Duration>> = vec![None; checks.len()];
    while done.iter().any(Option::is_none) {
        for (i, (_, check)) in checks.iter().enumerate() {
            if done[i].is_none() && check().await.is_ok() {
                done[i] = Some(started.elapsed());
            }
        }
        tokio::time::sleep(Duration::from_millis(200)).await;
    }
    let all = started.elapsed().as_secs_f64();
    let _ = stop_tx.send(true);
    for t in tasks {
        t.await?;
    }
    let waits = waits.await??;
    let windows = windows.await??;
    pool.close().await;
    let io: Vec<Io> = sqlx::query_as(IO).fetch_all(&monitor).await?;
    let indexes: Vec<(String, i64, i64)> = sqlx::query_as(INDEXES).fetch_all(&monitor).await?;
    let wal: (i64, i64, i64, i64) = sqlx::query_as(WAL).fetch_one(&monitor).await?;
    let checkpoints: (i64, i64, f64) = sqlx::query_as(CHECKPOINTS).fetch_one(&monitor).await?;
    let mut built = None;
    if let Some(definition) = covering {
        let t = Instant::now();
        sqlx::query(sqlx::AssertSqlSafe(definition))
            .execute(&monitor)
            .await?;
        built = Some(t.elapsed().as_secs_f64());
    }
    let mut vacuumed = None;
    if autovacuum_after {
        let t = Instant::now();
        sqlx::query("VACUUM (ANALYZE) attendance_events_copy")
            .execute(&monitor)
            .await?;
        vacuumed = Some(t.elapsed().as_secs_f64());
    }
    let size: String = sqlx::query_scalar(
        "SELECT pg_size_pretty(pg_total_relation_size('attendance_events_copy'))",
    )
    .fetch_one(&monitor)
    .await?;

    println!(
        "{:<28} {:>11} {:>9} {:>12}",
        "topic", "events", "s", "events/s"
    );
    let counts = topics
        .iter()
        .map(|(topic, events)| (*topic, events.len()))
        .chain([
            (ATTENDANCE_EVENTS, punches),
            (consumers::PLANS, plans),
            (consumers::ABSENCES, absences),
        ]);
    for ((topic, events), took) in counts.zip(&done) {
        let s = took.map_or(all, |d| d.as_secs_f64());
        #[allow(clippy::cast_precision_loss, reason = "report only")]
        let rate = events as f64 / s;
        println!("{topic:<28} {events:>11} {s:>9.1} {rate:>12.0}");
    }
    println!("full replay: {all:.1} s, attendance_events_copy: {size}");

    println!();
    let when = |after| {
        if after {
            "after replay"
        } else {
            "during replay"
        }
    };
    println!(
        "parameters: shared_buffers {shared_buffers}, max_wal_size {max_wal_size}, checkpoint_timeout {}, \
         redpanda memory {redpanda_memory}, covering index {}, autovacuum {}, postgres data {}, redpanda data {}",
        checkpoint_timeout.as_deref().unwrap_or("default"),
        when(covering_after),
        when(autovacuum_after),
        pg_data.as_deref().unwrap_or("volume"),
        redpanda_data.as_deref().unwrap_or("volume"),
    );
    if let Some(s) = built {
        println!("covering index built after replay: {s:.1} s");
    }
    if let Some(s) = vacuumed {
        println!(
            "vacuum after replay: {s:.1} s, with replay: {:.1} s",
            all + s
        );
    }

    println!();
    println!(
        "{:>7} {:>10} {:>9} {:>11} {:>14} {:>14}",
        "s", "events/s", "table MB", "indexes MB", "postgres mem", "redpanda mem"
    );
    for w in &windows {
        println!(
            "{:>7.0} {:>10.0} {:>9} {:>11} {:>14} {:>14}",
            w.at, w.rate, w.table_mb, w.indexes_mb, w.postgres, w.redpanda
        );
    }
    if let Some((median, mean, below, lowest)) = dips(&windows) {
        println!(
            "windows: median {median:.0} events/s, mean {mean:.0}, below 80% of median {below:.1}%, lowest {lowest:.0}"
        );
    }

    println!();
    let samples: u64 = waits.values().sum();
    println!("wait events of active consumer backends, 1 s samples: {samples}");
    let mut waits: Vec<_> = waits.into_iter().collect();
    waits.sort_by_key(|w| std::cmp::Reverse(w.1));
    for (wait, n) in waits {
        #[allow(clippy::cast_precision_loss, reason = "report only")]
        let share = n as f64 * 100.0 / samples as f64;
        println!("{wait:<36} {n:>9} {share:>6.1}%");
    }

    println!();
    println!(
        "{:<20} {:<9} {:<10} {:>11} {:>9} {:>11} {:>9} {:>11} {:>12} {:>10} {:>8}",
        "pg_stat_io",
        "object",
        "context",
        "reads",
        "read MB",
        "writes",
        "write MB",
        "extends",
        "hits",
        "evictions",
        "fsyncs"
    );
    for (
        backend,
        object,
        context,
        reads,
        read_mb,
        writes,
        write_mb,
        extends,
        hits,
        evictions,
        fsyncs,
    ) in io
    {
        println!(
            "{backend:<20} {object:<9} {context:<10} {reads:>11} {read_mb:>9} {writes:>11} {write_mb:>9} {extends:>11} {hits:>12} {evictions:>10} {fsyncs:>8}"
        );
    }

    println!();
    println!(
        "{:<36} {:>14} {:>14} {:>7}",
        "index", "blks read", "blks hit", "hit %"
    );
    for (index, read, hit) in indexes {
        #[allow(clippy::cast_precision_loss, reason = "report only")]
        let ratio = hit as f64 * 100.0 / (read + hit).max(1) as f64;
        println!("{index:<36} {read:>14} {hit:>14} {ratio:>6.1}%");
    }

    let (records, fpi, wal_mb, buffers_full) = wal;
    println!();
    println!(
        "pg_stat_wal: {records} records, {fpi} full page images, {wal_mb} MB, buffers full {buffers_full}"
    );
    let (timed, requested, sync) = checkpoints;
    println!("pg_stat_checkpointer: {timed} timed, {requested} requested, sync {sync:.1} s");
    Ok(())
}

async fn sample_waits(
    pool: PgPool,
    mut stop: watch::Receiver<bool>,
) -> Result<BTreeMap<String, u64>, sqlx::Error> {
    let mut tick = tokio::time::interval(Duration::from_secs(1));
    let mut waits = BTreeMap::new();
    loop {
        tokio::select! {
            _ = tick.tick() => {}
            _ = stop.changed() => break,
        }
        for wait in sqlx::query_scalar::<_, String>(WAITS)
            .fetch_all(&pool)
            .await?
        {
            *waits.entry(wait).or_insert(0) += 1;
        }
    }
    Ok(waits)
}

async fn sample_windows(
    pool: PgPool,
    [postgres, redpanda]: [String; 2],
    started: Instant,
    mut stop: watch::Receiver<bool>,
) -> Result<Vec<Window>, sqlx::Error> {
    let mut tick = tokio::time::interval(Duration::from_secs(10));
    tick.set_missed_tick_behavior(MissedTickBehavior::Delay);
    tick.tick().await;
    let (mut windows, mut last_at, mut last_rows) = (Vec::new(), 0.0, 0);
    loop {
        tokio::select! {
            _ = tick.tick() => {}
            _ = stop.changed() => break,
        }
        let (rows, table_mb, indexes_mb): (i64, i64, i64) =
            sqlx::query_as(WINDOW).fetch_one(&pool).await?;
        let at = started.elapsed().as_secs_f64();
        #[allow(clippy::cast_precision_loss, reason = "report only")]
        let rate = (rows - last_rows) as f64 / (at - last_at);
        (last_at, last_rows) = (at, rows);
        let (postgres, redpanda) = tokio::join!(memory(postgres.clone()), memory(redpanda.clone()));
        windows.push(Window {
            at,
            rate,
            table_mb,
            indexes_mb,
            postgres,
            redpanda,
        });
    }
    Ok(windows)
}

async fn memory(container: String) -> String {
    let out = tokio::task::spawn_blocking(move || {
        Command::new("docker")
            .args([
                "stats",
                "--no-stream",
                "--format",
                "{{.MemUsage}}",
                &container,
            ])
            .output()
    })
    .await;
    match out {
        Ok(Ok(o)) if o.status.success() => String::from_utf8_lossy(&o.stdout)
            .split(" / ")
            .next()
            .unwrap_or("?")
            .trim()
            .to_owned(),
        _ => "?".to_owned(),
    }
}

fn kind(k: engine::AttendanceEventKind) -> att::AttendanceEventKind {
    use att::AttendanceEventKind as K;
    use engine::AttendanceEventKind as E;
    match k {
        E::In => K::In,
        E::Out => K::Out,
        E::PrivateOut => K::PrivateOut,
        E::PrivateReturn => K::PrivateReturn,
        E::BusinessOut => K::BusinessOut,
        E::BusinessReturn => K::BusinessReturn,
        E::BreakStart => K::BreakStart,
        E::BreakEnd => K::BreakEnd,
    }
}

async fn produce_attendance(
    producer: &rdkafka::producer::FutureProducer,
    people: u64,
) -> Result<usize, Box<dyn Error>> {
    let mut total = 0;
    let mut pending = Vec::with_capacity(20_000);
    for p in 0..people {
        let person = Uuid::from_u64_pair(2, p).to_string();
        for year in [2024, 2025, 2026] {
            for e in synth::generate(synth::DEFAULT_SEED, p, year).attendance_events {
                let at = Some(prost_types::Timestamp {
                    seconds: e.at.as_second(),
                    nanos: 0,
                });
                let id = Uuid::from_u64_pair(4, total as u64).to_string();
                let flags = if e.uncertain {
                    vec![att::AttendanceFlag::UncertainTime as i32]
                } else {
                    Vec::new()
                };
                let payload = att::AttendanceEvent {
                    id: id.clone(),
                    person_id: person.clone(),
                    kind: kind(e.kind) as i32,
                    at,
                    received_at: at,
                    source: att::AttendanceSource::Kiosk as i32,
                    remote: e.remote,
                    flags,
                    version: 1,
                    ..Default::default()
                }
                .encode_to_vec();
                let record = FutureRecord::to(ATTENDANCE_EVENTS)
                    .key(id.as_bytes())
                    .payload(&payload);
                pending.push(producer.send_result(record).map_err(|(e, _)| e)?);
                total += 1;
                if pending.len() == 20_000 {
                    for delivery in pending.drain(..) {
                        delivery.await?.map_err(|(e, _)| e)?;
                    }
                }
            }
        }
    }
    for delivery in pending {
        delivery.await?.map_err(|(e, _)| e)?;
    }
    Ok(total)
}

fn timestamp(t: jiff::Timestamp) -> Option<prost_types::Timestamp> {
    Some(prost_types::Timestamp {
        seconds: t.as_second(),
        nanos: 0,
    })
}

fn plan_day(d: &engine::DayPlan) -> sch::DayPlan {
    sch::DayPlan {
        date: pb(d.date),
        day_type: match d.day_type {
            engine::DayType::Work => sch::DayType::Work,
            engine::DayType::DayOff => sch::DayType::DayOff,
            engine::DayType::SundayHoliday => sch::DayType::SundayHoliday,
        } as i32,
        shifts: d
            .shifts
            .iter()
            .map(|s| sch::Shift {
                start: timestamp(s.start),
                end: timestamp(s.end),
                break_minutes: s.break_minutes.and_then(|m| i32::try_from(m.0).ok()),
            })
            .collect(),
    }
}

fn absence(a: &engine::Absence, employment: &str, person: &str) -> abs::Absence {
    use engine::AbsenceBehaviour as E;
    let (behaviour, for_date) = match a.behaviour {
        E::AnnualLeave => (abs::AbsenceBehaviour::AnnualLeave, None),
        E::PaidAbsence => (abs::AbsenceBehaviour::PaidAbsence, None),
        E::Sick => (abs::AbsenceBehaviour::Sick, None),
        E::UnpaidAbsence => (abs::AbsenceBehaviour::UnpaidAbsence, None),
        E::Unexcused => (abs::AbsenceBehaviour::Unexcused, None),
        E::TimeOffOvertime1To1 => (abs::AbsenceBehaviour::TimeOffOvertime11, None),
        E::TimeOffOvertime1To1_5 => (abs::AbsenceBehaviour::TimeOffOvertime15, None),
        E::DayOffCompensation { for_date } => {
            (abs::AbsenceBehaviour::DayOffCompensation, pb(for_date))
        }
        E::WorkEquivalent => (abs::AbsenceBehaviour::WorkEquivalent, None),
    };
    let span = match a.span {
        engine::AbsenceSpan::Days(r) => abs::absence::Span::Days(abs::DaySpan {
            from: pb(r.start),
            to: pb(r.end),
        }),
        engine::AbsenceSpan::Hours { start, end } => abs::absence::Span::Hours(abs::HourSpan {
            start: timestamp(start),
            end: timestamp(end),
        }),
    };
    abs::Absence {
        id: a.id.0.to_string(),
        employment_id: employment.to_owned(),
        person_id: person.to_owned(),
        type_id: Uuid::nil().to_string(),
        behaviour: behaviour as i32,
        span: Some(span),
        for_date,
        state: abs::AbsenceState::Approved as i32,
        version: 1,
    }
}

async fn produce_plans_and_absences(
    producer: &rdkafka::producer::FutureProducer,
    people: u64,
) -> Result<(usize, usize), Box<dyn Error>> {
    let (mut plans, mut absences) = (0, 0);
    let mut pending = Vec::with_capacity(20_000);
    for p in 0..people {
        let person = Uuid::from_u64_pair(2, p).to_string();
        let input = synth::generate_years(synth::DEFAULT_SEED, p, 2024..=2026);
        for e in &input.employments {
            let employment = e.id.0.to_string();
            let mut months: BTreeMap<Date, Vec<sch::DayPlan>> = BTreeMap::new();
            for d in &e.plans {
                months
                    .entry(d.date.first_of_month())
                    .or_default()
                    .push(plan_day(d));
            }
            let mut records = Vec::new();
            for (month, days) in months {
                let payload = sch::PlanMonth {
                    employment_id: employment.clone(),
                    person_id: person.clone(),
                    month: pb(month),
                    days,
                    version: 1,
                }
                .encode_to_vec();
                let key = format!("{employment}:{}", month.strftime("%Y-%m"));
                records.push((consumers::PLANS, key, payload));
                plans += 1;
            }
            for a in &e.absences {
                let payload = absence(a, &employment, &person).encode_to_vec();
                records.push((consumers::ABSENCES, a.id.0.to_string(), payload));
                absences += 1;
            }
            for (topic, key, payload) in &records {
                let record = FutureRecord::to(topic).key(key.as_bytes()).payload(payload);
                pending.push(producer.send_result(record).map_err(|(e, _)| e)?);
                if pending.len() == 20_000 {
                    for delivery in pending.drain(..) {
                        delivery.await?.map_err(|(e, _)| e)?;
                    }
                }
            }
        }
    }
    for delivery in pending {
        delivery.await?.map_err(|(e, _)| e)?;
    }
    Ok((plans, absences))
}
