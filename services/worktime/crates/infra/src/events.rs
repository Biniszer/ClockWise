use std::collections::{BTreeMap, HashMap};
use std::future::Future;
use std::pin::Pin;
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering};
use std::time::Duration;

use rdkafka::config::ClientConfig;
use rdkafka::consumer::{BaseConsumer, Consumer as _, StreamConsumer};
use rdkafka::message::{BorrowedMessage, Header, Headers, OwnedHeaders};
use rdkafka::producer::{FutureProducer, FutureRecord};
use rdkafka::types::RDKafkaRespErr;
use rdkafka::{Message, Offset, TopicPartitionList};
use sqlx::postgres::PgListener;
use sqlx::{PgConnection, PgPool, Row};
use uuid::Uuid;

use crate::health::Check;

pub const SCHEMA: &str = "
CREATE TABLE IF NOT EXISTS outbox (
    id bigserial PRIMARY KEY,
    topic text NOT NULL,
    key bytea NOT NULL,
    ce_id uuid NOT NULL,
    ce_type text NOT NULL,
    ce_source text NOT NULL,
    payload bytea,
    traceparent text,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS consumer_offsets (
    topic text NOT NULL,
    partition integer NOT NULL,
    next_offset bigint NOT NULL,
    saved_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (topic, partition)
);
CREATE TABLE IF NOT EXISTS consumer_rebuilds (
    topic text NOT NULL,
    partition integer NOT NULL,
    target bigint NOT NULL,
    PRIMARY KEY (topic, partition)
);
CREATE UNLOGGED TABLE IF NOT EXISTS rebuild_keys (
    topic text NOT NULL,
    key bytea NOT NULL,
    PRIMARY KEY (topic, key)
);
";

const CHANNEL: &str = "outbox";
const RELAY_LOCK: i64 = 0x0C10_C000_0001;
const RELAY_BATCH: i64 = 5_000;
const POLL: Duration = Duration::from_secs(1);
const METADATA_TIMEOUT: Duration = Duration::from_secs(10);
const BATCH_WINDOW: Duration = Duration::from_millis(20);
const MAX_BATCH: usize = 1_000;

pub type Error = Box<dyn std::error::Error + Send + Sync>;

#[derive(Debug, Clone)]
pub struct Event {
    pub topic: String,
    pub event_type: String,
    pub source: String,
    pub key: Vec<u8>,
    pub id: Uuid,
    pub payload: Option<Vec<u8>>,
}

#[derive(Debug, Clone)]
pub struct Received {
    pub topic: String,
    pub partition: i32,
    pub offset: i64,
    pub key: Vec<u8>,
    pub payload: Option<Vec<u8>>,
    pub id: Option<Uuid>,
    pub event_type: String,
    pub source: String,
    headers: Vec<(String, Vec<u8>)>,
}

pub async fn enqueue(conn: &mut PgConnection, e: &Event) -> sqlx::Result<()> {
    sqlx::query(
        "INSERT INTO outbox (topic, key, ce_id, ce_type, ce_source, payload, traceparent)
         VALUES ($1, $2, $3, $4, $5, $6, $7)",
    )
    .bind(&e.topic)
    .bind(&e.key)
    .bind(e.id)
    .bind(&e.event_type)
    .bind(&e.source)
    .bind(&e.payload)
    .bind(traceparent())
    .execute(&mut *conn)
    .await?;
    sqlx::query("SELECT pg_notify($1, '')")
        .bind(CHANNEL)
        .execute(&mut *conn)
        .await?;
    Ok(())
}

const GROUP: &str = "worktime";

#[derive(Clone)]
pub struct Kafka {
    pub brokers: String,
    credentials: Option<(String, String)>,
}

impl Kafka {
    pub fn new(brokers: &str, username: &str, password: &str) -> Self {
        Self {
            brokers: brokers.to_owned(),
            credentials: Some((username.to_owned(), password.to_owned())),
        }
    }

    pub fn without_password(brokers: &str) -> Self {
        Self {
            brokers: brokers.to_owned(),
            credentials: None,
        }
    }

    fn config(&self) -> ClientConfig {
        let mut config = ClientConfig::new();
        config.set("bootstrap.servers", &self.brokers);
        if let Some((username, password)) = &self.credentials {
            config
                .set("security.protocol", "SASL_PLAINTEXT")
                .set("sasl.mechanism", "SCRAM-SHA-256")
                .set("sasl.username", username)
                .set("sasl.password", password);
        }
        config
    }
}

pub fn producer(kafka: &Kafka) -> Result<FutureProducer, rdkafka::error::KafkaError> {
    kafka
        .config()
        .set("enable.idempotence", "true")
        .set("acks", "all")
        .create()
}

pub struct Relay {
    pub pool: PgPool,
    pub producer: FutureProducer,
}

impl Relay {
    pub async fn run(&self, shutdown: impl Future<Output = ()>) {
        tokio::pin!(shutdown);
        loop {
            match self.lead(shutdown.as_mut()).await {
                Ok(true) => return,
                Ok(false) => {}
                Err(e) => tracing::error!(error = %e, "outbox relay"),
            }
            tokio::select! {
                () = &mut shutdown => return,
                () = tokio::time::sleep(POLL) => {}
            }
        }
    }

    async fn lead<F: Future<Output = ()>>(&self, mut shutdown: Pin<&mut F>) -> Result<bool, Error> {
        let claim = async {
            let mut lock = self.pool.acquire().await?.detach();
            let locked: bool = sqlx::query_scalar("SELECT pg_try_advisory_lock($1)")
                .bind(RELAY_LOCK)
                .fetch_one(&mut lock)
                .await?;
            if !locked {
                return Ok::<_, Error>(None);
            }
            let mut listener = PgListener::connect_with(&self.pool).await?;
            listener.listen(CHANNEL).await?;
            Ok(Some((lock, listener)))
        };
        let claimed = tokio::select! {
            () = &mut shutdown => return Ok(true),
            claimed = claim => claimed?,
        };
        let Some((_lock, mut listener)) = claimed else {
            return Ok(false);
        };
        loop {
            let wait = if self.drain().await? == RELAY_BATCH {
                Duration::ZERO
            } else {
                POLL
            };
            tokio::select! {
                biased;
                () = &mut shutdown => return Ok(true),
                woken = tokio::time::timeout(wait, listener.recv()) => {
                    if let Ok(Err(e)) = woken {
                        return Err(e.into());
                    }
                }
            }
        }
    }

    async fn drain(&self) -> Result<i64, Error> {
        let rows = sqlx::query(
            r#"SELECT id, topic, key, ce_id, ce_type, ce_source, payload, traceparent,
                    to_char(created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"') AS at
             FROM outbox ORDER BY id LIMIT $1"#,
        )
        .bind(RELAY_BATCH)
        .fetch_all(&self.pool)
        .await?;
        if rows.is_empty() {
            return Ok(0);
        }
        let sent: Vec<i64> = rows.iter().map(|r| r.get::<i64, _>("id")).collect();
        let mut pending = Vec::with_capacity(rows.len());
        for row in &rows {
            let topic: &str = row.get("topic");
            let key: &[u8] = row.get("key");
            let payload: Option<&[u8]> = row.get("payload");
            let id: Uuid = row.get("ce_id");
            let at: String = row.get("at");
            let parent: Option<String> = row.get("traceparent");
            let mut headers = OwnedHeaders::new()
                .insert(header("ce_specversion", "1.0"))
                .insert(header("ce_id", &id.to_string()))
                .insert(header("ce_type", row.get::<&str, _>("ce_type")))
                .insert(header("ce_source", row.get::<&str, _>("ce_source")))
                .insert(header("ce_time", &at))
                .insert(header("content-type", "application/protobuf"));
            if let Some(parent) = &parent {
                headers = headers.insert(header("traceparent", parent));
            }
            let mut record = FutureRecord::<[u8], [u8]>::to(topic)
                .key(key)
                .headers(headers);
            if let Some(payload) = payload {
                record = record.payload(payload);
            }
            pending.push(self.producer.send_result(record).map_err(|(e, _)| e)?);
        }
        for delivery in pending {
            delivery.await?.map_err(|(e, _)| e)?;
        }
        sqlx::query("DELETE FROM outbox WHERE id = ANY($1)")
            .bind(&sent)
            .execute(&self.pool)
            .await?;
        Ok(i64::try_from(rows.len()).unwrap_or(RELAY_BATCH))
    }
}

fn traceparent() -> Option<String> {
    use opentelemetry::propagation::TextMapPropagator as _;
    use tracing_opentelemetry::OpenTelemetrySpanExt as _;
    let mut carrier = HashMap::new();
    opentelemetry_sdk::propagation::TraceContextPropagator::new()
        .inject_context(&tracing::Span::current().context(), &mut carrier);
    carrier.remove("traceparent")
}

fn header<'a>(key: &'a str, value: &'a str) -> Header<'a, &'a str> {
    Header {
        key,
        value: Some(value),
    }
}

pub trait Handler: Send + Sync {
    fn handle<'a>(
        &'a self,
        conn: &'a mut PgConnection,
        batch: &'a [Received],
    ) -> impl Future<Output = Result<(), Error>> + Send + 'a;

    fn copy_keys(&self) -> Option<&'static str> {
        None
    }

    fn live<'a>(
        &'a self,
        _conn: &'a mut PgConnection,
        _batch: &'a [Received],
    ) -> impl Future<Output = Result<(), Error>> + Send + 'a {
        async { Ok(()) }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum Mode {
    CatchingUp,
    Live,
    Rebuilding,
}

