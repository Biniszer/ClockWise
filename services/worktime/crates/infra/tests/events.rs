#![allow(clippy::unwrap_used, reason = "integration test")]

use std::sync::Arc;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::time::Duration;

use infra::events::{self, Consumer, Event, Handler, Received, Relay};
use rdkafka::Message;
use rdkafka::admin::{AdminClient, AdminOptions, NewTopic, TopicReplication};
use rdkafka::client::DefaultClientContext;
use rdkafka::config::ClientConfig;
use rdkafka::consumer::{Consumer as _, StreamConsumer};
use rdkafka::message::Headers;
use sqlx::{PgConnection, PgPool};
use testcontainers_modules::postgres::Postgres;
use testcontainers_modules::testcontainers::core::{IntoContainerPort, WaitFor};
use testcontainers_modules::testcontainers::runners::AsyncRunner;
use testcontainers_modules::testcontainers::{ContainerAsync, GenericImage, ImageExt};
use uuid::Uuid;

struct Env {
    _pg: ContainerAsync<Postgres>,
    _redpanda: ContainerAsync<GenericImage>,
    pool: PgPool,
    brokers: String,
}

async fn env() -> Env {
    let port = std::net::TcpListener::bind("127.0.0.1:0")
        .unwrap()
        .local_addr()
        .unwrap()
        .port();
    let redpanda = GenericImage::new("redpandadata/redpanda", "v26.2.6")
        .with_wait_for(WaitFor::message_on_stderr("Successfully started Redpanda"))
        .with_mapped_port(port, 9092.tcp())
        .with_cmd([
            "redpanda".to_owned(),
            "start".to_owned(),
            "--mode=dev-container".to_owned(),
            "--smp=1".to_owned(),
            "--kafka-addr=0.0.0.0:9092".to_owned(),
            format!("--advertise-kafka-addr=127.0.0.1:{port}"),
        ])
        .start()
        .await
        .unwrap();
    let pg = Postgres::default().with_tag("18.6").start().await.unwrap();
    let pg_port = pg.get_host_port_ipv4(5432).await.unwrap();
    let pool = PgPool::connect(&format!(
        "postgres://postgres:postgres@127.0.0.1:{pg_port}/postgres"
    ))
    .await
    .unwrap();
    sqlx::raw_sql(events::SCHEMA).execute(&pool).await.unwrap();
    sqlx::raw_sql("CREATE TABLE seen (key text, value text, at_offset bigint)")
        .execute(&pool)
        .await
        .unwrap();
    Env {
        _pg: pg,
        _redpanda: redpanda,
        pool,
        brokers: format!("127.0.0.1:{port}"),
    }
}

async fn topic(brokers: &str, name: &str, partitions: i32) {
    let admin: AdminClient<DefaultClientContext> = ClientConfig::new()
        .set("bootstrap.servers", brokers)
        .create()
        .unwrap();
    let dlq = format!("{name}.dlq");
    let topics = [
        NewTopic::new(name, partitions, TopicReplication::Fixed(1)),
        NewTopic::new(&dlq, 1, TopicReplication::Fixed(1)),
    ];
    for result in admin
        .create_topics(&topics, &AdminOptions::new())
        .await
        .unwrap()
    {
        result.unwrap();
    }
}

async fn enqueue(pool: &PgPool, topic: &str, key: &str, value: &str, commit: bool) {
    let mut tx = pool.begin().await.unwrap();
    let e = Event {
        topic: topic.to_owned(),
        event_type: "clockwise.test.v1".to_owned(),
        source: "test".to_owned(),
        key: key.as_bytes().to_vec(),
        id: Uuid::now_v7(),
        payload: Some(value.as_bytes().to_vec()),
    };
    events::enqueue(&mut tx, &e).await.unwrap();
    if commit {
        tx.commit().await.unwrap();
    } else {
        tx.rollback().await.unwrap();
    }
}

fn relay(env: &Env) -> tokio::sync::oneshot::Sender<()> {
    let (stop, stopped) = tokio::sync::oneshot::channel::<()>();
    let relay = Relay {
        pool: env.pool.clone(),
        producer: events::producer(&env.brokers).unwrap(),
    };
    tokio::spawn(async move {
        relay
            .run(async {
                let _ = stopped.await;
            })
            .await;
    });
    stop
}

