#![allow(clippy::print_stdout, reason = "the report goes to stdout")]

mod common;
#[path = "common/role.rs"]
mod role;

use std::collections::{BTreeMap, HashSet};
use std::error::Error;
use std::process::Command;
use std::str::FromStr;
use std::sync::Arc;
use std::time::{Duration, Instant};

use adapters::consumers::{
    ATTENDANCE_EVENTS, DEPARTMENTS, EMPLOYMENTS, HOLIDAYS, IDENTITIES, PERSONS, ROLE_ASSIGNMENTS,
    ROLES,
};
use adapters::copies::EmploymentData;
use adapters::proto::clockwise::attendance::v1 as att;
use adapters::proto::clockwise::common::v1 as common_pb;
use adapters::proto::clockwise::organization::v1 as org;
use jiff::civil::{Date, date};
use prost::Message;
use rdkafka::producer::{FutureProducer, FutureRecord};
use role::{Role, ready};
use sqlx::PgPool;
use sqlx::postgres::{PgConnectOptions, PgPoolOptions};
use testcontainers_modules::testcontainers::core::{IntoContainerPort, WaitFor};
use testcontainers_modules::testcontainers::runners::AsyncRunner;
use testcontainers_modules::testcontainers::{GenericImage, ImageExt};
use tokio::sync::watch;
use tokio::time::MissedTickBehavior;
use uuid::Uuid;

const API_ADDR: &str = "127.0.0.1:18107";
const WORKER_ADDR: &str = "127.0.0.1:18108";
const MONITOR: &str = "bench-monitor";
const CONTAINER: &str = "clockwise-runtime-pg";
const COMPOSE_SETTINGS: [(&str, &str); 3] = [
    ("shared_buffers", "2GB"),
    ("effective_cache_size", "4GB"),
    ("max_wal_size", "4GB"),
];
const COMPOSE_MEMORY: &str = "6442450944";
const REDPANDA_MEMORY: &str = "2G";
const YEARS: [i16; 3] = [2024, 2025, 2026];
const REPORT_YEAR: i16 = 2026;
const LIGHT_CLIENTS: [usize; 2] = [1, 16];
const HEAVY_CLIENTS: usize = 32;
const PEAK_PER_SECOND: u32 = 35;
const FRESHNESS_POLL: Duration = Duration::from_millis(5);
const FRESHNESS_LIMIT: Duration = Duration::from_secs(30);
const SPIKE_FACTOR: f64 = 3.0;
const SPIKES_SHOWN: usize = 10;
const ROOT_DEPARTMENT: Uuid = Uuid::from_u128(0xC10C_0000_0000_0000_0000_0000_0000_0001);
const SECOND: &str = "SELECT \
    (SELECT buffers_written FROM pg_stat_checkpointer), \
    (SELECT coalesce(string_agg(DISTINCT relid::regclass::text, ' '), '') FROM pg_stat_progress_vacuum \
     WHERE datname = current_database()), \
    (SELECT coalesce(string_agg(coalesce(wait_event_type || ':' || wait_event, 'CPU'), ' '), '') \
     FROM pg_stat_activity WHERE state = 'active' AND backend_type = 'client backend' \
     AND datname = current_database() AND application_name <> 'bench-monitor')";

#[derive(Clone, Copy, PartialEq, Eq)]
enum Phase {
    Calm,
    Peak,
    Reorganization,
    Heavy,
    Report,
}

impl Phase {
    const ALL: [Self; 5] = [
        Self::Calm,
        Self::Peak,
        Self::Reorganization,
        Self::Heavy,
        Self::Report,
    ];

    fn name(self) -> &'static str {
        match self {
            Self::Calm => "calm",
            Self::Peak => "punch peak 35/s",
            Self::Reorganization => "reorganization + punch peak",
            Self::Heavy => "32 heavy clients (person × year)",
            Self::Report => "report of all people × year",
        }
    }
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum Kind {
    Cold,
    Warm,
    Heavy,
}

struct Request {
    at: f64,
    ms: f64,
    kind: Kind,
}

struct Second {
    at: f64,
    written: i64,
    vacuum: String,
    waits: String,
}

#[derive(Clone)]
struct Ctx {
    http: reqwest::Client,
    token: Arc<String>,
    people: u64,
    producer: FutureProducer,
    pool: PgPool,
    monitor: PgPool,
    seconds: u64,
}

struct Rng(u64);