pub struct Consumer<H> {
    pub pool: PgPool,
    pub kafka: Kafka,
    pub topic: String,
    pub handler: H,
    pub retry_delays: Vec<Duration>,
    ready: Arc<AtomicBool>,
}

impl<H: Handler> Consumer<H> {
    pub fn new(pool: PgPool, kafka: &Kafka, topic: &str, handler: H) -> Self {
        Self {
            pool,
            kafka: kafka.clone(),
            topic: topic.to_owned(),
            handler,
            retry_delays: vec![
                Duration::from_millis(100),
                Duration::from_secs(1),
                Duration::from_secs(5),
            ],
            ready: Arc::new(AtomicBool::new(false)),
        }
    }

    pub fn readiness(&self) -> Check {
        let ready = self.ready.clone();
        (
            "copies",
            Arc::new(move || {
                let ready = ready.load(Ordering::Relaxed);
                Box::pin(async move {
                    if ready {
                        Ok(())
                    } else {
                        Err("not caught up since start".to_owned())
                    }
                })
            }),
        )
    }

    pub fn is_ready(&self) -> bool {
        self.ready.load(Ordering::Relaxed)
    }

    pub async fn run(&self, shutdown: impl Future<Output = ()>) {
        tokio::pin!(shutdown);
        loop {
            tokio::select! {
                () = &mut shutdown => return,
                result = self.lead() => {
                    if let Err(e) = result {
                        tracing::error!(topic = %self.topic, error = %e, "consumer");
                    }
                }
            }
            tokio::select! {
                () = &mut shutdown => return,
                () = tokio::time::sleep(POLL) => {}
            }
        }
    }

