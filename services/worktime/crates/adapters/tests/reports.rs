#![allow(clippy::unwrap_used, reason = "integration test")]

#[allow(dead_code, reason = "helpers shared by several test binaries")]
mod common;

use std::io::Read;
use std::sync::Arc;
use std::time::Duration;

use adapters::corrections::{self, Correction, Days, NewAttendanceEvent, Op};
use adapters::proto::clockwise::worktime::v1::EmploymentResult;
use adapters::reports;
use common::*;
use engine::{AttendanceEventId, AttendanceEventKind, CorrectionId, DateRange, PersonId};
use jiff::civil::date;
use object_store::ObjectStoreExt;
use object_store::aws::{AmazonS3, AmazonS3Builder};
use prost::Message;
use sqlx::PgPool;
use testcontainers_modules::testcontainers::core::{ExecCommand, IntoContainerPort, WaitFor};
use testcontainers_modules::testcontainers::runners::AsyncRunner;
use testcontainers_modules::testcontainers::{ContainerAsync, GenericImage, ImageExt};
use uuid::Uuid;

const KEY: &str = "clockwise";
const SECRET: &str = "clockwise-secret";
const BUCKET: &str = "test-worktime";

async fn s3() -> (ContainerAsync<GenericImage>, Arc<AmazonS3>) {
    let rustfs = GenericImage::new("rustfs/rustfs", "1.0.4")
        .with_exposed_port(9000.tcp())
        .with_wait_for(WaitFor::millis(500))
        .with_env_var("RUSTFS_ACCESS_KEY", KEY)
        .with_env_var("RUSTFS_SECRET_KEY", SECRET)
        .start()
        .await
        .unwrap();
    let create = format!(
        "curl -s -o /dev/null -w '%{{http_code}}' --aws-sigv4 aws:amz:us-east-1:s3 --user {KEY}:{SECRET} \
         -X PUT http://localhost:9000/{BUCKET}"
    );
    let mut created = false;
    for _ in 0..60 {
        let mut out = rustfs
            .exec(ExecCommand::new(["sh", "-c", &create]))
            .await
            .unwrap();
        let code = String::from_utf8(out.stdout_to_vec().await.unwrap()).unwrap();
        if code == "200" {
            created = true;
            break;
        }
        tokio::time::sleep(Duration::from_millis(250)).await;
    }
    assert!(created, "bucket not created");
    let port = rustfs.get_host_port_ipv4(9000).await.unwrap();
    let store = AmazonS3Builder::new()
        .with_endpoint(format!("http://127.0.0.1:{port}"))
        .with_allow_http(true)
        .with_region("us-east-1")
        .with_access_key_id(KEY)
        .with_secret_access_key(SECRET)
        .with_bucket_name(BUCKET)
        .build()
        .unwrap();
    (rustfs, Arc::new(store))
}

fn threads() -> Arc<rayon::ThreadPool> {
    Arc::new(
        rayon::ThreadPoolBuilder::new()
            .num_threads(4)
            .build()
            .unwrap(),
    )
}

fn year() -> DateRange {
    DateRange {
        start: date(2026, 1, 1),
        end: date(2026, 12, 31),
    }
}

async fn seed(pool: &PgPool, people: u64) -> Vec<PersonId> {
    let generated: Vec<_> = (0..people)
        .map(|i| {
            (
                synth::person_id(i),
                synth::generate(synth::DEFAULT_SEED, i, 2026),
            )
        })
        .collect();
    let refs: Vec<_> = generated.iter().map(|(p, input)| (*p, input)).collect();
    let mut tx = pool.begin().await.unwrap();
    adapters::fixtures::insert(&mut tx, &refs).await.unwrap();
    tx.commit().await.unwrap();
    generated.into_iter().map(|(p, _)| p).collect()
}

async fn status(pool: &PgPool, job: Uuid) -> (String, i32, Option<String>, Option<String>) {
    sqlx::query_as("SELECT status, attempts, error, result_url FROM report_jobs WHERE id = $1")
        .bind(job)
        .fetch_one(pool)
        .await
        .unwrap()
}

