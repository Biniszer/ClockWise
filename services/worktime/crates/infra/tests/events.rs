#![allow(clippy::unwrap_used, reason = "integration test")]

use std::sync::Arc;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::time::Duration;

use infra::events::{self, Consumer, Event, Handler, Received, Relay};
use rdkafka::Message;
use rdkafka::admin::{AdminClient, AdminOptions, NewTopic, TopicReplication};
use rdkafka::client::DefaultClientContext;
use rdkafka::config::ClientConfig;
use rdkafka::consumer::{BaseConsumer, Consumer as _, StreamConsumer};
use rdkafka::message::Headers;
use rdkafka::producer::FutureRecord;
use rdkafka::types::RDKafkaErrorCode;
use sqlx::{PgConnection, PgPool};
use testcontainers_modules::postgres::Postgres;
use testcontainers_modules::testcontainers::core::{ExecCommand, IntoContainerPort, WaitFor};
use testcontainers_modules::testcontainers::runners::AsyncRunner;
use testcontainers_modules::testcontainers::{ContainerAsync, GenericImage, ImageExt};
use uuid::Uuid;

struct Env {
    _pg: ContainerAsync<Postgres>,
    redpanda: ContainerAsync<GenericImage>,
    pool: PgPool,
    brokers: String,
    kafka: events::Kafka,
}

async fn env() -> Env {
    start(false).await
}