    async fn lead(&self) -> Result<(), Error> {
        let mut lock = self.pool.acquire().await?.detach();
        let locked: bool =
            sqlx::query_scalar("SELECT pg_try_advisory_lock(hashtextextended($1, 0))")
                .bind(&self.topic)
                .fetch_one(&mut lock)
                .await?;
        if !locked {
            self.ready.store(true, Ordering::Relaxed);
            return Ok(());
        }
        let mut stored: HashMap<i32, i64> =
            sqlx::query_as("SELECT partition, next_offset FROM consumer_offsets WHERE topic = $1")
                .bind(&self.topic)
                .fetch_all(&self.pool)
                .await?
                .into_iter()
                .collect();
        let mut rebuild: Option<BTreeMap<i32, i64>> = Some(
            sqlx::query_as("SELECT partition, target FROM consumer_rebuilds WHERE topic = $1")
                .bind(&self.topic)
                .fetch_all(&self.pool)
                .await?
                .into_iter()
                .collect(),
        )
        .filter(|targets: &BTreeMap<i32, i64>| !targets.is_empty());
        if rebuild.is_some() {
            if stored.values().any(|&n| n > 0) && !self.keys_seen().await? {
                tracing::warn!(topic = %self.topic, "rebuild keys lost, rebuilding from the start");
                sqlx::query("DELETE FROM consumer_offsets WHERE topic = $1")
                    .bind(&self.topic)
                    .execute(&self.pool)
                    .await?;
                stored.clear();
            }
            self.ready.store(true, Ordering::Relaxed);
        }
        let (kafka, topic) = (self.kafka.clone(), self.topic.clone());
        let ends = tokio::task::spawn_blocking(move || end_offsets(&kafka, &topic)).await??;
        if ends.is_empty() {
            self.ready.store(true, Ordering::Relaxed);
            return Err(format!("topic does not exist yet: {}", self.topic).into());
        }
        let mut next: BTreeMap<i32, i64> = BTreeMap::new();
        let mut assignment = TopicPartitionList::new();
        for &partition in ends.keys() {
            let offset = stored.get(&partition).copied();
            next.insert(partition, offset.unwrap_or(0));
            assignment.add_partition_offset(
                &self.topic,
                partition,
                offset.map_or(Offset::Beginning, Offset::Offset),
            )?;
        }
        let mut caught_up = self.update_ready(&next, &ends);

        let consumer: StreamConsumer = self
            .kafka
            .config()
            .set("group.id", GROUP)
            .set("enable.auto.commit", "false")
            .set("enable.auto.offset.store", "false")
            .create()?;
        consumer.assign(&assignment)?;
        let dead_letters = producer(&self.kafka)?;
        loop {
            if let Some(targets) = &rebuild
                && targets
                    .iter()
                    .all(|(p, target)| next.get(p).copied().unwrap_or(0) >= *target)
            {
                self.finish_rebuild().await?;
                rebuild = None;
            }
            let first = consumer.recv().await?;
            let mut batch = vec![received(&first)];
            while batch.len() < MAX_BATCH {
                match tokio::time::timeout(BATCH_WINDOW, consumer.recv()).await {
                    Ok(message) => batch.push(received(&message?)),
                    Err(_) => break,
                }
            }
            let mut by_partition: BTreeMap<i32, Vec<Received>> = BTreeMap::new();
            for r in batch {
                by_partition.entry(r.partition).or_default().push(r);
            }
            for (partition, records) in by_partition {
                let mode = match (rebuild.is_some(), caught_up) {
                    (true, _) => Mode::Rebuilding,
                    (false, true) => Mode::Live,
                    (false, false) => Mode::CatchingUp,
                };
                self.process(&dead_letters, &records, mode).await?;
                if let Some(last) = records.last() {
                    next.insert(partition, last.offset + 1);
                }
            }
            caught_up = self.update_ready(&next, &ends) || caught_up;
        }
    }

