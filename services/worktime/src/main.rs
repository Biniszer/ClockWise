#![forbid(unsafe_code)]

use std::io::Write as _;
use std::process::ExitCode;

use anyhow::Context as _;
use infra::config::Config;
use infra::db::PoolSettings;

const SERVICE: &str = "worktime";
const USAGE: &str = "usage: worktime api|migrate|worker-reports|worker-closing|openapi|republish [--topic <t>]… [--since <time>|auto]|reset-offsets [--window] <topic>…|offsets";

fn main() -> ExitCode {
    let args: Vec<String> = std::env::args().skip(1).collect();
    if args == ["-h"] || args == ["--help"] {
        return match std::io::Write::write_all(
            &mut std::io::stdout(),
            format!("{USAGE}\n").as_bytes(),
        ) {
            Ok(()) => ExitCode::SUCCESS,
            Err(_) => ExitCode::FAILURE,
        };
    }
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
        [r] if matches!(
            r.as_str(),
            "api" | "migrate" | "worker-reports" | "worker-closing" | "offsets"
        ) =>
        {
            r.clone()
        }
        [r, ..] if matches!(r.as_str(), "republish" | "reset-offsets") => r.clone(),
        _ => {
            eprintln!("{USAGE}");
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
                    "republish" => republish(config, &args[1..]).await,
                    "reset-offsets" => reset_offsets(config, &args[1..]).await,
                    "offsets" => offsets(config).await,
                    "worker-reports" => worker_reports(config).await,
                    "worker-closing" => worker_closing(config).await,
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

fn kafka() -> anyhow::Result<infra::events::Kafka> {
    let env = required(&["KAFKA_BROKERS", "KAFKA_USERNAME", "KAFKA_PASSWORD"])?;
    Ok(infra::events::Kafka::new(&env[0], &env[1], &env[2]))
}

async fn api(config: Config) -> anyhow::Result<()> {
    let env = required(&["OIDC_ISSUER", "OIDC_AUDIENCE", "OIDC_JWKS_URL"])?;
    let kafka = kafka()?;
    let telemetry =
        infra::telemetry::init(SERVICE, &config.instance, config.otlp_endpoint.as_deref())?;
    let settings = PoolSettings::from_env(SERVICE, PoolSettings::new(27, 11, "2s"))?;
    let window = infra::partitions::Window::from_env()?;
    let pool = infra::db::pool(&config.database_url, &settings).context("database pool")?;
    tracing::info!(
        budget = settings.connections,
        pool = settings.pool_size(),
        fixed = settings.fixed,
        "database connections"
    );
    let (stop_tx, stop) = tokio::sync::watch::channel(false);
    infra::partitions::ensure(&pool, window, adapters::PARTITIONED_TABLES)
        .await
        .context("partitions")?;
    tokio::spawn(infra::partitions::maintain(
        pool.clone(),
        window,
        adapters::PARTITIONED_TABLES,
        stop.clone(),
    ));
    let (copies, consumers) = adapters::consumers::start(&pool, &kafka, &stop);
    let mut checks = vec![infra::health::database(pool.clone())];
    checks.extend(copies);
    let resolve_pool = pool.clone();
    let resolve: infra::auth::Resolver = std::sync::Arc::new(move |subject: String| {
        let pool = resolve_pool.clone();
        Box::pin(async move {
            adapters::copies::resolve_subject(&pool, &subject)
                .await
                .map_err(|e| e.to_string())
        })
    });
    let auth = std::sync::Arc::new(infra::auth::Authenticator::new(
        &env[0], &env[1], &env[2], resolve,
    ));
    adapters::approvals::set_deadline_days(approval_deadline_days()?);
    adapters::closings::set_kafka(&kafka);
    let changes = adapters::changes::Changes::new(sse_max()?, stop.clone());
    tokio::spawn(changes.clone().listen(pool.clone()));
    let api = adapters::http::router(pool)
        .layer(axum::Extension(changes))
        .layer(axum::middleware::from_fn_with_state(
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
    let pool = infra::db::pool(&config.database_url, &PoolSettings::new(1, 0, "0"))
        .context("database pool")?;
    adapters::MIGRATOR.run(&pool).await.context("migrate")?;
    infra::partitions::ensure(
        &pool,
        infra::partitions::Window::from_env()?,
        adapters::PARTITIONED_TABLES,
    )
    .await
    .context("partitions")?;
    Ok(())
}

const STATE_TOPICS: &[infra::events::Source] = &[
    adapters::settlement::SOURCE_TIME_BANK,
    adapters::norms::SOURCE_PERIOD_NORMS,
    adapters::closings::SOURCE_CLOSINGS,
];

async fn republish(config: Config, args: &[String]) -> anyhow::Result<()> {
    let mut topics = Vec::new();
    let mut since_arg = None;
    let mut rest = args.iter();
    while let Some(flag) = rest.next() {
        match (flag.as_str(), rest.next()) {
            ("--topic", Some(topic)) => topics.push(topic.as_str()),
            ("--since", Some(since)) => since_arg = Some(since.as_str()),
            _ => anyhow::bail!("usage: worktime republish [--topic <t>]… [--since <time>|auto]"),
        }
    }
    let mut chosen = Vec::new();
    for topic in &topics {
        let source = STATE_TOPICS
            .iter()
            .find(|s| s.topic == *topic)
            .with_context(|| format!("unknown topic: {topic}"))?;
        chosen.push(*source);
    }
    if topics.is_empty() {
        chosen = STATE_TOPICS.to_vec();
    }
    if chosen.is_empty() {
        eprintln!("no state topics");
        return Ok(());
    }
    let kafka = kafka()?;
    let pool = infra::db::pool(&config.database_url, &PoolSettings::new(4, 0, "0"))
        .context("database pool")?;
    let since = match since_arg {
        None => None,
        Some("auto") => infra::events::auto_since(&pool, STATE_TOPICS)
            .await
            .map_err(|e| anyhow::anyhow!(e))?,
        Some(t) => Some(t.parse::<jiff::Timestamp>().context("--since")?),
    };
    let names: Vec<&str> = chosen.iter().map(|s| s.topic).collect();
    infra::events::ensure_topics(&kafka, &names)
        .await
        .map_err(|e| anyhow::anyhow!(e))?;
    infra::events::republish(&pool, &kafka, &chosen, since)
        .await
        .map_err(|e| anyhow::anyhow!(e))
}

async fn reset_offsets(config: Config, args: &[String]) -> anyhow::Result<()> {
    let window = args.first().is_some_and(|a| a == "--window");
    let topics = &args[usize::from(window)..];
    if topics.is_empty() {
        anyhow::bail!("usage: worktime reset-offsets [--window] <topic>…");
    }
    if let Some(unknown) = topics
        .iter()
        .find(|t| !adapters::consumers::CONSUMED.contains(&t.as_str()))
    {
        anyhow::bail!("unknown topic: {unknown} is not consumed here");
    }
    let kafka = kafka()?;
    let pool = infra::db::pool(&config.database_url, &PoolSettings::new(2, 0, "0"))
        .context("database pool")?;
    for topic in topics {
        infra::events::reset_offsets(&pool, &kafka, topic, window)
            .await
            .map_err(|e| anyhow::anyhow!(e))?;
        if window {
            eprintln!("{topic}: offsets reset, the consumer reads the topic over its copy");
        } else {
            eprintln!("{topic}: offsets reset, rebuild starts with the consumer");
        }
    }
    Ok(())
}

const LAG_MARGIN: jiff::SignedDuration = jiff::SignedDuration::from_hours(1);

async fn offsets(config: Config) -> anyhow::Result<()> {
    let pool = infra::db::pool(&config.database_url, &PoolSettings::new(1, 0, "0"))
        .context("database pool")?;
    let mut topics = adapters::consumers::CONSUMED.to_vec();
    topics.sort_unstable();
    let mut out = std::io::stdout().lock();
    for topic in topics {
        match infra::events::oldest_saved(&pool, topic)
            .await
            .map_err(|e| anyhow::anyhow!(e))?
        {
            None => writeln!(out, "{topic}\tnever saved")?,
            Some(saved) => writeln!(
                out,
                "{topic}\tsaved {saved:.0}\tsince at most {:.0}",
                saved.checked_sub(LAG_MARGIN)?
            )?,
        }
    }
    Ok(())
}

const STALE_JOB: std::time::Duration = std::time::Duration::from_secs(30 * 60);
const IDLE_POLL: std::time::Duration = std::time::Duration::from_secs(1);

async fn worker_reports(config: Config) -> anyhow::Result<()> {
    let report_threads = report_threads()?;
    let telemetry =
        infra::telemetry::init(SERVICE, &config.instance, config.otlp_endpoint.as_deref())?;
    let settings = PoolSettings::from_env(SERVICE, PoolSettings::new(12, 3, "120s"))?;
    let pool = infra::db::pool(&config.database_url, &settings).context("database pool")?;
    tracing::info!(
        budget = settings.connections,
        pool = settings.pool_size(),
        fixed = settings.fixed,
        "database connections"
    );
    let store = std::sync::Arc::new(
        adapters::reports::store(&format!("{}-{SERVICE}", config.instance))
            .context("S3 store (AWS_ENDPOINT, AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY)")?,
    );
    let threads = std::sync::Arc::new(
        rayon::ThreadPoolBuilder::new()
            .num_threads(report_threads)
            .build()?,
    );
    let kafka = kafka()?;
    if let Err(e) =
        infra::events::ensure_topics(&kafka, &[adapters::report_requests::TOPIC_RESULTS]).await
    {
        tracing::warn!(error = %e, "topics not ensured, relay keeps retrying");
    }
    let relay = infra::events::Relay {
        pool: pool.clone(),
        producer: infra::events::producer(&kafka).context("kafka producer")?,
    };
    let requests = std::sync::Arc::new(infra::events::Consumer::new(
        pool.clone(),
        &kafka,
        adapters::report_requests::TOPIC_REQUESTS,
        adapters::report_requests::Requests,
    ));
    let health = infra::server::layers(infra::health::router(vec![
        infra::health::database(pool.clone()),
        requests.readiness(),
    ]));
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
    let mut relay_stop = stop.clone();
    let relayed = tokio::spawn(async move {
        relay
            .run(async move {
                let _ = relay_stop.wait_for(|s| *s).await;
            })
            .await;
    });
    let mut consumer_stop = stop.clone();
    let consumer = requests.clone();
    let consumed = tokio::spawn(async move {
        consumer
            .run(async move {
                let _ = consumer_stop.wait_for(|s| *s).await;
            })
            .await;
    });
    let mut jobs = adapters::reports::listen(&pool)
        .await
        .context("listen for report jobs")?;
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
                    notified = jobs.recv() => {
                        if let Err(e) = notified {
                            tracing::warn!(error = %e, "report job notifications");
                            tokio::time::sleep(IDLE_POLL).await;
                        }
                    }
                    _ = stop.changed() => {}
                }
            }
            Err(e) => {
                tracing::error!(error = %e, "report queue");
                tokio::time::sleep(IDLE_POLL).await;
            }
        }
    }
    let _ = relayed.await;
    let _ = consumed.await;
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

fn sse_max() -> anyhow::Result<usize> {
    match std::env::var("WORKTIME_SSE_MAX") {
        Err(_) => Ok(1_000),
        Ok(v) => match v.trim().parse::<usize>() {
            Ok(n) if n >= 1 => Ok(n),
            _ => anyhow::bail!(
                "invalid configuration:\nWORKTIME_SSE_MAX: {v:?} is not a positive number"
            ),
        },
    }
}

async fn worker_closing(config: Config) -> anyhow::Result<()> {
    let kafka = kafka()?;
    let telemetry =
        infra::telemetry::init(SERVICE, &config.instance, config.otlp_endpoint.as_deref())?;
    let settings = PoolSettings::from_env(SERVICE, PoolSettings::new(8, 4, "120s"))?;
    let pool = infra::db::pool(&config.database_url, &settings).context("database pool")?;
    tracing::info!(
        budget = settings.connections,
        pool = settings.pool_size(),
        fixed = settings.fixed,
        "database connections"
    );
    if let Err(e) = infra::events::ensure_topics(
        &kafka,
        &[
            adapters::settlement::TOPIC_TIME_BANK,
            adapters::norms::TOPIC_PERIOD_NORMS,
            adapters::closings::TOPIC_CLOSINGS,
        ],
    )
    .await
    {
        tracing::warn!(error = %e, "topics not ensured, relay keeps retrying");
    }
    let relay = infra::events::Relay {
        pool: pool.clone(),
        producer: infra::events::producer(&kafka).context("kafka producer")?,
    };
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
    let mut relay_stop = stop.clone();
    let relayed = tokio::spawn(async move {
        relay
            .run(async move {
                let _ = relay_stop.wait_for(|s| *s).await;
            })
            .await;
    });
    tracing::info!(addr = %config.http_addr, instance = %config.instance, "worker-closing started");
    while !*stop.borrow() {
        if let Err(e) = adapters::settlement::run(&pool, &mut stop).await {
            tracing::error!(error = %e, "worker-closing");
            tokio::select! {
                () = tokio::time::sleep(IDLE_POLL) => {}
                _ = stop.changed() => {}
            }
        }
    }
    let _ = relayed.await;
    let result = server.await.context("health server")?;
    tracing::info!("stopped");
    telemetry.shutdown();
    result.context("serve")
}

fn approval_deadline_days() -> anyhow::Result<i64> {
    match std::env::var("WORKTIME_APPROVAL_DEADLINE_DAYS") {
        Err(_) => Ok(adapters::approvals::DEFAULT_DEADLINE_DAYS),
        Ok(v) => match v.trim().parse::<i64>() {
            Ok(n) if n >= 0 => Ok(n),
            _ => anyhow::bail!(
                "invalid configuration:\nWORKTIME_APPROVAL_DEADLINE_DAYS: {v:?} is not a number >= 0"
            ),
        },
    }
}