async fn start(secured: bool) -> Env {
    let port = std::net::TcpListener::bind("127.0.0.1:0")
        .unwrap()
        .local_addr()
        .unwrap()
        .port();
    let mut image = GenericImage::new("redpandadata/redpanda", "v26.2.6")
        .with_wait_for(WaitFor::message_on_stderr("Successfully started Redpanda"))
        .with_mapped_port(port, 9092.tcp());
    if secured {
        image = image
            .with_env_var("RP_BOOTSTRAP_USER", "admin:admin-password:SCRAM-SHA-256")
            .with_copy_to(
                "/etc/redpanda/.bootstrap.yaml",
                b"enable_sasl: true\nsuperusers: [admin]\nauto_create_topics_enabled: false\n"
                    .to_vec(),
            );
    }
    let redpanda = image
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
        redpanda,
        pool,
        brokers: format!("127.0.0.1:{port}"),
        kafka: events::Kafka::without_password(&format!("127.0.0.1:{port}")),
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
        producer: events::producer(&env.kafka).unwrap(),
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
    let mut consumer = Consumer::new(env.pool.clone(), &env.kafka, topic, handler);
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
async fn relay_stopped_mid_backlog_hands_over_without_duplicates() {
    const EVENTS: i64 = 100_000;
    let env = env().await;
    topic(&env.brokers, "handover", 1).await;
    sqlx::query(
        "INSERT INTO outbox (topic, key, ce_id, ce_type, ce_source, payload)
         SELECT 'handover', convert_to('k' || i, 'UTF8'), gen_random_uuid(), 'clockwise.test.v1', 'test',
                convert_to(i::text, 'UTF8')
         FROM generate_series(1, $1) i",
    )
    .bind(EVENTS)
    .execute(&env.pool)
    .await
    .unwrap();
    let first = relay(&env);
    while count(&env.pool, "SELECT count(*) FROM outbox").await == EVENTS {
        tokio::task::yield_now().await;
    }

    first.send(()).unwrap();
    let _second = relay(&env);

    eventually("an empty outbox", async || {
        count(&env.pool, "SELECT count(*) FROM outbox").await == 0
    })
    .await;
    let brokers = env.brokers.clone();
    let (_, high) = tokio::task::spawn_blocking(move || {
        let client: BaseConsumer = ClientConfig::new()
            .set("bootstrap.servers", &brokers)
            .create()
            .unwrap();
        client
            .fetch_watermarks("handover", 0, Duration::from_secs(10))
            .unwrap()
    })
    .await
    .unwrap();
    assert_eq!(high, EVENTS);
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
async fn consumer_started_before_its_topic_reads_it_once_created() {
    let env = env().await;
    let (consumer, _stop) = consume(&env, "t10", Recording);
    eventually("readiness without the topic", async || consumer.is_ready()).await;

    topic(&env.brokers, "t10", 1).await;
    enqueue(&env.pool, "t10", "k", "x", true).await;
    let _relay = relay(&env);

    eventually("the event", async || {
        count(&env.pool, "SELECT count(*) FROM seen").await == 1
    })
    .await;
    assert!(consumer.is_ready());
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

struct Copying(Arc<tokio::sync::Notify>, Arc<AtomicUsize>, usize);

impl Handler for Copying {
    async fn handle(
        &self,
        conn: &mut PgConnection,
        batch: &[Received],
    ) -> Result<(), events::Error> {
        let calls = self.1.fetch_add(1, Ordering::SeqCst);
        if calls == 0 && self.2 == 0 {
            self.0.notified().await;
        }
        if self.2 > 0 && calls >= self.2 {
            std::future::pending::<()>().await;
        }
        for r in batch {
            let key = String::from_utf8_lossy(&r.key).into_owned();
            match &r.payload {
                None => {
                    sqlx::query("DELETE FROM copy WHERE key = $1")
                        .bind(key)
                        .execute(&mut *conn)
                        .await?;
                }
                Some(p) => {
                    sqlx::query(
                        "INSERT INTO copy (key, value) VALUES ($1, $2)
                         ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value",
                    )
                    .bind(key)
                    .bind(String::from_utf8_lossy(p).into_owned())
                    .execute(&mut *conn)
                    .await?;
                }
            }
        }
        Ok(())
    }

    fn copy_keys(&self) -> Option<&'static str> {
        Some("SELECT key FROM copy")
    }
}

async fn rebuild_fixture(env: &Env, name: &str, keys: usize) {
    sqlx::raw_sql("CREATE TABLE IF NOT EXISTS copy (key text PRIMARY KEY, value text NOT NULL)")
        .execute(&env.pool)
        .await
        .unwrap();
    topic(&env.brokers, name, 2).await;
    for i in 0..keys {
        enqueue(&env.pool, name, &format!("k{i}"), "v", true).await;
    }
    let relay = relay(env);
    eventually("published events", async || {
        count(&env.pool, "SELECT count(*) FROM outbox").await == 0
    })
    .await;
    let _ = relay.send(());
    sqlx::raw_sql("INSERT INTO copy VALUES ('orphan', 'v'), ('k0', 'v')")
        .execute(&env.pool)
        .await
        .unwrap();
    sqlx::query("INSERT INTO consumer_offsets VALUES ($1, 0, 999999), ($1, 1, 999999)")
        .bind(name)
        .execute(&env.pool)
        .await
        .unwrap();
}

async fn rebuilt(env: &Env, keys: i64) -> bool {
    count(&env.pool, "SELECT count(*) FROM consumer_rebuilds").await == 0
        && count(&env.pool, "SELECT count(*) FROM copy").await == keys
}

#[tokio::test]
async fn reset_rebuilds_the_copy_and_removes_orphans() {
    let env = env().await;
    rebuild_fixture(&env, "r1", 300).await;

    events::reset_offsets(&env.pool, &env.kafka, "r1", false)
        .await
        .unwrap();
    let gate = Arc::new(tokio::sync::Notify::new());
    let (consumer, _stop) = consume(
        &env,
        "r1",
        Copying(gate.clone(), Arc::new(AtomicUsize::new(0)), 0),
    );

    eventually("readiness during the rebuild", async || consumer.is_ready()).await;
    assert_eq!(
        count(&env.pool, "SELECT count(*) FROM consumer_rebuilds").await,
        2
    );
    gate.notify_one();
    eventually("the rebuilt copy", async || rebuilt(&env, 300).await).await;
    assert_eq!(
        count(&env.pool, "SELECT count(*) FROM copy WHERE key = 'orphan'").await,
        0
    );
    assert_eq!(
        count(&env.pool, "SELECT count(*) FROM rebuild_keys").await,
        0
    );
    assert_eq!(
        count(
            &env.pool,
            "SELECT sum(next_offset)::bigint FROM consumer_offsets"
        )
        .await,
        300
    );
}

#[tokio::test]
async fn reset_is_refused_while_the_consumer_runs() {
    let env = env().await;
    rebuild_fixture(&env, "r2", 10).await;
    let gate = Arc::new(tokio::sync::Notify::new());
    gate.notify_one();
    let (consumer, _stop) = consume(&env, "r2", Copying(gate, Arc::new(AtomicUsize::new(0)), 0));
    eventually("readiness", async || consumer.is_ready()).await;

    let refused = events::reset_offsets(&env.pool, &env.kafka, "r2", false).await;

    assert!(refused.unwrap_err().to_string().contains("running"));
    assert_eq!(
        count(&env.pool, "SELECT count(*) FROM consumer_rebuilds").await,
        0
    );
    assert!(
        events::reset_offsets(&env.pool, &env.kafka, "missing", false)
            .await
            .is_err()
    );
}

#[tokio::test]
async fn rebuild_restarts_from_the_start_when_its_keys_are_lost() {
    let env = env().await;
    rebuild_fixture(&env, "r3", 2000).await;
    events::reset_offsets(&env.pool, &env.kafka, "r3", false)
        .await
        .unwrap();
    let (_, stop) = consume(
        &env,
        "r3",
        Copying(
            Arc::new(tokio::sync::Notify::new()),
            Arc::new(AtomicUsize::new(0)),
            1,
        ),
    );
    eventually("a partial rebuild", async || {
        count(&env.pool, "SELECT count(*) FROM rebuild_keys").await > 0
    })
    .await;
    let _ = stop.send(());
    tokio::time::sleep(Duration::from_millis(200)).await;
    sqlx::raw_sql("TRUNCATE rebuild_keys")
        .execute(&env.pool)
        .await
        .unwrap();
    let gate = Arc::new(tokio::sync::Notify::new());
    gate.notify_one();

    let _consumer = consume(&env, "r3", Copying(gate, Arc::new(AtomicUsize::new(0)), 0));

    eventually("the rebuilt copy", async || rebuilt(&env, 2000).await).await;
    assert_eq!(
        count(&env.pool, "SELECT count(*) FROM copy WHERE key = 'orphan'").await,
        0
    );
}

type Paged = Result<(Vec<Event>, Option<String>), events::Error>;

fn items_page<'c>(
    conn: &'c mut PgConnection,
    _since: Option<jiff::Timestamp>,
    after: Option<String>,
    limit: i64,
) -> std::pin::Pin<Box<dyn Future<Output = Paged> + Send + 'c>> {
    Box::pin(async move {
        let rows: Vec<(String, i64)> =
            sqlx::query_as("SELECT id, version FROM items WHERE id > $1 ORDER BY id LIMIT $2")
                .bind(after.unwrap_or_default())
                .bind(limit)
                .fetch_all(&mut *conn)
                .await?;
        let last = rows.last().map(|(id, _)| id.clone());
        let page = rows
            .into_iter()
            .map(|(id, version)| item_event(&id, version))
            .collect();
        Ok((page, last))
    })
}