#[tokio::test]
async fn two_workers_do_every_job_exactly_once() {
    let (_pg, pool) = db().await;
    let (_rustfs, store) = s3().await;
    let people = seed(&pool, 20).await;
    let mut jobs = Vec::new();
    for pair in people.chunks(2) {
        let id = Uuid::now_v7();
        assert!(reports::enqueue(&pool, id, pair, year()).await.unwrap());
        jobs.push(id);
    }
    let worker = || {
        let (pool, store, threads) = (pool.clone(), store.clone(), threads());
        tokio::spawn(async move {
            let mut done = Vec::new();
            while let Some(job) = reports::process_next(&pool, &store, &threads)
                .await
                .unwrap()
            {
                done.push(job);
            }
            done
        })
    };

    let (a, b) = (worker(), worker());
    let mut done = a.await.unwrap();
    done.extend(b.await.unwrap());

    done.sort();
    jobs.sort();
    assert_eq!(done, jobs);
    for job in jobs {
        assert_eq!(status(&pool, job).await.0, "done");
    }
}

#[tokio::test]
async fn a_job_of_a_dead_worker_returns_to_the_queue_and_fails_on_the_third_attempt() {
    let (_pg, pool) = db().await;
    let job = Uuid::now_v7();
    reports::enqueue(&pool, job, &[PersonId(id(1))], year())
        .await
        .unwrap();
    let die = || async {
        let claimed = reports::claim(&pool).await.unwrap().unwrap();
        sqlx::query("UPDATE report_jobs SET started_at = now() - interval '1 hour' WHERE id = $1")
            .bind(claimed.id)
            .execute(&pool)
            .await
            .unwrap();
        reports::requeue_stale(&pool, Duration::from_secs(60))
            .await
            .unwrap();
    };

    die().await;
    assert_eq!(status(&pool, job).await.0, "queued");
    die().await;
    assert_eq!(status(&pool, job).await.0, "queued");
    die().await;

    let (state, attempts, error, _) = status(&pool, job).await;
    assert_eq!((state.as_str(), attempts), ("failed", 3));
    assert!(error.is_some());
    assert!(reports::claim(&pool).await.unwrap().is_none());
}

#[tokio::test]
async fn the_same_job_id_is_enqueued_once() {
    let (_pg, pool) = db().await;
    let job = Uuid::now_v7();
    assert!(
        reports::enqueue(&pool, job, &[PersonId(id(1))], year())
            .await
            .unwrap()
    );
    assert!(
        !reports::enqueue(&pool, job, &[PersonId(id(2))], year())
            .await
            .unwrap()
    );
    let count: i64 = sqlx::query_scalar("SELECT count(*) FROM report_jobs")
        .fetch_one(&pool)
        .await
        .unwrap();
    assert_eq!(count, 1);
}

#[tokio::test]
async fn a_new_job_wakes_the_workers_and_a_repeated_one_does_not() {
    let (_pg, pool) = db().await;
    let mut jobs = reports::listen(&pool).await.unwrap();
    let job = Uuid::now_v7();

    reports::enqueue(&pool, job, &[PersonId(id(1))], year())
        .await
        .unwrap();

    tokio::time::timeout(Duration::from_secs(5), jobs.recv())
        .await
        .unwrap()
        .unwrap();
    reports::enqueue(&pool, job, &[PersonId(id(1))], year())
        .await
        .unwrap();
    assert!(
        tokio::time::timeout(Duration::from_millis(300), jobs.recv())
            .await
            .is_err()
    );
}

async fn results(store: &AmazonS3, job: Uuid) -> Vec<EmploymentResult> {
    let compressed = store
        .get(&reports::object_path(job))
        .await
        .unwrap()
        .bytes()
        .await
        .unwrap();
    let mut raw = Vec::new();
    zstd::Decoder::new(&compressed[..])
        .unwrap()
        .read_to_end(&mut raw)
        .unwrap();
    let mut buf = &raw[..];
    let mut read = Vec::new();
    while !buf.is_empty() {
        read.push(EmploymentResult::decode_length_delimited(&mut buf).unwrap());
    }
    read
}

