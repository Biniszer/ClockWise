#![allow(clippy::print_stdout, reason = "the report goes to stdout")]

use std::error::Error;
use std::process::{Child, Command};
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering};
use std::time::{Duration, Instant};

use adapters::reports;
use engine::DateRange;
use infra::db::PoolSettings;
use object_store::ObjectStoreExt;
use uuid::Uuid;

const YEAR: i16 = 2026;
const SCENARIOS: [u64; 3] = [400, 10_000, 100_000];
const API_ADDR: &str = "127.0.0.1:18105";
const WORKER_ADDR: &str = "127.0.0.1:18106";

struct Role(Child);

impl Role {
    fn start(role: &str, addr: &str) -> std::io::Result<Self> {
        Ok(Self(
            Command::new(env!("CARGO_BIN_EXE_worktime"))
                .arg(role)
                .env("HTTP_ADDR", addr)
                .env_remove("OTEL_EXPORTER_OTLP_ENDPOINT")
                .spawn()?,
        ))
    }

    fn peak_memory_mb(&self) -> u64 {
        std::fs::read_to_string(format!("/proc/{}/status", self.0.id()))
            .ok()
            .and_then(|s| {
                s.lines()
                    .find(|l| l.starts_with("VmHWM:"))
                    .and_then(|l| l.split_whitespace().nth(1)?.parse::<u64>().ok())
            })
            .map_or(0, |kb| kb / 1024)
    }
}

impl Drop for Role {
    fn drop(&mut self) {
        let _ = self.0.kill();
        let _ = self.0.wait();
    }
}

async fn ready(http: &reqwest::Client, addr: &str) -> Result<(), Box<dyn Error>> {
    for _ in 0..100 {
        if let Ok(r) = http.get(format!("http://{addr}/readyz")).send().await
            && r.status().is_success()
        {
            return Ok(());
        }
        tokio::time::sleep(Duration::from_millis(100)).await;
    }
    Err(format!("{addr} not ready").into())
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn Error>> {
    let args: Vec<u64> = std::env::args()
        .skip(1)
        .filter(|a| a != "--bench")
        .map(|a| a.parse())
        .collect::<Result<_, _>>()?;
    let scenarios = if args.is_empty() {
        SCENARIOS.to_vec()
    } else {
        args
    };
    let instance = std::env::var("CLOCKWISE_INSTANCE")?;
    let pool = infra::db::pool(&std::env::var("DATABASE_URL")?, &PoolSettings::new(2, "0"))?;
    let store = reports::store(&format!("{instance}-worktime"))?;
    let http = reqwest::Client::new();
    let api = Role::start("api", API_ADDR)?;
    let worker = Role::start("worker-reports", WORKER_ADDR)?;
    ready(&http, API_ADDR).await?;
    ready(&http, WORKER_ADDR).await?;
    let year = DateRange {
        start: jiff::civil::date(YEAR, 1, 1),
        end: jiff::civil::date(YEAR, 12, 31),
    };
    let threads =
        std::env::var("WORKTIME_REPORT_THREADS").unwrap_or_else(|_| "cores - 2".to_owned());
    println!(
        "reports — year {YEAR}, api and worker-reports as separate processes, report threads: {threads}, live API probed by 1 client"
    );

    let mut runs = Vec::new();
    for people in scenarios {
        let persons: Vec<_> = (0..people).map(synth::person_id).collect();
        let job = Uuid::now_v7();
        reports::enqueue(&pool, job, &persons, year).await?;

        let running = Arc::new(AtomicBool::new(true));
        let probe = {
            let (http, running) = (http.clone(), running.clone());
            tokio::spawn(async move {
                let mut latencies = Vec::new();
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
                    if let Ok(r) = http.get(&url).send().await {
                        let _ = r.bytes().await;
                        latencies.push(sent.elapsed());
                    }
                }
                latencies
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
        running.store(false, Ordering::Relaxed);
        let mut latencies = probe.await?;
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
            "{people:>7} people × year: {seconds:>7.2} s  {:>7.0} people/s  file {size_mb:>7.1} MB  API p95 during {p95:.1} ms ({} probes)  {status}",
            people as f64 / seconds.max(f64::EPSILON),
            latencies.len(),
        );
        runs.push(format!(
            r#"{{"people":{people},"seconds":{seconds:.2},"file_mb":{size_mb:.1},"api_p95_ms":{p95:.1},"status":"{status}"}}"#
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