fn item_event(id: &str, version: i64) -> Event {
    Event {
        topic: "r4".to_owned(),
        event_type: "clockwise.test.v1".to_owned(),
        source: "test".to_owned(),
        key: id.as_bytes().to_vec(),
        id: Uuid::now_v7(),
        payload: Some(version.to_string().into_bytes()),
    }
}

#[tokio::test]
async fn republish_keeps_the_newest_version_last_under_concurrent_writes() {
    let env = env().await;
    topic(&env.brokers, "r4", 3).await;
    sqlx::raw_sql(
        "CREATE TABLE items (id text PRIMARY KEY, version bigint NOT NULL);
         INSERT INTO items SELECT lpad(i::text, 6, '0'), 1 FROM generate_series(1, 5000) i;",
    )
    .execute(&env.pool)
    .await
    .unwrap();
    let (stop_writes, mut stopped) = tokio::sync::oneshot::channel::<()>();
    let pool = env.pool.clone();
    let writer = tokio::spawn(async move {
        let mut written = 0_i64;
        for i in 0_i64.. {
            if stopped.try_recv().is_ok() {
                break;
            }
            let id = format!("{:06}", 1 + i * 37 % 5000);
            let mut tx = pool.begin().await.unwrap();
            let version: i64 = sqlx::query_scalar(
                "UPDATE items SET version = version + 1 WHERE id = $1 RETURNING version",
            )
            .bind(&id)
            .fetch_one(&mut *tx)
            .await
            .unwrap();
            events::enqueue(&mut tx, &item_event(&id, version))
                .await
                .unwrap();
            tx.commit().await.unwrap();
            written += 1;
        }
        written
    });

    let sources = [events::Source {
        topic: "r4",
        tables: &["items"],
        page: items_page,
    }];
    events::republish(&env.pool, &env.kafka, &sources, None)
        .await
        .unwrap();

    let _ = stop_writes.send(());
    let written = writer.await.unwrap();
    assert!(written > 0);
    let _relay = relay(&env);
    eventually("an empty outbox", async || {
        count(&env.pool, "SELECT count(*) FROM outbox").await == 0
    })
    .await;
    let reader: StreamConsumer = ClientConfig::new()
        .set("bootstrap.servers", &env.brokers)
        .set("group.id", "r4-reader")
        .set("auto.offset.reset", "earliest")
        .create()
        .unwrap();
    reader.subscribe(&["r4"]).unwrap();
    let mut last = std::collections::HashMap::new();
    let watermarks: rdkafka::consumer::BaseConsumer = ClientConfig::new()
        .set("bootstrap.servers", &env.brokers)
        .create()
        .unwrap();
    let mut total = 0;
    for partition in 0..3 {
        total += watermarks
            .fetch_watermarks("r4", partition, Duration::from_secs(10))
            .unwrap()
            .1;
    }
    for _ in 0..total {
        let m = tokio::time::timeout(Duration::from_secs(30), reader.recv())
            .await
            .unwrap()
            .unwrap();
        last.insert(
            String::from_utf8_lossy(m.key().unwrap()).into_owned(),
            String::from_utf8_lossy(m.payload().unwrap()).into_owned(),
        );
    }
    let rows: Vec<(String, i64)> = sqlx::query_as("SELECT id, version FROM items")
        .fetch_all(&env.pool)
        .await
        .unwrap();
    for (id, version) in rows {
        assert_eq!(last.get(&id), Some(&version.to_string()), "key {id}");
    }
}

