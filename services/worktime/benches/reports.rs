#![allow(clippy::print_stdout, reason = "the report goes to stdout")]

use std::error::Error;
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

fn peak_memory_mb() -> u64 {
    std::fs::read_to_string("/proc/self/status")
        .ok()
        .and_then(|s| {
            s.lines()
                .find(|l| l.starts_with("VmHWM:"))
                .and_then(|l| l.split_whitespace().nth(1)?.parse::<u64>().ok())
        })
        .map_or(0, |kb| kb / 1024)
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
    let url = std::env::var("DATABASE_URL")?;
    let bucket = std::env::var("BENCH_BUCKET").unwrap_or_else(|_| "dev-worktime".to_owned());
    let worker_pool = infra::db::pool(&url, &PoolSettings::new(4, "120s"))?;
    let api_pool = infra::db::pool(&url, &PoolSettings::new(16, "2s"))?;
    let store = Arc::new(reports::store(&bucket)?);
    let threads = Arc::new(
        rayon::ThreadPoolBuilder::new()
            .num_threads(std::thread::available_parallelism()?.get())
            .build()?,
    );
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await?;
    let addr = listener.local_addr()?;
    tokio::spawn(axum::serve(listener, adapters::http::router(api_pool)).into_future());
    let http = reqwest::Client::new();
    let year = DateRange {
        start: jiff::civil::date(YEAR, 1, 1),
        end: jiff::civil::date(YEAR, 12, 31),
    };
    println!(
        "reports — year {YEAR}, batches of {}, {} threads, live API probed by 1 client",
        reports::BATCH,
        threads.current_num_threads()
    );

    let mut runs = Vec::new();
    for people in scenarios {
        let persons: Vec<_> = (0..people).map(synth::person_id).collect();
        let job = Uuid::now_v7();
        reports::enqueue(&worker_pool, job, &persons, year).await?;

        let running = Arc::new(AtomicBool::new(true));
        let probe = {
            let (http, running) = (http.clone(), running.clone());
            tokio::spawn(async move {
                let mut latencies = Vec::new();
                let mut i: u64 = 0;
                while running.load(Ordering::Relaxed) {
                    i = i
                        .wrapping_mul(6_364_136_223_846_793_005)
                        .wrapping_add(1_442_695_040_888_963_407);
                    let person = synth::person_id((i >> 33) % people).0;
                    let month = ((i >> 20) % 12) as i8 + 1;
                    let first = jiff::civil::date(YEAR, month, 1);
                    let url = format!(
                        "http://{addr}/v1/persons/{person}/calculation?from={first}&to={}",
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

        let started = Instant::now();
        let processed = reports::process_next(&worker_pool, &store, &threads).await?;
        let seconds = started.elapsed().as_secs_f64();
        running.store(false, Ordering::Relaxed);
        let mut latencies = probe.await?;
        latencies.sort();
        let p95 = latencies
            .get(latencies.len() * 95 / 100)
            .copied()
            .unwrap_or(Duration::ZERO)
            .as_secs_f64()
            * 1000.0;
        let (status,): (String,) = sqlx::query_as("SELECT status FROM report_jobs WHERE id = $1")
            .bind(job)
            .fetch_one(&worker_pool)
            .await?;
        let size = store.head(&reports::object_path(job)).await?.size;
        let size_mb = size as f64 / 1_048_576.0;
        println!(
            "{people:>7} people × year: {seconds:>7.2} s  {:>7.0} people/s  file {size_mb:>8.1} MB  API p95 during {p95:.1} ms ({} probes)  status {status}{}",
            people as f64 / seconds,
            latencies.len(),
            if processed == Some(job) {
                ""
            } else {
                " (another job ran)"
            },
        );
        runs.push(format!(
            r#"{{"people":{people},"seconds":{seconds:.2},"file_mb":{size_mb:.1},"api_p95_ms":{p95:.1},"status":"{status}"}}"#
        ));
    }
    let peak = peak_memory_mb();
    println!("peak memory {peak} MB");
    println!(
        r#"{{"year":{YEAR},"runs":[{}],"peak_memory_mb":{peak}}}"#,
        runs.join(",")
    );
    Ok(())
}