    async fn process(
        &self,
        dead_letters: &FutureProducer,
        batch: &[Received],
        mode: Mode,
    ) -> Result<(), Error> {
        let rebuilding = mode == Mode::Rebuilding;
        if self.commit(batch, mode).await.is_ok() {
            return Ok(());
        }
        for one in batch {
            let mut result = self.commit(std::slice::from_ref(one), mode).await;
            for delay in &self.retry_delays {
                if result.is_ok() {
                    break;
                }
                tokio::time::sleep(*delay).await;
                result = self.commit(std::slice::from_ref(one), mode).await;
            }
            if let Err(e) = result {
                tracing::warn!(topic = %self.topic, offset = one.offset, ce_id = ?one.id, error = %e, "event to dead letter topic");
                let mut headers = OwnedHeaders::new();
                for (k, v) in &one.headers {
                    headers = headers.insert(Header {
                        key: k.as_str(),
                        value: Some(v.as_slice()),
                    });
                }
                let error = e.to_string();
                headers = headers.insert(header("x-error", &error));
                let dlq = format!("{}.dlq", self.topic);
                let mut record = FutureRecord::<[u8], [u8]>::to(&dlq)
                    .key(&one.key)
                    .headers(headers);
                if let Some(payload) = &one.payload {
                    record = record.payload(payload);
                }
                dead_letters
                    .send(record, Duration::from_secs(30))
                    .await
                    .map_err(|(e, _)| e)?;
                if rebuilding {
                    mark_seen(&self.pool, &self.topic, std::slice::from_ref(one)).await?;
                }
                save_offset(&self.pool, &self.topic, one.partition, one.offset + 1).await?;
            }
        }
        Ok(())
    }