async fn record(conn: &mut PgConnection, batch: &[Received]) -> Result<(), events::Error> {
    for r in batch {
        sqlx::query("INSERT INTO seen (key, value, at_offset) VALUES ($1, $2, $3)")
            .bind(String::from_utf8_lossy(&r.key).into_owned())
            .bind(
                r.payload
                    .as_deref()
                    .map(|p| String::from_utf8_lossy(p).into_owned()),
            )
            .bind(r.offset)
            .execute(&mut *conn)
            .await?;
    }
    Ok(())
}

struct Recording;

impl Handler for Recording {
    async fn handle(
        &self,
        conn: &mut PgConnection,
        batch: &[Received],
    ) -> Result<(), events::Error> {
        record(conn, batch).await
    }
}

struct Refusing;

impl Handler for Refusing {
    async fn handle(
        &self,
        conn: &mut PgConnection,
        batch: &[Received],
    ) -> Result<(), events::Error> {
        if batch.iter().any(|r| r.key == b"poison") {
            return Err("cannot apply".into());
        }
        record(conn, batch).await
    }
}

struct Gated(Arc<tokio::sync::Notify>, Arc<AtomicUsize>);

impl Handler for Gated {
    async fn handle(
        &self,
        conn: &mut PgConnection,
        batch: &[Received],
    ) -> Result<(), events::Error> {
        if self.1.load(Ordering::SeqCst) == 0 {
            self.0.notified().await;
            self.1.store(1, Ordering::SeqCst);
        }
        record(conn, batch).await
    }
}

fn consume<H: Handler + 'static>(
    env: &Env,
    topic: &str,
    handler: H,
) -> (Arc<Consumer<H>>, tokio::sync::oneshot::Sender<()>) {
    let mut consumer = Consumer::new(env.pool.clone(), &env.brokers, topic, handler);
    consumer.retry_delays = vec![Duration::from_millis(1); 3];
    let consumer = Arc::new(consumer);
    let (stop, stopped) = tokio::sync::oneshot::channel::<()>();
    let running = consumer.clone();
    tokio::spawn(async move {
        running
            .run(async {
                let _ = stopped.await;
            })
            .await;
    });
    (consumer, stop)
}

async fn count(pool: &PgPool, query: &'static str) -> i64 {
    sqlx::query_scalar(query).fetch_one(pool).await.unwrap()
}

async fn eventually(what: &str, mut ok: impl AsyncFnMut() -> bool) {
    for _ in 0..1500 {
        if ok().await {
            return;
        }
        tokio::time::sleep(Duration::from_millis(20)).await;
    }
    panic!("timed out waiting for {what}");
}

#[tokio::test]
async fn only_committed_events_and_tombstones_are_published() {
    let env = env().await;
    topic(&env.brokers, "t1", 1).await;
    enqueue(&env.pool, "t1", "a", "rolled back", false).await;
    enqueue(&env.pool, "t1", "a", "committed", true).await;
    let mut tx = env.pool.begin().await.unwrap();
    let tombstone = Event {
        topic: "t1".to_owned(),
        event_type: "clockwise.test.v1".to_owned(),
        source: "test".to_owned(),
        key: b"gone".to_vec(),
        id: Uuid::now_v7(),
        payload: None,
    };
    events::enqueue(&mut tx, &tombstone).await.unwrap();
    tx.commit().await.unwrap();
    let _relay = relay(&env);
    let _consumer = consume(&env, "t1", Recording);

    eventually("the committed events", async || {
        count(&env.pool, "SELECT count(*) FROM seen").await == 2
    })
    .await;
    eventually("an empty outbox", async || {
        count(&env.pool, "SELECT count(*) FROM outbox").await == 0
    })
    .await;
    assert_eq!(
        count(
            &env.pool,
            "SELECT count(*) FROM seen WHERE value = 'rolled back'"
        )
        .await,
        0
    );
    assert_eq!(
        count(
            &env.pool,
            "SELECT count(*) FROM seen WHERE key = 'gone' AND value IS NULL"
        )
        .await,
        1
    );
}