#[tokio::test]
async fn no_event_is_lost_when_lower_ids_commit_late() {
    let env = env().await;
    topic(&env.brokers, "late", 3).await;
    let _relay = relay(&env);
    let _consumer = consume(&env, "late", Recording);
    let writers: Vec<_> = (0..16)
        .map(|w| {
            let pool = env.pool.clone();
            tokio::spawn(async move {
                for i in 0..150_u64 {
                    let mut tx = pool.begin().await.unwrap();
                    let key = format!("w{w}-{i}");
                    let e = Event {
                        topic: "late".to_owned(),
                        event_type: "clockwise.test.v1".to_owned(),
                        source: "test".to_owned(),
                        key: key.clone().into_bytes(),
                        id: Uuid::now_v7(),
                        payload: Some(key.into_bytes()),
                    };
                    events::enqueue(&mut tx, &e).await.unwrap();
                    tokio::time::sleep(Duration::from_millis(i % 7)).await;
                    tx.commit().await.unwrap();
                }
            })
        })
        .collect();
    for w in writers {
        w.await.unwrap();
    }

    eventually("every event", async || {
        count(&env.pool, "SELECT count(DISTINCT key) FROM seen").await == 16 * 150
    })
    .await;
}

#[tokio::test]
async fn window_reset_reads_over_the_copy_and_a_full_rebuild_removes_orphans_later() {
    let env = env().await;
    rebuild_fixture(&env, "r5", 300).await;
    let saved_before: i64 = sqlx::query_scalar(
        "SELECT max(extract(epoch FROM saved_at) * 1000000)::bigint FROM consumer_offsets",
    )
    .fetch_one(&env.pool)
    .await
    .unwrap();

    events::reset_offsets(&env.pool, &env.kafka, "r5", true)
        .await
        .unwrap();
    let gate = Arc::new(tokio::sync::Notify::new());
    gate.notify_one();
    let (_, stop) = consume(&env, "r5", Copying(gate, Arc::new(AtomicUsize::new(0)), 0));

    eventually("the topic read over the copy", async || {
        count(
            &env.pool,
            "SELECT coalesce(sum(next_offset), 0)::bigint FROM consumer_offsets",
        )
        .await
            == 300
    })
    .await;
    assert_eq!(count(&env.pool, "SELECT count(*) FROM copy").await, 301);
    assert_eq!(
        count(
            &env.pool,
            "SELECT (SELECT count(*) FROM consumer_rebuilds) + (SELECT count(*) FROM rebuild_keys)"
        )
        .await,
        0
    );
    let oldest = events::oldest_saved(&env.pool, "r5")
        .await
        .unwrap()
        .unwrap();
    assert!(oldest.as_microsecond() > saved_before);

    let _ = stop.send(());
    tokio::time::sleep(Duration::from_millis(200)).await;
    events::reset_offsets(&env.pool, &env.kafka, "r5", false)
        .await
        .unwrap();
    let gate = Arc::new(tokio::sync::Notify::new());
    gate.notify_one();
    let _again = consume(&env, "r5", Copying(gate, Arc::new(AtomicUsize::new(0)), 0));

    eventually("the full rebuild", async || rebuilt(&env, 300).await).await;
    assert_eq!(
        count(&env.pool, "SELECT count(*) FROM copy WHERE key = 'orphan'").await,
        0
    );
}