    async fn commit(&self, batch: &[Received], mode: Mode) -> Result<(), Error> {
        let Some(last) = batch.last() else {
            return Ok(());
        };
        let mut tx = self.pool.begin().await?;
        self.handler.handle(&mut tx, batch).await?;
        if mode == Mode::Live {
            self.handler.live(&mut tx, batch).await?;
        }
        if mode == Mode::Rebuilding {
            mark_seen(&mut *tx, &self.topic, batch).await?;
        }
        save_offset(&mut *tx, &self.topic, last.partition, last.offset + 1).await?;
        tx.commit().await?;
        Ok(())
    }

    fn update_ready(&self, next: &BTreeMap<i32, i64>, ends: &BTreeMap<i32, i64>) -> bool {
        let caught_up = ends
            .iter()
            .all(|(p, end)| next.get(p).copied().unwrap_or(0) >= *end);
        if caught_up {
            self.ready.store(true, Ordering::Relaxed);
        }
        caught_up
    }

    async fn keys_seen(&self) -> sqlx::Result<bool> {
        sqlx::query_scalar("SELECT EXISTS (SELECT 1 FROM rebuild_keys WHERE topic = $1)")
            .bind(&self.topic)
            .fetch_one(&self.pool)
            .await
    }

    async fn finish_rebuild(&self) -> Result<(), Error> {
        let orphans: Vec<String> = match self.handler.copy_keys() {
            Some(keys) => {
                sqlx::query_scalar(sqlx::AssertSqlSafe(format!(
                    "SELECT c.k FROM ({keys}) c(k) WHERE NOT EXISTS (
                         SELECT 1 FROM rebuild_keys r WHERE r.topic = $1 AND r.key = convert_to(c.k, 'UTF8'))"
                )))
                .bind(&self.topic)
                .fetch_all(&self.pool)
                .await?
            }
            None => Vec::new(),
        };
        for chunk in orphans.chunks(MAX_BATCH) {
            let batch: Vec<Received> = chunk
                .iter()
                .map(|k| Received {
                    topic: self.topic.clone(),
                    partition: -1,
                    offset: -1,
                    key: k.as_bytes().to_vec(),
                    payload: None,
                    id: None,
                    event_type: String::new(),
                    source: String::new(),
                    headers: Vec::new(),
                })
                .collect();
            let mut tx = self.pool.begin().await?;
            self.handler.handle(&mut tx, &batch).await?;
            mark_seen(&mut *tx, &self.topic, &batch).await?;
            tx.commit().await?;
        }
        let mut tx = self.pool.begin().await?;
        for query in [
            "DELETE FROM rebuild_keys WHERE topic = $1",
            "DELETE FROM consumer_rebuilds WHERE topic = $1",
        ] {
            sqlx::query(query)
                .bind(&self.topic)
                .execute(&mut *tx)
                .await?;
        }
        tx.commit().await?;
        tracing::info!(topic = %self.topic, orphans = orphans.len(), "rebuild finished");
        Ok(())
    }
}

