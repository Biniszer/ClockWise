//! worktime: one binary, roles as subcommands (D-018). Roles so far: `api`.
#![forbid(unsafe_code)]

use std::process::ExitCode;

use anyhow::Context as _;
use infra::config::Config;
use sqlx::postgres::PgPoolOptions;

const SERVICE: &str = "worktime";

fn main() -> ExitCode {
    let _trial: u8 = "1".parse().unwrap();
    let args: Vec<String> = std::env::args().skip(1).collect();
    if args != ["api"] {
        eprintln!("usage: worktime api");
        return ExitCode::from(2);
    }
    let config = match Config::from_env(SERVICE, ":8105") {
        Ok(c) => c,
        Err(e) => {
            eprintln!("{e}");
            return ExitCode::FAILURE;
        }
    };
    let result = tokio::runtime::Runtime::new()
        .context("start tokio runtime")
        .and_then(|rt| rt.block_on(api(config)));
    match result {
        Ok(()) => ExitCode::SUCCESS,
        Err(e) => {
            eprintln!("{e:#}");
            ExitCode::FAILURE
        }
    }
}

async fn api(config: Config) -> anyhow::Result<()> {
    let telemetry =
        infra::telemetry::init(SERVICE, &config.instance, config.otlp_endpoint.as_deref())?;
    // Lazy: the process starts without the database; /readyz reports it.
    let pool = PgPoolOptions::new()
        .acquire_timeout(std::time::Duration::from_secs(1))
        .connect_lazy(&config.database_url)
        .context("database pool")?;
    let router = infra::server::layers(infra::health::router(vec![infra::health::database(pool)]));

    let listener = tokio::net::TcpListener::bind(config.http_addr)
        .await
        .with_context(|| format!("listen {}", config.http_addr))?;
    tracing::info!(addr = %config.http_addr, instance = %config.instance, "listening");
    let result = infra::server::serve(
        listener,
        router,
        infra::server::shutdown_signal(),
        config.shutdown_timeout,
    )
    .await;
    tracing::info!("stopped");
    telemetry.shutdown();
    result.context("serve")
}