#[tokio::test]
async fn window_reset_is_refused_while_the_consumer_runs() {
    let env = env().await;
    rebuild_fixture(&env, "r6", 10).await;
    let gate = Arc::new(tokio::sync::Notify::new());
    gate.notify_one();
    let (consumer, _stop) = consume(&env, "r6", Copying(gate, Arc::new(AtomicUsize::new(0)), 0));
    eventually("readiness", async || consumer.is_ready()).await;

    let refused = events::reset_offsets(&env.pool, &env.kafka, "r6", true).await;

    assert!(refused.unwrap_err().to_string().contains("running"));
    assert_eq!(
        count(&env.pool, "SELECT count(*) FROM consumer_offsets").await,
        2
    );
}

fn no_page<'c>(
    _: &'c mut PgConnection,
    _: Option<jiff::Timestamp>,
    _: Option<String>,
    _: i64,
) -> std::pin::Pin<Box<dyn Future<Output = Paged> + Send + 'c>> {
    Box::pin(async { Ok((Vec::new(), None)) })
}

#[tokio::test]
async fn auto_since_is_the_latest_change_minus_the_window() {
    let env = env().await;
    sqlx::raw_sql(
        "CREATE TABLE a (changed_at timestamptz NOT NULL);
         CREATE TABLE b (changed_at timestamptz NOT NULL);
         CREATE TABLE c (id int);
         INSERT INTO a VALUES ('2026-11-18T12:00:00Z');
         INSERT INTO b VALUES ('2026-11-20T12:00:00Z'), ('2026-11-11T12:00:00Z');
         INSERT INTO c VALUES (1);",
    )
    .execute(&env.pool)
    .await
    .unwrap();
    let sources = [
        events::Source {
            topic: "a",
            tables: &["a"],
            page: no_page,
        },
        events::Source {
            topic: "b",
            tables: &["b", "c"],
            page: no_page,
        },
    ];

    let since = events::auto_since(&env.pool, &sources).await.unwrap();

    assert_eq!(since, Some("2026-11-13T12:00:00Z".parse().unwrap()));
}