async fn mark_seen<'e>(
    ex: impl sqlx::PgExecutor<'e>,
    topic: &str,
    batch: &[Received],
) -> sqlx::Result<()> {
    let keys: Vec<&[u8]> = batch.iter().map(|r| r.key.as_slice()).collect();
    sqlx::query(
        "INSERT INTO rebuild_keys (topic, key) SELECT $1, k FROM unnest($2::bytea[]) k
         ON CONFLICT DO NOTHING",
    )
    .bind(topic)
    .bind(keys)
    .execute(ex)
    .await?;
    Ok(())
}

pub async fn reset_offsets(
    pool: &PgPool,
    kafka: &Kafka,
    topic: &str,
    window: bool,
) -> Result<(), Error> {
    let mut conn = pool.acquire().await?;
    let locked: bool = sqlx::query_scalar("SELECT pg_try_advisory_lock(hashtextextended($1, 0))")
        .bind(topic)
        .fetch_one(&mut *conn)
        .await?;
    if !locked {
        return Err(format!("consumer of the topic is running: {topic}").into());
    }
    let result = async {
        let (b, t) = (kafka.clone(), topic.to_owned());
        let ends = tokio::task::spawn_blocking(move || end_offsets(&b, &t)).await??;
        if ends.is_empty() {
            return Err::<(), Error>(format!("unknown topic: {topic}").into());
        }
        let mut tx = sqlx::Connection::begin(&mut *conn).await?;
        for query in [
            "DELETE FROM consumer_offsets WHERE topic = $1",
            "DELETE FROM rebuild_keys WHERE topic = $1",
            "DELETE FROM consumer_rebuilds WHERE topic = $1",
        ] {
            sqlx::query(query).bind(topic).execute(&mut *tx).await?;
        }
        let targets = if window { BTreeMap::new() } else { ends };
        for (partition, target) in targets {
            sqlx::query(
                "INSERT INTO consumer_rebuilds (topic, partition, target) VALUES ($1, $2, $3)",
            )
            .bind(topic)
            .bind(partition)
            .bind(target)
            .execute(&mut *tx)
            .await?;
        }
        tx.commit().await?;
        Ok(())
    }
    .await;
    sqlx::query("SELECT pg_advisory_unlock(hashtextextended($1, 0))")
        .bind(topic)
        .execute(&mut *conn)
        .await?;
    result
}

pub const REPUBLISH_BATCH: i64 = 1_000;
pub const REPUBLISH_BACKLOG: i64 = 100_000;

pub type Page = for<'c> fn(
    &'c mut PgConnection,
    Option<jiff::Timestamp>,
    Option<String>,
    i64,
) -> std::pin::Pin<
    Box<dyn Future<Output = Result<(Vec<Event>, Option<String>), Error>> + Send + 'c>,
>;

#[derive(Clone, Copy)]
pub struct Source {
    pub topic: &'static str,
    pub tables: &'static [&'static str],
    pub page: Page,
}

pub async fn republish(
    pool: &PgPool,
    kafka: &Kafka,
    sources: &[Source],
    since: Option<jiff::Timestamp>,
) -> Result<(), Error> {
    let relay = Relay {
        pool: pool.clone(),
        producer: producer(kafka)?,
    };
    let (stop, stopped) = tokio::sync::oneshot::channel::<()>();
    let relay = tokio::spawn(async move {
        relay
            .run(async {
                let _ = stopped.await;
            })
            .await;
    });
    let result = async {
        for source in sources {
            let started = std::time::Instant::now();
            let keys = republish_source(pool, source, since).await?;
            tracing::info!(
                topic = source.topic,
                since = ?since,
                keys,
                seconds = started.elapsed().as_secs_f64(),
                "republished"
            );
        }
        let last: i64 = sqlx::query_scalar("SELECT coalesce(max(id), 0) FROM outbox")
            .fetch_one(pool)
            .await?;
        while sqlx::query_scalar::<_, bool>("SELECT EXISTS (SELECT 1 FROM outbox WHERE id <= $1)")
            .bind(last)
            .fetch_one(pool)
            .await?
        {
            tokio::time::sleep(Duration::from_millis(200)).await;
        }
        Ok::<(), Error>(())
    }
    .await;
    let _ = stop.send(());
    relay.await?;
    result
}