#[tokio::test]
async fn order_per_key_is_kept() {
    let env = env().await;
    topic(&env.brokers, "t2", 3).await;
    for i in 0..1000 {
        enqueue(
            &env.pool,
            "t2",
            &format!("k{}", i % 10),
            &format!("{i:06}"),
            true,
        )
        .await;
    }
    let _relay = relay(&env);
    let _consumer = consume(&env, "t2", Recording);

    eventually("1000 events", async || {
        count(&env.pool, "SELECT count(*) FROM seen").await == 1000
    })
    .await;
    let rows: Vec<(String, String)> = sqlx::query_as("SELECT key, value FROM seen ORDER BY ctid")
        .fetch_all(&env.pool)
        .await
        .unwrap();
    let mut last = std::collections::HashMap::new();
    for (key, value) in rows {
        let previous = last.insert(key.clone(), value.clone()).unwrap_or_default();
        assert!(value > previous, "key {key}: {value} after {previous}");
    }
}

#[tokio::test]
async fn second_relay_takes_over_when_the_first_stops() {
    let env = env().await;
    topic(&env.brokers, "t3", 1).await;
    let first = relay(&env);
    let _second = relay(&env);
    let _consumer = consume(&env, "t3", Recording);
    enqueue(&env.pool, "t3", "a", "1", true).await;
    eventually("first event", async || {
        count(&env.pool, "SELECT count(*) FROM seen").await == 1
    })
    .await;
    let leaders = count(
        &env.pool,
        "SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND objid = (x'C0000001'::bigint)",
    )
    .await;
    assert_eq!(leaders, 1);

    first.send(()).unwrap();
    enqueue(&env.pool, "t3", "a", "2", true).await;

    eventually("event after takeover", async || {
        count(&env.pool, "SELECT count(*) FROM seen").await == 2
    })
    .await;
}

#[tokio::test]
async fn consumer_resumes_from_the_stored_offset() {
    let env = env().await;
    topic(&env.brokers, "t4", 1).await;
    for i in 0..1000 {
        enqueue(&env.pool, "t4", "k", &i.to_string(), true).await;
    }
    let _relay = relay(&env);
    let (_, stop) = consume(&env, "t4", Recording);
    eventually("half of the events", async || {
        count(&env.pool, "SELECT count(*) FROM seen").await >= 500
    })
    .await;
    stop.send(()).unwrap();
    tokio::time::sleep(Duration::from_millis(200)).await;

    let _again = consume(&env, "t4", Recording);

    eventually("all events", async || {
        count(&env.pool, "SELECT count(*) FROM seen").await == 1000
    })
    .await;
    assert_eq!(
        count(&env.pool, "SELECT count(DISTINCT at_offset) FROM seen").await,
        1000
    );
}

#[tokio::test]
async fn poison_event_goes_to_the_dead_letter_topic() {
    let env = env().await;
    topic(&env.brokers, "t5", 1).await;
    for key in ["a", "poison", "b"] {
        enqueue(&env.pool, "t5", key, key, true).await;
    }
    let _relay = relay(&env);
    let _consumer = consume(&env, "t5", Refusing);

    eventually("the healthy events", async || {
        count(&env.pool, "SELECT count(*) FROM seen").await == 2
    })
    .await;
    let dlq: StreamConsumer = ClientConfig::new()
        .set("bootstrap.servers", &env.brokers)
        .set("group.id", "dlq-reader")
        .set("auto.offset.reset", "earliest")
        .create()
        .unwrap();
    dlq.subscribe(&["t5.dlq"]).unwrap();
    let message = tokio::time::timeout(Duration::from_secs(30), dlq.recv())
        .await
        .unwrap()
        .unwrap();
    assert_eq!(message.key(), Some(&b"poison"[..]));
    let error = message
        .headers()
        .unwrap()
        .iter()
        .find(|h| h.key == "x-error")
        .and_then(|h| h.value)
        .unwrap();
    assert_eq!(error, b"cannot apply");
}

#[tokio::test]
async fn ready_only_after_catching_up_since_start() {
    let env = env().await;
    topic(&env.brokers, "t6", 2).await;
    for i in 0..100 {
        enqueue(&env.pool, "t6", &i.to_string(), "x", true).await;
    }
    let _relay = relay(&env);
    eventually("published events", async || {
        count(&env.pool, "SELECT count(*) FROM outbox").await == 0
    })
    .await;
    let gate = Arc::new(tokio::sync::Notify::new());

    let (consumer, _stop) = consume(
        &env,
        "t6",
        Gated(gate.clone(), Arc::new(AtomicUsize::new(0))),
    );

    tokio::time::sleep(Duration::from_millis(500)).await;
    assert!(!consumer.is_ready());
    gate.notify_one();
    eventually("readiness", async || consumer.is_ready()).await;
}
