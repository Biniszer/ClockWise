#![allow(clippy::print_stdout, reason = "the report goes to stdout")]

mod common;

use std::error::Error;
use std::sync::Arc;
use std::time::{Duration, Instant};

use infra::db::PoolSettings;
use tokio::sync::Mutex;

const YEAR: i16 = 2026;
const CLIENTS: [usize; 3] = [1, 16, 64];

struct Rng(u64);

impl Rng {
    fn below(&mut self, n: u64) -> u64 {
        self.0 ^= self.0 << 13;
        self.0 ^= self.0 >> 7;
        self.0 ^= self.0 << 17;
        self.0 % n
    }
}

#[tokio::main]
async fn main() -> Result<(), Box<dyn Error>> {
    let args: Vec<usize> = std::env::args()
        .skip(1)
        .filter(|a| a != "--bench")
        .map(|a| a.parse())
        .collect::<Result<_, _>>()?;
    let clients = if args.is_empty() {
        CLIENTS.to_vec()
    } else {
        args
    };
    let seconds: u64 = std::env::var("BENCH_SECONDS").map_or(Ok(20), |s| s.parse())?;
    let pool = infra::db::pool(
        &std::env::var("DATABASE_URL")?,
        &PoolSettings::new(16, "2s"),
    )?;
    let people: i64 = sqlx::query_scalar("SELECT count(*) FROM persons_copy")
        .fetch_one(&pool)
        .await?;
    let people = u64::try_from(people)?;
    if people == 0 {
        return Err("no people in the database; run nx run worktime:seed first".into());
    }

    let idp = common::Idp::start().await?;
    common::grant_measures_read(&pool).await?;
    let token = Arc::new(idp.token()?);
    let resolve_pool = pool.clone();
    let resolve: infra::auth::Resolver = Arc::new(move |subject: String| {
        let pool = resolve_pool.clone();
        Box::pin(async move {
            adapters::copies::person_by_subject(&pool, &subject)
                .await
                .map(|p| p.map(|p| p.0))
                .map_err(|e| e.to_string())
        })
    });
    let auth = Arc::new(infra::auth::Authenticator::new(
        common::ISSUER,
        common::AUDIENCE,
        &idp.jwks_url,
        resolve,
    ));
    let router = adapters::http::router(pool).layer(axum::middleware::from_fn_with_state(
        auth,
        infra::auth::middleware,
    ));
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await?;
    let addr = listener.local_addr()?;
    tokio::spawn(axum::serve(listener, router).into_future());
    let http = reqwest::Client::new();
    common::machine::report();
    println!(
        "live calculation — {people} people in the database, 1 person × month per request, JWT + permission check, {seconds} s per run"
    );

    let mut runs = Vec::new();
    for n in clients {
        let latencies = Arc::new(Mutex::new(Vec::new()));
        let errors = Arc::new(Mutex::new(0_u64));
        let deadline = Instant::now() + Duration::from_secs(seconds);
        let started = Instant::now();
        let mut tasks = Vec::new();
        for c in 0..n {
            let (http, latencies, errors, token) = (
                http.clone(),
                latencies.clone(),
                errors.clone(),
                token.clone(),
            );
            tasks.push(tokio::spawn(async move {
                let mut rng = Rng(0x9E37_79B9_7F4A_7C15 ^ (c as u64 + 1));
                let mut own = Vec::new();
                let mut failed = 0;
                while Instant::now() < deadline {
                    let person = synth::person_id(rng.below(people)).0;
                    let month = rng.below(12) as i8 + 1;
                    let first = jiff::civil::date(YEAR, month, 1);
                    let last = first.last_of_month();
                    let url = format!(
                        "http://{addr}/v1/persons/{person}/calculation?from={first}&to={last}"
                    );
                    let sent = Instant::now();
                    match http.get(&url).bearer_auth(token.as_str()).send().await {
                        Ok(r) if r.status().is_success() => {
                            let _ = r.bytes().await;
                            own.push(sent.elapsed());
                        }
                        _ => failed += 1,
                    }
                }
                latencies.lock().await.extend(own);
                *errors.lock().await += failed;
            }));
        }
        for t in tasks {
            t.await?;
        }
        let elapsed = started.elapsed().as_secs_f64();
        let mut l = latencies.lock().await.clone();
        l.sort();
        let at = |q: f64| {
            l.get(((l.len() as f64 * q) as usize).min(l.len().saturating_sub(1)))
                .map_or(0.0, |d| d.as_secs_f64() * 1000.0)
        };
        let (p50, p95, p99) = (at(0.50), at(0.95), at(0.99));
        let rps = l.len() as f64 / elapsed;
        let errors = *errors.lock().await;
        println!(
            "{n:>3} clients: {:>7} requests, {rps:>7.0} req/s, p50 {p50:>6.1} ms, p95 {p95:>6.1} ms, p99 {p99:>6.1} ms, {errors} errors",
            l.len()
        );
        runs.push(format!(
            r#"{{"clients":{n},"requests":{},"rps":{rps:.0},"p50_ms":{p50:.1},"p95_ms":{p95:.1},"p99_ms":{p99:.1},"errors":{errors}}}"#,
            l.len()
        ));
        if errors > 0 {
            return Err(format!("{errors} requests did not return 200").into());
        }
    }
    println!(
        r#"{{"people":{people},"seconds":{seconds},"runs":[{}]}}"#,
        runs.join(",")
    );
    Ok(())
}