async fn republish_source(
    pool: &PgPool,
    source: &Source,
    since: Option<jiff::Timestamp>,
) -> Result<usize, Error> {
    let lock = format!("LOCK TABLE {} IN SHARE MODE", source.tables.join(", "));
    let (mut total, mut after) = (0, None);
    loop {
        while sqlx::query_scalar::<_, i64>("SELECT coalesce(max(id) - min(id), 0) FROM outbox")
            .fetch_one(pool)
            .await?
            >= REPUBLISH_BACKLOG
        {
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
        let mut tx = pool.begin().await?;
        sqlx::query(sqlx::AssertSqlSafe(lock.clone()))
            .execute(&mut *tx)
            .await?;
        let (page, last) = (source.page)(&mut tx, since, after, REPUBLISH_BATCH).await?;
        enqueue_all(&mut tx, &page).await?;
        tx.commit().await?;
        total += page.len();
        if i64::try_from(page.len()).unwrap_or(0) < REPUBLISH_BATCH {
            return Ok(total);
        }
        after = last;
    }
}

pub const RESTORE_WINDOW: jiff::SignedDuration = jiff::SignedDuration::from_hours(7 * 24);

pub async fn auto_since(
    pool: &PgPool,
    sources: &[Source],
) -> Result<Option<jiff::Timestamp>, Error> {
    let mut latest: Option<i64> = None;
    for table in sources.iter().flat_map(|s| s.tables) {
        let has: bool = sqlx::query_scalar(
            "SELECT EXISTS (SELECT 1 FROM pg_attribute
             WHERE attrelid = $1::regclass AND attname = 'changed_at' AND NOT attisdropped)",
        )
        .bind(table)
        .fetch_one(pool)
        .await?;
        if !has {
            continue;
        }
        let at: Option<i64> = sqlx::query_scalar(sqlx::AssertSqlSafe(format!(
            "SELECT (extract(epoch FROM max(changed_at)) * 1000000)::bigint FROM {table}"
        )))
        .fetch_one(pool)
        .await?;
        latest = latest.max(at);
    }
    latest
        .map(|us| Ok(jiff::Timestamp::from_microsecond(us)?.checked_sub(RESTORE_WINDOW)?))
        .transpose()
}

pub async fn oldest_saved(pool: &PgPool, topic: &str) -> Result<Option<jiff::Timestamp>, Error> {
    let at: Option<i64> = sqlx::query_scalar(
        "SELECT (extract(epoch FROM min(saved_at)) * 1000000)::bigint FROM consumer_offsets WHERE topic = $1",
    )
    .bind(topic)
    .fetch_one(pool)
    .await?;
    Ok(at.map(jiff::Timestamp::from_microsecond).transpose()?)
}

