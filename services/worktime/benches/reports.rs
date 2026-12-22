#![allow(clippy::print_stdout, reason = "the report goes to stdout")]

mod common;
#[path = "common/role.rs"]
mod role;

use std::error::Error;
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering};
use std::time::{Duration, Instant};

use adapters::reports;
use engine::DateRange;
use infra::db::PoolSettings;
use object_store::ObjectStoreExt;
use role::{Role, ready};
use testcontainers_modules::testcontainers::core::{IntoContainerPort, WaitFor};
use testcontainers_modules::testcontainers::runners::AsyncRunner;
use testcontainers_modules::testcontainers::{GenericImage, ImageExt};
use uuid::Uuid;

const YEAR: i16 = 2026;
const SCENARIOS: [u64; 3] = [400, 10_000, 100_000];
const API_ADDR: &str = "127.0.0.1:18105";
const WORKER_ADDR: &str = "127.0.0.1:18106";

#[tokio::main]
async fn main() -> Result<(), Box<dyn Error>> {
    let year = DateRange {
        start: jiff::civil::date(YEAR, 1, 1),
        end: jiff::civil::date(YEAR, 12, 31),
    };
    let args: Vec<(u64, DateRange)> = std::env::args()
        .skip(1)
        .filter(|a| a != "--bench")
        .map(|a| scenario(&a, year))
        .collect::<Result<_, _>>()?;
    let scenarios = if args.is_empty() {
        SCENARIOS.iter().map(|&n| (n, year)).collect()
    } else {
        args
    };
    let instance = std::env::var("CLOCKWISE_INSTANCE")?;
    let pool = infra::db::pool(
        &std::env::var("DATABASE_URL")?,
        &PoolSettings::new(2, 0, "0"),
    )?;
    let store = reports::store(&format!("{instance}-worktime"))?;
    let http = reqwest::Client::new();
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
            "--kafka-addr=0.0.0.0:9092".to_owned(),
            format!("--advertise-kafka-addr=127.0.0.1:{kafka_port}"),
        ])
        .start()
        .await?;
    let idp = common::Idp::start().await?;
    common::grant_measures_read(&pool).await?;
    let token = Arc::new(idp.token()?);
    let brokers = format!("127.0.0.1:{kafka_port}");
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
        ],
    )?;
    let worker = Role::start(
        "worker-reports",
        WORKER_ADDR,
        "BENCH_WORKER_CPUS",
        &[
            ("KAFKA_BROKERS", &brokers),
            ("KAFKA_USERNAME", "bench"),
            ("KAFKA_PASSWORD", "bench"),
        ],
    )?;
    ready(&http, API_ADDR).await?;
    ready(&http, WORKER_ADDR).await?;
    common::machine::report();
    let threads =
        std::env::var("WORKTIME_REPORT_THREADS").unwrap_or_else(|_| "cores - 2".to_owned());
    println!(
        "reports — default range year {YEAR}, api and worker-reports as separate processes, report threads: {threads}, cpus: api {}, worker {}, live API probed by 1 client",
        std::env::var("BENCH_API_CPUS").unwrap_or_else(|_| "all".to_owned()),
        std::env::var("BENCH_WORKER_CPUS").unwrap_or_else(|_| "all".to_owned()),
    );

    let mut runs = Vec::new();
    for (people, range) in scenarios {
        let persons: Vec<_> = (0..people).map(synth::person_id).collect();
        let job = Uuid::now_v7();
        let requested = Instant::now();
        reports::enqueue(&pool, job, &persons, range).await?;

        let running = Arc::new(AtomicBool::new(true));
        let probe = {
            let (http, running, token) = (http.clone(), running.clone(), token.clone());
            tokio::spawn(async move {
                let mut latencies = Vec::new();
                let mut failed = 0_u64;
                let mut i: u64 = 1;
                while running.load(Ordering::Relaxed) {
                    i = i
                        .wrapping_mul(6_364_136_223_846_793_005)
                        .wrapping_add(1_442_695_040_888_963_407);
                    let person = synth::person_id((i >> 33) % people).0;
                    let first = jiff::civil::date(YEAR, ((i >> 20) % 12) as i8 + 1, 1);
                    let url = format!(
                        "http://{API_ADDR}/v1/persons/{person}/calculation?from={first}&to={}",
                        first.last_of_month()
                    );
                    let sent = Instant::now();
                    match http.get(&url).bearer_auth(token.as_str()).send().await {
                        Ok(r) if r.status().is_success() => {
                            let _ = r.bytes().await;
                            latencies.push(sent.elapsed());
                        }
                        _ => failed += 1,
                    }
                }
                (latencies, failed)
            })
        };

        let (status, seconds) = loop {
            let (status, seconds): (String, Option<f64>) = sqlx::query_as(
                "SELECT status, extract(epoch FROM finished_at - started_at)::float8
                 FROM report_jobs WHERE id = $1",
            )
            .bind(job)
            .fetch_one(&pool)
            .await?;
            if status == "done" || status == "failed" {
                break (status, seconds.unwrap_or(0.0));
            }
            tokio::time::sleep(Duration::from_millis(50)).await;
        };
        let total = requested.elapsed().as_secs_f64();
        running.store(false, Ordering::Relaxed);
        let (mut latencies, failed) = probe.await?;
        if failed > 0 {
            return Err(format!("{failed} API probes did not return 200").into());
        }
        latencies.sort();
        let p95 = latencies
            .get(latencies.len() * 95 / 100)
            .copied()
            .unwrap_or(Duration::ZERO)
            .as_secs_f64()
            * 1000.0;
        let size_mb = store
            .head(&reports::object_path(job))
            .await
            .map_or(0.0, |m| m.size as f64 / 1_048_576.0);
        println!(
            "{people:>7} people × {}..{}: {seconds:>7.2} s (requested → done {total:.2} s)  {:>7.0} people/s  file {size_mb:>7.1} MB  API p95 during {p95:.1} ms ({} probes)  {status}",
            range.start,
            range.end,
            people as f64 / seconds.max(f64::EPSILON),
            latencies.len(),
        );
        runs.push(format!(
            r#"{{"people":{people},"from":"{}","to":"{}","requested_to_done":{total:.2},"seconds":{seconds:.2},"file_mb":{size_mb:.1},"api_p95_ms":{p95:.1},"status":"{status}"}}"#,
            range.start,
            range.end
        ));
    }
    let (api_mb, worker_mb) = (api.peak_memory_mb(), worker.peak_memory_mb());
    println!("peak memory: api {api_mb} MB, worker-reports {worker_mb} MB");
    println!(
        r#"{{"year":{YEAR},"runs":[{}],"api_peak_mb":{api_mb},"worker_peak_mb":{worker_mb}}}"#,
        runs.join(",")
    );
    Ok(())
}

fn scenario(arg: &str, year: DateRange) -> Result<(u64, DateRange), Box<dyn Error>> {
    let Some((people, range)) = arg.split_once('@') else {
        return Ok((arg.parse()?, year));
    };
    let (start, end) = range
        .split_once("..")
        .ok_or_else(|| format!("scenario {arg}: expected people@from..to"))?;
    Ok((
        people.parse()?,
        DateRange {
            start: start.parse()?,
            end: end.parse()?,
        },
    ))
}
