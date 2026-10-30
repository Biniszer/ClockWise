#![forbid(unsafe_code)]

use std::process::ExitCode;

use anyhow::Context as _;
use infra::config::Config;
use sqlx::postgres::PgPoolOptions;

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
        [r] if r == "api" || r == "migrate" => r.clone(),
        _ => {
            eprintln!("usage: worktime api|migrate|openapi");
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
                if role == "migrate" {
                    migrate(config).await
                } else {
                    api(config).await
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
    let telemetry =
        infra::telemetry::init(SERVICE, &config.instance, config.otlp_endpoint.as_deref())?;
    let pool = PgPoolOptions::new()
        .acquire_timeout(std::time::Duration::from_secs(1))
        .connect_lazy(&config.database_url)
        .context("database pool")?;
    let router = infra::server::layers(
        infra::health::router(vec![infra::health::database(pool.clone())])
            .merge(adapters::http::router(pool)),
    );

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

async fn migrate(config: Config) -> anyhow::Result<()> {
    let pool = PgPoolOptions::new()
        .max_connections(1)
        .connect(&config.database_url)
        .await
        .context("connect to the database")?;
    adapters::MIGRATOR.run(&pool).await.context("migrate")?;
    Ok(())
}