pub async fn enqueue_all(conn: &mut PgConnection, page: &[Event]) -> sqlx::Result<()> {
    if page.is_empty() {
        return Ok(());
    }
    sqlx::query(
        "INSERT INTO outbox (topic, key, ce_id, ce_type, ce_source, payload)
         SELECT * FROM unnest($1::text[], $2::bytea[], $3::uuid[], $4::text[], $5::text[], $6::bytea[])",
    )
    .bind(page.iter().map(|e| e.topic.as_str()).collect::<Vec<_>>())
    .bind(page.iter().map(|e| e.key.as_slice()).collect::<Vec<_>>())
    .bind(page.iter().map(|e| e.id).collect::<Vec<_>>())
    .bind(page.iter().map(|e| e.event_type.as_str()).collect::<Vec<_>>())
    .bind(page.iter().map(|e| e.source.as_str()).collect::<Vec<_>>())
    .bind(page.iter().map(|e| e.payload.as_deref()).collect::<Vec<_>>())
    .execute(&mut *conn)
    .await?;
    sqlx::query("SELECT pg_notify($1, '')")
        .bind(CHANNEL)
        .execute(&mut *conn)
        .await?;
    Ok(())
}

async fn save_offset<'e>(
    ex: impl sqlx::PgExecutor<'e>,
    topic: &str,
    partition: i32,
    next: i64,
) -> sqlx::Result<()> {
    sqlx::query(
        "INSERT INTO consumer_offsets (topic, partition, next_offset) VALUES ($1, $2, $3)
         ON CONFLICT (topic, partition) DO UPDATE SET next_offset = EXCLUDED.next_offset, saved_at = now()",
    )
    .bind(topic)
    .bind(partition)
    .bind(next)
    .execute(ex)
    .await?;
    Ok(())
}

pub fn end_offsets(kafka: &Kafka, topic: &str) -> Result<BTreeMap<i32, i64>, Error> {
    let client: BaseConsumer = kafka.config().set("group.id", GROUP).create()?;
    let metadata = client.fetch_metadata(Some(topic), METADATA_TIMEOUT)?;
    let mut out = BTreeMap::new();
    for t in metadata.topics() {
        match t.error() {
            Some(RDKafkaRespErr::RD_KAFKA_RESP_ERR_UNKNOWN_TOPIC_OR_PART) => {
                return Ok(BTreeMap::new());
            }
            Some(e) => return Err(format!("topic {topic}: {e:?}").into()),
            None => {}
        }
        for p in t.partitions() {
            let (_, high) = client.fetch_watermarks(topic, p.id(), METADATA_TIMEOUT)?;
            out.insert(p.id(), high);
        }
    }
    Ok(out)
}

fn received(m: &BorrowedMessage<'_>) -> Received {
    let mut headers = Vec::new();
    let (mut id, mut event_type, mut source) = (None, String::new(), String::new());
    if let Some(h) = m.headers() {
        for x in h.iter() {
            let value = x.value.unwrap_or_default().to_vec();
            let text = String::from_utf8_lossy(&value).into_owned();
            match x.key {
                "ce_id" => id = Uuid::parse_str(&text).ok(),
                "ce_type" => event_type = text,
                "ce_source" => source = text,
                _ => {}
            }
            headers.push((x.key.to_owned(), value));
        }
    }
    Received {
        topic: m.topic().to_owned(),
        partition: m.partition(),
        offset: m.offset(),
        key: m.key().unwrap_or_default().to_vec(),
        payload: m.payload().map(<[u8]>::to_vec),
        id,
        event_type,
        source,
        headers,
    }
}

pub async fn ensure_topics(kafka: &Kafka, topics: &[&str]) -> Result<(), Error> {
    let admin: rdkafka::admin::AdminClient<rdkafka::client::DefaultClientContext> =
        kafka.config().create()?;
    let new: Vec<_> = topics
        .iter()
        .map(|t| {
            rdkafka::admin::NewTopic::new(t, -1, rdkafka::admin::TopicReplication::Fixed(-1))
                .set("cleanup.policy", "compact")
        })
        .collect();
    let options =
        rdkafka::admin::AdminOptions::new().operation_timeout(Some(Duration::from_secs(10)));
    for result in admin.create_topics(&new, &options).await? {
        if let Err((topic, code)) = result
            && code != rdkafka::types::RDKafkaErrorCode::TopicAlreadyExists
        {
            return Err(format!("create topic {topic}: {code}").into());
        }
    }
    Ok(())
}