#[tokio::test]
async fn end_offsets_follow_published_events_per_partition() {
    let env = env().await;
    assert!(
        events::end_offsets(&env.kafka, "missing")
            .unwrap()
            .is_empty(),
        "a missing topic has no offsets yet"
    );
    topic(&env.brokers, "ends", 3).await;
    assert_eq!(
        events::end_offsets(&env.kafka, "ends")
            .unwrap()
            .values()
            .sum::<i64>(),
        0,
        "a fresh topic answers right after creation"
    );
    for i in 0..30 {
        enqueue(&env.pool, "ends", &format!("k{i}"), "v", true).await;
    }
    let _relay = relay(&env);
    eventually("an empty outbox", async || {
        count(&env.pool, "SELECT count(*) FROM outbox").await == 0
    })
    .await;
    let ends = events::end_offsets(&env.kafka, "ends").unwrap();
    assert_eq!(ends.keys().copied().collect::<Vec<_>>(), vec![0, 1, 2]);
    assert_eq!(ends.values().sum::<i64>(), 30);
    for _ in 0..20 {
        assert_eq!(
            events::end_offsets(&env.kafka, "ends").unwrap(),
            ends,
            "every fresh client sees the same ends"
        );
    }
}

async fn rpk(env: &Env, args: &str) {
    let command =
        format!("rpk {args} -X user=admin -X pass=admin-password -X sasl.mechanism=SCRAM-SHA-256");
    let mut result = env
        .redpanda
        .exec(ExecCommand::new(["bash", "-c", &command]))
        .await
        .unwrap();
    let output = String::from_utf8(result.stdout_to_vec().await.unwrap()).unwrap();
    assert_eq!(
        result.exit_code().await.unwrap(),
        Some(0),
        "{command}: {output}"
    );
}

#[tokio::test]
async fn a_service_works_with_only_its_own_grants() {
    let env = start(true).await;
    rpk(
        &env,
        "security user create worktime --password secret --mechanism SCRAM-SHA-256",
    )
    .await;
    for grant in [
        "--operation create,write,describe --topic own",
        "--operation read,describe --topic foreign",
        "--operation write,describe --topic foreign.dlq",
        "--operation describe --group worktime",
    ] {
        rpk(
            &env,
            &format!("security acl create --allow-principal User:worktime {grant}"),
        )
        .await;
    }
    let admin = events::Kafka::new(&env.brokers, "admin", "admin-password");
    events::ensure_topics(&admin, &["foreign", "foreign.dlq"])
        .await
        .unwrap();
    let kafka = events::Kafka::new(&env.brokers, "worktime", "secret");
    events::ensure_topics(&kafka, &["own"]).await.unwrap();
    assert!(
        events::ensure_topics(&kafka, &["someone-elses"])
            .await
            .is_err()
    );
    let wrong = events::Kafka::new(&env.brokers, "worktime", "wrong");
    let refused = tokio::task::spawn_blocking(move || events::end_offsets(&wrong, "own"));
    assert!(refused.await.unwrap().is_err());

    let owner = events::producer(&admin).unwrap();
    for key in ["a", "poison", "b"] {
        owner
            .send(
                FutureRecord::to("foreign").key(key).payload(key),
                Duration::from_secs(10),
            )
            .await
            .unwrap();
    }
    let mut consumer = Consumer::new(env.pool.clone(), &kafka, "foreign", Refusing);
    consumer.retry_delays = vec![Duration::from_millis(10)];
    let _running = tokio::spawn(async move { consumer.run(std::future::pending()).await });
    eventually("the healthy events", async || {
        count(&env.pool, "SELECT count(*) FROM seen").await == 2
    })
    .await;
    let watched = kafka.clone();
    let dead = tokio::task::spawn_blocking(move || events::end_offsets(&watched, "foreign.dlq"));
    assert_eq!(dead.await.unwrap().unwrap().values().sum::<i64>(), 1);

    let service = events::producer(&kafka).unwrap();
    let own = service
        .send(
            FutureRecord::to("own").key("k").payload("v"),
            Duration::from_secs(10),
        )
        .await;
    assert!(own.is_ok(), "{own:?}");
    let forged = service
        .send(
            FutureRecord::to("foreign").key("k").payload("v"),
            Duration::from_secs(10),
        )
        .await;
    assert_eq!(
        forged.unwrap_err().0.rdkafka_error_code(),
        Some(RDKafkaErrorCode::TopicAuthorizationFailed)
    );
}
