#![forbid(unsafe_code)]

use std::process::ExitCode;

use anyhow::Context as _;
use infra::config::Config;
use infra::db::PoolSettings;

const SERVICE: &str = "worktime";

fn main() -> ExitCode {
    let args: Vec<String> = std::env::args().skip(1).collect();
    if args == ["openapi"] {
        return match adapters::http::openapi().to_yaml() {
            Ok(yaml) => match std::io::Write::write_all(&mut std::io::stdout(), yaml.as_bytes()) {
                Ok(()) => ExitCode::SUCCESS,
                Err(e) => {
                    eprintln!("{e}");
                    ExitCode::FAILURE
                }
            },
            Err(e) => {
                eprintln!("{e}");
                ExitCode::FAILURE
            }
        };
    }
    let role = match args.as_slice() {
        [r] if matches!(r.as_str(), "api" | "migrate" | "worker-reports") => r.clone(),
        _ => {
            eprintln!("usage: worktime api|migrate|worker-reports|openapi");
            return ExitCode::from(2);
        }
    };
    let config = match Config::from_env(SERVICE, ":8105") {
        Ok(c) => c,
        Err(e) => {
            eprintln!("{e}");
            return ExitCode::FAILURE;
        }
    };
    let result = tokio::runtime::Runtime::new()
        .context("start tokio runtime")
        .and_then(|rt| {
            rt.block_on(async {
                match role.as_str() {
                    "migrate" => migrate(config).await,
                    "worker-reports" => worker_reports(config).await,
                    _ => api(config).await,
                }
            })
        });
    match result {
        Ok(()) => ExitCode::SUCCESS,
        Err(e) => {
            eprintln!("{e:#}");
            ExitCode::FAILURE
        }
    }
}

async fn api(config: Config) -> anyhow::Result<()> {
    let env = required(&[
        "KAFKA_BROKERS",
        "OIDC_ISSUER",
        "OIDC_AUDIENCE",
        "OIDC_JWKS_URL",
    ])?;
    let brokers = env[0].clone();
    let telemetry =
        infra::telemetry::init(SERVICE, &config.instance, config.otlp_endpoint.as_deref())?;
    let settings = PoolSettings::from_env(SERVICE, PoolSettings::new(16, "2s"))?;
    let pool = infra::db::pool(&config.database_url, &settings).context("database pool")?;
    let (stop_tx, stop) = tokio::sync::watch::channel(false);
    let (copies, consumers) = adapters::consumers::start(&pool, &brokers, &stop);
    let mut checks = vec![infra::health::database(pool.clone())];
    checks.extend(copies);
    let resolve_pool = pool.clone();
    let resolve: infra::auth::Resolver = std::sync::Arc::new(move |subject: String| {
        let pool = resolve_pool.clone();
        Box::pin(async move {
            adapters::copies::person_by_subject(&pool, &subject)
                .await
                .map(|p| p.map(|p| p.0))
                .map_err(|e| e.to_string())
        })
    });
    let auth = std::sync::Arc::new(infra::auth::Authenticator::new(
        &env[1], &env[2], &env[3], resolve,
    ));
    let api = adapters::http::router(pool).layer(axum::middleware::from_fn_with_state(
        auth,
        infra::auth::middleware,
    ));
    let router = infra::server::layers(infra::health::router(checks).merge(api));

    let listener = tokio::net::TcpListener::bind(config.http_addr)
        .await
        .with_context(|| format!("listen {}", config.http_addr))?;
    tracing::info!(addr = %config.http_addr, instance = %config.instance, "listening");
    let result = infra::server::serve(
        listener,
        router,
        async move {
            infra::server::shutdown_signal().await;
            let _ = stop_tx.send(true);
        },
        config.shutdown_timeout,
    )
    .await;
    for consumer in consumers {
        let _ = consumer.await;
    }
    tracing::info!("stopped");
    telemetry.shutdown();
    result.context("serve")
}

async fn migrate(config: Config) -> anyhow::Result<()> {
    let pool = infra::db::pool(&config.database_url, &PoolSettings::new(1, "0"))
        .context("database pool")?;
    adapters::MIGRATOR.run(&pool).await.context("migrate")?;
    Ok(())
}

const STALE_JOB: std::time::Duration = std::time::Duration::from_secs(30 * 60);
const IDLE_POLL: std::time::Duration = std::time::Duration::from_secs(1);

async fn worker_reports(config: Config) -> anyhow::Result<()> {
    let report_threads = report_threads()?;
    let telemetry =
        infra::telemetry::init(SERVICE, &config.instance, config.otlp_endpoint.as_deref())?;
    let settings = PoolSettings::from_env(SERVICE, PoolSettings::new(4, "120s"))?;
    let pool = infra::db::pool(&config.database_url, &settings).context("database pool")?;
    let store = std::sync::Arc::new(
        adapters::reports::store(&format!("{}-{SERVICE}", config.instance))
            .context("S3 store (AWS_ENDPOINT, AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY)")?,
    );
    let threads = std::sync::Arc::new(
        rayon::ThreadPoolBuilder::new()
            .num_threads(report_threads)
            .build()?,
    );
    let health = infra::server::layers(infra::health::router(vec![infra::health::database(
        pool.clone(),
    )]));
    let listener = tokio::net::TcpListener::bind(config.http_addr)
        .await
        .with_context(|| format!("listen {}", config.http_addr))?;
    let (stop_tx, mut stop) = tokio::sync::watch::channel(false);
    let server = tokio::spawn(infra::server::serve(
        listener,
        health,
        async move {
            infra::server::shutdown_signal().await;
            let _ = stop_tx.send(true);
        },
        config.shutdown_timeout,
    ));
    tracing::info!(addr = %config.http_addr, instance = %config.instance, "worker-reports started");
    while !*stop.borrow() {
        let processed = async {
            adapters::reports::requeue_stale(&pool, STALE_JOB).await?;
            adapters::reports::process_next(&pool, &store, &threads).await
        }
        .await;
        match processed {
            Ok(Some(job)) => tracing::info!(%job, "report processed"),
            Ok(None) => {
                tokio::select! {
                    () = tokio::time::sleep(IDLE_POLL) => {}
                    _ = stop.changed() => {}
                }
            }
            Err(e) => {
                tracing::error!(error = %e, "report queue");
                tokio::time::sleep(IDLE_POLL).await;
            }
        }
    }
    let result = server.await.context("health server")?;
    tracing::info!("stopped");
    telemetry.shutdown();
    result.context("serve")
}

fn report_threads() -> anyhow::Result<usize> {
    match std::env::var("WORKTIME_REPORT_THREADS") {
        Ok(v) => v
            .trim()
            .parse::<usize>()
            .ok()
            .filter(|n| *n > 0)
            .with_context(|| format!("WORKTIME_REPORT_THREADS: {v:?} is not a positive integer")),
        Err(_) => Ok(std::thread::available_parallelism()?
            .get()
            .saturating_sub(2)
            .max(1)),
    }
}

fn required(names: &[&str]) -> anyhow::Result<Vec<String>> {
    let values: Vec<String> = names
        .iter()
        .map(|n| std::env::var(n).unwrap_or_default().trim().to_owned())
        .collect();
    let missing: Vec<String> = names
        .iter()
        .zip(&values)
        .filter(|(_, v)| v.is_empty())
        .map(|(n, _)| format!("{n}: required"))
        .collect();
    if missing.is_empty() {
        Ok(values)
    } else {
        anyhow::bail!("invalid configuration:\n{}", missing.join("\n"))
    }
}