impl Rng {
    fn below(&mut self, n: u64) -> u64 {
        self.0 ^= self.0 << 13;
        self.0 ^= self.0 >> 7;
        self.0 ^= self.0 << 17;
        self.0 % n
    }
}

fn text(e: impl std::fmt::Display) -> String {
    e.to_string()
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn Error>> {
    let seconds: u64 = std::env::var("BENCH_PHASE_SECONDS").map_or(Ok(60), |s| s.parse())?;
    let instance = std::env::var("CLOCKWISE_INSTANCE")?;
    let url = std::env::var("DATABASE_URL")?;
    let pool = PgPoolOptions::new()
        .max_connections(4)
        .connect(&url)
        .await?;
    let monitor = PgPoolOptions::new()
        .max_connections(4)
        .connect_with(PgConnectOptions::from_str(&url)?.application_name(MONITOR))
        .await?;
    check_postgres(&pool).await?;
    sqlx::query("DELETE FROM consumer_offsets")
        .execute(&pool)
        .await?;
    let people: i64 = sqlx::query_scalar("SELECT count(*) FROM persons_copy")
        .fetch_one(&pool)
        .await?;
    let people = u64::try_from(people)?;
    if people == 0 {
        return Err("no people in the database; run nx run worktime:seed first".into());
    }

    let kafka_port = free_port()?;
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
    let producer = infra::events::producer(&kafka)?;
    for topic in [
        PERSONS,
        EMPLOYMENTS,
        DEPARTMENTS,
        HOLIDAYS,
        IDENTITIES,
        ROLES,
        ROLE_ASSIGNMENTS,
        ATTENDANCE_EVENTS,
    ] {
        let key = Uuid::nil().to_string();
        producer
            .send(
                FutureRecord::to(topic).key(&key).payload(&[] as &[u8]),
                Duration::from_secs(10),
            )
            .await
            .map_err(|(e, _)| e)?;
    }

    let s3_port = free_port()?;
    let (access, secret) = (
        Uuid::now_v7().simple().to_string(),
        Uuid::now_v7().simple().to_string(),
    );
    let _rustfs = GenericImage::new("rustfs/rustfs", "1.0.4")
        .with_mapped_port(s3_port, 9000.tcp())
        .with_env_var("RUSTFS_ACCESS_KEY", &access)
        .with_env_var("RUSTFS_SECRET_KEY", &secret)
        .start()
        .await?;
    let http = reqwest::Client::new();
    create_bucket(s3_port, &access, &secret, &format!("{instance}-worktime")).await?;

    let idp = common::Idp::start().await?;
    common::grant_measures_read(&pool).await?;
    let token = Arc::new(idp.token()?);
    let api = Role::start(
        "api",
        API_ADDR,
        "BENCH_API_CPUS",
        &[
            ("KAFKA_BROKERS", &brokers),
            ("KAFKA_USERNAME", "bench"),
            ("KAFKA_PASSWORD", "bench"),
            ("OIDC_ISSUER", common::ISSUER),
            ("OIDC_AUDIENCE", common::AUDIENCE),
            ("OIDC_JWKS_URL", &idp.jwks_url),
            ("RUST_LOG", "warn"),
        ],
    )?;
    let endpoint = format!("http://127.0.0.1:{s3_port}");
    let worker = Role::start(
        "worker-reports",
        WORKER_ADDR,
        "BENCH_WORKER_CPUS",
        &[
            ("AWS_ENDPOINT", &endpoint),
            ("AWS_ALLOW_HTTP", "true"),
            ("AWS_REGION", "us-east-1"),
            ("AWS_ACCESS_KEY_ID", &access),
            ("AWS_SECRET_ACCESS_KEY", &secret),
            ("RUST_LOG", "warn"),
        ],
    )?;
    ready(&http, API_ADDR).await?;
    ready(&http, WORKER_ADDR).await?;

    common::machine::report();
    println!(
        "runtime — {people} people, years {}–{}, api and worker-reports as separate processes, \
         postgres {CONTAINER} with compose limits, redpanda --memory={REDPANDA_MEMORY}, {seconds} s per run",
        YEARS[0], YEARS[2]
    );
    let ctx = Ctx {
        http,
        token,
        people,
        producer,
        pool,
        monitor,
        seconds,
    };
    for phase in Phase::ALL {
        for clients in LIGHT_CLIENTS {
            run(&ctx, phase, clients).await?;
        }
    }
    println!(
        "peak memory: api {} MB, worker-reports {} MB",
        api.peak_memory_mb(),
        worker.peak_memory_mb()
    );
    Ok(())
}

fn free_port() -> std::io::Result<u16> {
    Ok(std::net::TcpListener::bind("127.0.0.1:0")?
        .local_addr()?
        .port())
}

async fn check_postgres(pool: &PgPool) -> Result<(), Box<dyn Error>> {
    for (name, want) in COMPOSE_SETTINGS {
        let got: String = sqlx::query_scalar("SELECT current_setting($1)")
            .bind(name)
            .fetch_one(pool)
            .await?;
        if got != want {
            return Err(format!("postgres {name} = {got}, compose has {want}").into());
        }
    }
    let container = std::env::var("BENCH_PG_CONTAINER").unwrap_or_else(|_| CONTAINER.to_owned());
    let out = Command::new("docker")
        .args(["inspect", "-f", "{{.HostConfig.Memory}}", &container])
        .output()?;
    let memory = String::from_utf8_lossy(&out.stdout).trim().to_owned();
    if memory != COMPOSE_MEMORY {
        return Err(format!("container {container} memory limit {memory}, compose has 6g").into());
    }
    Ok(())
}

async fn create_bucket(
    port: u16,
    access: &str,
    secret: &str,
    bucket: &str,
) -> Result<(), Box<dyn Error>> {
    let mut code = String::new();
    for _ in 0..300 {
        let out = Command::new("curl")
            .args([
                "-s",
                "-o",
                "/dev/null",
                "-w",
                "%{http_code}",
                "--aws-sigv4",
                "aws:amz:us-east-1:s3",
                "--user",
                &format!("{access}:{secret}"),
                "-X",
                "PUT",
                &format!("http://127.0.0.1:{port}/{bucket}"),
            ])
            .output()?;
        code = String::from_utf8_lossy(&out.stdout).into_owned();
        if code == "200" {
            return Ok(());
        }
        tokio::time::sleep(Duration::from_millis(100)).await;
    }
    Err(format!("creating bucket {bucket}: HTTP {code}").into())
}

async fn run(ctx: &Ctx, phase: Phase, clients: usize) -> Result<(), Box<dyn Error>> {
    let started = Instant::now();
    let deadline = started + Duration::from_secs(ctx.seconds);
    let (stop_tx, stop) = watch::channel(false);
    let sampler = tokio::spawn(sample(ctx.monitor.clone(), started, stop));
    let publisher = matches!(phase, Phase::Peak | Phase::Reorganization)
        .then(|| tokio::spawn(publish(ctx.clone(), deadline)));
    let reorganized =
        (phase == Phase::Reorganization).then(|| tokio::spawn(reorganize(ctx.clone())));
    let reported = (phase == Phase::Report).then(|| tokio::spawn(report(ctx.clone())));
    let heavy = if phase == Phase::Heavy {
        HEAVY_CLIENTS
    } else {
        0
    };
    let mut tasks = Vec::new();
    for c in 0..clients + heavy {
        tasks.push(tokio::spawn(client(
            ctx.clone(),
            c as u64,
            c >= clients,
            started,
            deadline,
        )));
    }
    let mut requests = Vec::new();
    for t in tasks {
        requests.extend(t.await??);
    }
    let freshness = match publisher {
        Some(p) => Some(p.await??),
        None => None,
    };
    let reorganized = match reorganized {
        Some(r) => Some(r.await??),
        None => None,
    };
    let reported = match reported {
        Some(r) => Some(r.await??),
        None => None,
    };
    let _ = stop_tx.send(true);
    let seconds = sampler.await??;

    let elapsed = started.elapsed().as_secs_f64().min(ctx.seconds as f64);
    let light = requests.iter().filter(|r| r.kind != Kind::Heavy).count();
    println!();
    println!(
        "phase {}, {clients} light client(s): {light} light requests, {:.0} req/s",
        phase.name(),
        light as f64 / elapsed
    );
    for (kind, label) in [
        (Kind::Cold, "cold (first read of person × month)"),
        (Kind::Warm, "warm (same person × month again)"),
        (Kind::Heavy, "heavy (person × year)"),
    ] {
        let ms: Vec<f64> = requests
            .iter()
            .filter(|r| r.kind == kind)
            .map(|r| r.ms)
            .collect();
        if !ms.is_empty() {
            println!("  {label:<38} {}", summary(ms));
        }
    }
    if let Some(ms) = freshness {
        println!(
            "  {:<38} {}",
            "freshness (topic ack → row in copy)",
            summary(ms)
        );
    }
    if let Some((count, s)) = reorganized {
        println!("  reorganization: {count} employments caught up in {s:.1} s");
    }
    if let Some(s) = reported {
        println!("  report {} people × {REPORT_YEAR}: {s:.2} s", ctx.people);
    }
    spikes(&requests, &seconds);
    Ok(())
}

fn summary(mut ms: Vec<f64>) -> String {
    ms.sort_by(f64::total_cmp);
    let at = |q: f64| ms[((ms.len() as f64 * q) as usize).min(ms.len() - 1)];
    format!(
        "p50 {:>7.1}  p95 {:>7.1}  p99 {:>7.1}  max {:>7.1} ms  ({})",
        at(0.50),
        at(0.95),
        at(0.99),
        ms[ms.len() - 1],
        ms.len()
    )
}

fn spikes(requests: &[Request], seconds: &[Second]) {
    let mut maxima: BTreeMap<u64, f64> = BTreeMap::new();
    for r in requests.iter().filter(|r| r.kind != Kind::Heavy) {
        let m = maxima.entry(r.at as u64).or_insert(0.0);
        *m = m.max(r.ms);
    }
    let mut sorted: Vec<f64> = maxima.values().copied().collect();
    if sorted.is_empty() {
        return;
    }
    sorted.sort_by(f64::total_cmp);
    let median = sorted[sorted.len() / 2];
    let mut found: Vec<(u64, f64)> = maxima
        .into_iter()
        .filter(|(_, m)| *m > median * SPIKE_FACTOR)
        .collect();
    println!(
        "  spikes (1 s windows with light max > {SPIKE_FACTOR} × median of maxima {median:.1} ms): {}",
        found.len()
    );
    found.sort_by(|a, b| b.1.total_cmp(&a.1));
    for (second, max) in found.into_iter().take(SPIKES_SHOWN) {
        let around: Vec<&Second> = seconds
            .iter()
            .filter(|s| s.at >= second as f64 && s.at < second as f64 + 2.0)
            .collect();
        let written: i64 = around.iter().map(|s| s.written).sum();
        let vacuum: HashSet<&str> = around
            .iter()
            .flat_map(|s| s.vacuum.split_whitespace())
            .collect();
        let mut waits: BTreeMap<&str, u32> = BTreeMap::new();
        for w in around.iter().flat_map(|s| s.waits.split_whitespace()) {
            *waits.entry(w).or_insert(0) += 1;
        }
        let waits: Vec<String> = waits.into_iter().map(|(w, n)| format!("{w}×{n}")).collect();
        let mut vacuum: Vec<&str> = vacuum.into_iter().collect();
        vacuum.sort_unstable();
        println!(
            "    at {second:>4} s: max {max:>7.1} ms | checkpoint buffers written {written} | autovacuum [{}] | waits [{}]",
            vacuum.join(" "),
            waits.join(" ")
        );
    }
}

async fn sample(
    pool: PgPool,
    started: Instant,
    mut stop: watch::Receiver<bool>,
) -> Result<Vec<Second>, String> {
    let mut tick = tokio::time::interval(Duration::from_secs(1));
    tick.set_missed_tick_behavior(MissedTickBehavior::Delay);
    let mut seconds = Vec::new();
    let mut last: Option<i64> = None;
    loop {
        tokio::select! {
            _ = tick.tick() => {}
            _ = stop.changed() => break,
        }
        let (written, vacuum, waits): (i64, String, String) = sqlx::query_as(SECOND)
            .fetch_one(&pool)
            .await
            .map_err(text)?;
        seconds.push(Second {
            at: started.elapsed().as_secs_f64() - 1.0,
            written: last.map_or(0, |l| written - l),
            vacuum,
            waits,
        });
        last = Some(written);
    }
    Ok(seconds)
}

async fn client(
    ctx: Ctx,
    seed: u64,
    heavy: bool,
    started: Instant,
    deadline: Instant,
) -> Result<Vec<Request>, String> {
    let mut rng = Rng(0x9E37_79B9_7F4A_7C15 ^ (seed + 1) ^ started.elapsed().as_nanos() as u64);
    let mut out = Vec::new();
    while Instant::now() < deadline {
        let person = synth::person_id(rng.below(ctx.people)).0;
        let year = YEARS[rng.below(YEARS.len() as u64) as usize];
        if heavy {
            let (from, to) = (date(year, 1, 1), date(year, 12, 31));
            out.push(get(&ctx, started, person, from, to, Kind::Heavy).await?);
        } else {
            let first = date(year, rng.below(12) as i8 + 1, 1);
            let last = first.last_of_month();
            out.push(get(&ctx, started, person, first, last, Kind::Cold).await?);
            out.push(get(&ctx, started, person, first, last, Kind::Warm).await?);
        }
    }
    Ok(out)
}

async fn get(
    ctx: &Ctx,
    started: Instant,
    person: Uuid,
    from: Date,
    to: Date,
    kind: Kind,
) -> Result<Request, String> {
    let url = format!("http://{API_ADDR}/v1/persons/{person}/calculation?from={from}&to={to}");
    let sent = Instant::now();
    let response = ctx
        .http
        .get(&url)
        .bearer_auth(ctx.token.as_str())
        .send()
        .await
        .map_err(text)?;
    let status = response.status();
    let _ = response.bytes().await.map_err(text)?;
    if !status.is_success() {
        return Err(format!("{url}: HTTP {status}"));
    }
    Ok(Request {
        at: sent.duration_since(started).as_secs_f64(),
        ms: sent.elapsed().as_secs_f64() * 1000.0,
        kind,
    })
}

async fn publish(ctx: Ctx, deadline: Instant) -> Result<Vec<f64>, String> {
    let mut tick = tokio::time::interval(Duration::from_secs(1) / PEAK_PER_SECOND);
    tick.set_missed_tick_behavior(MissedTickBehavior::Delay);
    let mut rng = Rng(0x2545_F491_4F6C_DD1D);
    let mut probes = Vec::new();
    let mut n: u32 = 0;
    while Instant::now() < deadline {
        tick.tick().await;
        let id = Uuid::now_v7();
        let person = synth::person_id(rng.below(ctx.people)).0;
        let now = jiff::Timestamp::now();
        let at = Some(prost_types::Timestamp {
            seconds: now.as_second(),
            nanos: 0,
        });
        let payload = att::AttendanceEvent {
            id: id.to_string(),
            person_id: person.to_string(),
            kind: if n.is_multiple_of(2) {
                att::AttendanceEventKind::In
            } else {
                att::AttendanceEventKind::Out
            } as i32,
            at,
            received_at: at,
            source: att::AttendanceSource::Kiosk as i32,
            version: 1,
            ..Default::default()
        }
        .encode_to_vec();
        let key = id.to_string();
        ctx.producer
            .send(
                FutureRecord::to(ATTENDANCE_EVENTS)
                    .key(&key)
                    .payload(&payload),
                Duration::from_secs(10),
            )
            .await
            .map_err(|(e, _)| text(e))?;
        if n.is_multiple_of(PEAK_PER_SECOND) {
            probes.push(tokio::spawn(visible(ctx.monitor.clone(), id)));
        }
        n += 1;
    }
    let mut ms = Vec::new();
    for p in probes {
        ms.push(p.await.map_err(text)??);
    }
    Ok(ms)
}

async fn visible(pool: PgPool, id: Uuid) -> Result<f64, String> {
    let acked = Instant::now();
    loop {
        let found: bool = sqlx::query_scalar(
            "SELECT EXISTS (SELECT 1 FROM attendance_events_copy WHERE id = $1)",
        )
        .bind(id)
        .fetch_one(&pool)
        .await
        .map_err(text)?;
        if found {
            return Ok(acked.elapsed().as_secs_f64() * 1000.0);
        }
        if acked.elapsed() > FRESHNESS_LIMIT {
            return Err(format!(
                "attendance event {id} not in the copy after {FRESHNESS_LIMIT:?}"
            ));
        }
        tokio::time::sleep(FRESHNESS_POLL).await;
    }
}

async fn reorganize(ctx: Ctx) -> Result<(usize, f64), String> {
    let departments: Vec<Uuid> =
        sqlx::query_scalar("SELECT id FROM departments_copy WHERE id <> $1 ORDER BY id")
            .bind(ROOT_DEPARTMENT)
            .fetch_all(&ctx.pool)
            .await
            .map_err(text)?;
    let rows: Vec<(Uuid, Uuid, serde_json::Value)> =
        sqlx::query_as("SELECT id, person_id, data FROM employments_copy ORDER BY id")
            .fetch_all(&ctx.pool)
            .await
            .map_err(text)?;
    let version: i64 = sqlx::query_scalar("SELECT max(version) + 1 FROM employments_copy")
        .fetch_one(&ctx.pool)
        .await
        .map_err(text)?;
    let today = jiff::ZonedDateTime::now().date();
    let mut messages = Vec::with_capacity(rows.len());
    for (i, (id, person, data)) in rows.into_iter().enumerate() {
        let data: EmploymentData = serde_json::from_value(data).map_err(text)?;
        let mut department: Vec<org::DepartmentEntry> = data
            .department
            .0
            .iter()
            .filter(|v| v.from < today)
            .map(|v| org::DepartmentEntry {
                from: pb(v.from),
                department_id: v.value.to_string(),
            })
            .collect();
        department.push(org::DepartmentEntry {
            from: pb(today),
            department_id: departments[i % departments.len()].to_string(),
        });
        let start = data.fte.0.first().map_or(today, |v| v.from);
        let employment = org::Employment {
            id: id.to_string(),
            person_id: person.to_string(),
            start_date: pb(start),
            end_date: data.fte.0.last().and_then(|v| v.until).and_then(pb),
            department,
            fte: data
                .fte
                .0
                .iter()
                .map(|v| org::FteEntry {
                    from: pb(v.from),
                    fte: Some(common_pb::Fte {
                        numerator: v.value.numerator() as i32,
                        denominator: v.value.denominator() as i32,
                    }),
                })
                .collect(),
            full_time_norm: data
                .full_time_norm
                .0
                .iter()
                .map(|v| org::FullTimeNormEntry {
                    from: pb(v.from),
                    daily_minutes: v.value.daily.0 as i32,
                    weekly_minutes: v.value.weekly.0 as i32,
                })
                .collect(),
            additional_hours_threshold: data
                .additional_hours_threshold
                .0
                .iter()
                .map(|v| org::ThresholdEntry {
                    from: pb(v.from),
                    minutes: v.value.map(|m| m.0 as i32),
                })
                .collect(),
            version,
        };
        messages.push((id.to_string(), employment.encode_to_vec()));
    }
    let started = Instant::now();
    let mut pending = Vec::with_capacity(10_000);
    for (key, payload) in &messages {
        pending.push(
            ctx.producer
                .send_result(FutureRecord::to(EMPLOYMENTS).key(key).payload(payload))
                .map_err(|(e, _)| text(e))?,
        );
        if pending.len() == 10_000 {
            for delivery in pending.drain(..) {
                delivery.await.map_err(text)?.map_err(|(e, _)| text(e))?;
            }
        }
    }
    for delivery in pending {
        delivery.await.map_err(text)?.map_err(|(e, _)| text(e))?;
    }
    loop {
        let done: i64 =
            sqlx::query_scalar("SELECT count(*) FROM employments_copy WHERE version >= $1")
                .bind(version)
                .fetch_one(&ctx.monitor)
                .await
                .map_err(text)?;
        if usize::try_from(done).map_err(text)? >= messages.len() {
            return Ok((messages.len(), started.elapsed().as_secs_f64()));
        }
        tokio::time::sleep(Duration::from_millis(100)).await;
    }
}

fn pb(d: Date) -> Option<common_pb::Date> {
    Some(common_pb::Date {
        year: i32::from(d.year()),
        month: i32::from(d.month()),
        day: i32::from(d.day()),
    })
}

async fn report(ctx: Ctx) -> Result<f64, String> {
    let persons: Vec<_> = (0..ctx.people).map(synth::person_id).collect();
    let job = Uuid::now_v7();
    let year = engine::DateRange {
        start: date(REPORT_YEAR, 1, 1),
        end: date(REPORT_YEAR, 12, 31),
    };
    adapters::reports::enqueue(&ctx.pool, job, &persons, year)
        .await
        .map_err(text)?;
    loop {
        let (status, seconds): (String, Option<f64>) = sqlx::query_as(
            "SELECT status, extract(epoch FROM finished_at - started_at)::float8
             FROM report_jobs WHERE id = $1",
        )
        .bind(job)
        .fetch_one(&ctx.monitor)
        .await
        .map_err(text)?;
        match status.as_str() {
            "done" => return Ok(seconds.unwrap_or(0.0)),
            "failed" => return Err(format!("report job {job} failed")),
            _ => tokio::time::sleep(Duration::from_millis(200)).await,
        }
    }
}