#[tokio::test]
async fn the_result_file_streams_the_engine_results() {
    let (_pg, pool) = db().await;
    let (_rustfs, store) = s3().await;
    let people = seed(&pool, 30).await;
    let job = Uuid::now_v7();
    reports::enqueue(&pool, job, &people, year()).await.unwrap();

    reports::process_next(&pool, &store, &threads())
        .await
        .unwrap();

    let (state, _, error, url) = status(&pool, job).await;
    assert_eq!(state, "done", "{error:?}");
    assert!(url.unwrap().contains("X-Amz-Signature"));
    let read = results(&store, job).await;
    let expected: Vec<EmploymentResult> = (0..30)
        .flat_map(|i| {
            let input = synth::generate(synth::DEFAULT_SEED, i, 2026);
            reports::to_proto(
                synth::person_id(i),
                &engine::calculate(&input, year(), None),
            )
        })
        .collect();
    assert_eq!(read, expected);
    assert!(read.iter().all(|r| !r.days.is_empty()));
}

#[tokio::test]
async fn batches_loaded_ahead_keep_the_order_of_the_job() {
    let (_pg, pool) = db().await;
    let (_rustfs, store) = s3().await;
    let mut people = seed(&pool, 30).await;
    people.reverse();
    let job = Uuid::now_v7();
    reports::enqueue(&pool, job, &people, year()).await.unwrap();
    let claimed = reports::claim(&pool).await.unwrap().unwrap();

    reports::run(&pool, &store, &threads(), &claimed, 7)
        .await
        .unwrap();

    let compressed = store
        .get(&reports::object_path(job))
        .await
        .unwrap()
        .bytes()
        .await
        .unwrap();
    let mut raw = Vec::new();
    zstd::Decoder::new(&compressed[..])
        .unwrap()
        .read_to_end(&mut raw)
        .unwrap();
    let mut buf = &raw[..];
    let mut persons = Vec::new();
    while !buf.is_empty() {
        let r = EmploymentResult::decode_length_delimited(&mut buf).unwrap();
        if persons.last() != Some(&r.person_id) {
            persons.push(r.person_id);
        }
    }
    let expected: Vec<String> = people.iter().map(|p| p.0.to_string()).collect();
    assert_eq!(persons, expected);
}

#[tokio::test]
async fn report_and_calculation_agree_for_a_person_with_a_correction() {
    let (_pg, pool) = db().await;
    let (_rustfs, store) = s3().await;
    let person = seed(&pool, 1).await[0];
    let input = synth::generate(synth::DEFAULT_SEED, 0, 2026);
    let first = *input
        .attendance_events
        .iter()
        .find(|e| {
            e.kind == AttendanceEventKind::In
                && input.time_zone.to_datetime(e.at).date() >= date(2026, 1, 10)
        })
        .unwrap();
    let day = input.time_zone.to_datetime(first.at).date();
    let correction = Correction {
        id: CorrectionId(Uuid::now_v7()),
        person_id: person,
        op: Op::ReplaceAttendanceEvent {
            cancel: first.id,
            add: NewAttendanceEvent {
                id: Some(AttendanceEventId(Uuid::now_v7())),
                at: first.at + jiff::SignedDuration::from_hours(2),
                kind: first.kind,
                remote: first.remote,
            },
        },
        reason: "test".to_owned(),
        author_person_id: person,
        request_id: None,
        created_at: jiff::Timestamp::now(),
        days: Days {
            first: day,
            last: day,
        },
    };
    let mut conn = pool.acquire().await.unwrap();
    assert!(
        corrections::insert_correction(&mut conn, &correction)
            .await
            .unwrap()
    );
    drop(conn);
    let job = Uuid::now_v7();
    reports::enqueue(&pool, job, &[person], year())
        .await
        .unwrap();

    reports::process_next(&pool, &store, &threads())
        .await
        .unwrap();

    let loaded = adapters::load(&pool, &[person], year()).await.unwrap();
    assert_eq!(loaded[0].input.corrections.len(), 1);
    let live = loaded[0].calculate(year(), None);
    let read = results(&store, job).await;
    assert_eq!(read, reports::to_proto(person, &live));
    assert_ne!(
        read,
        reports::to_proto(person, &engine::calculate(&input, year(), None))
    );
}
