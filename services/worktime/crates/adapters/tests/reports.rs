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

    reports::run(&pool, &store, &threads(), &claimed, 7, None)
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

mod request {
    use super::*;
    use adapters::proto::clockwise::common::v1::Date;
    use adapters::proto::clockwise::reports::v1::{
        Binary, Column, Expression, Level, Operator, ReportItem, ReportRequest, column, expression,
    };
    use adapters::proto::clockwise::worktime::v1::{ReportOutcome, ReportState};
    use adapters::report_requests;
    use object_store::PutPayload;
    use object_store::path::Path;
    use std::io::Write;

    fn day(d: jiff::civil::Date) -> Date {
        Date {
            year: i32::from(d.year()),
            month: i32::from(d.month()),
            day: i32::from(d.day()),
        }
    }

    fn measure(code: &str) -> Expression {
        Expression {
            kind: Some(expression::Kind::Measure(code.to_owned())),
        }
    }

    fn constant(v: f64) -> Expression {
        Expression {
            kind: Some(expression::Kind::Constant(v)),
        }
    }

    fn divide(left: Expression, right: Expression) -> Column {
        Column {
            id: String::new(),
            kind: Some(column::Kind::Expression(Expression {
                kind: Some(expression::Kind::Binary(Box::new(Binary {
                    operator: Operator::Divide.into(),
                    left: Some(Box::new(left)),
                    right: Some(Box::new(right)),
                }))),
            })),
        }
    }

    async fn order(pool: &PgPool, store: &AmazonS3, items: &[ReportItem], level: Level) -> Uuid {
        let job = Uuid::now_v7();
        let mut encoder = zstd::Encoder::new(Vec::new(), 3).unwrap();
        for item in items {
            encoder
                .write_all(&item.encode_length_delimited_to_vec())
                .unwrap();
        }
        let path = format!("report-requests/{job}.pb.zst");
        store
            .put(
                &Path::from(path.as_str()),
                PutPayload::from(encoder.finish().unwrap()),
            )
            .await
            .unwrap();
        let request = ReportRequest {
            id: job.to_string(),
            items_path: path,
            item_count: i64::try_from(items.len()).unwrap(),
            columns: vec![
                Column {
                    id: "worked".to_owned(),
                    kind: Some(column::Kind::Measure("worked".to_owned())),
                },
                Column {
                    id: "hours".to_owned(),
                    ..divide(measure("worked"), constant(60.0))
                },
                Column {
                    id: "broken".to_owned(),
                    ..divide(measure("worked"), constant(0.0))
                },
            ],
            level: level.into(),
        }
        .encode_to_vec();
        let mut conn = pool.acquire().await.unwrap();
        for _ in 0..2 {
            report_requests::accept(&mut conn, std::iter::once(request.as_slice()))
                .await
                .unwrap();
        }
        job
    }

    async fn outcome(pool: &PgPool, job: Uuid) -> ReportOutcome {
        let payloads: Vec<Vec<u8>> = sqlx::query_scalar(
            "SELECT payload FROM outbox WHERE topic = 'worktime.report-results' AND key = $1",
        )
        .bind(job.to_string().into_bytes())
        .fetch_all(pool)
        .await
        .unwrap();
        assert_eq!(payloads.len(), 1);
        ReportOutcome::decode(payloads[0].as_slice()).unwrap()
    }

    #[tokio::test]
    async fn a_request_is_cut_to_its_items_columns_and_expressions() {
        let (_pg, pool) = db().await;
        let (_rustfs, store) = s3().await;
        seed(&pool, 3).await;
        let input = synth::generate(synth::DEFAULT_SEED, 0, 2026);
        let employment = input.employments[0].id.0;
        let (from, to) = (date(2026, 2, 1), date(2026, 2, 14));
        let job = order(
            &pool,
            &store,
            &[ReportItem {
                employment_id: employment.to_string(),
                from: Some(day(from)),
                to: Some(day(to)),
            }],
            Level::Day,
        )
        .await;

        reports::process_next(&pool, &store, &threads())
            .await
            .unwrap();

        let (state, _, error, _) = status(&pool, job).await;
        assert_eq!(state, "done", "{error:?}");
        let read = results(&store, job).await;
        assert_eq!(read.len(), 1);
        assert_eq!(read[0].employment_id, employment.to_string());
        assert!(read[0].periods.is_empty());
        let expected: Vec<_> = reports::to_proto(
            synth::person_id(0),
            &engine::calculate(&input, year(), None),
        )
        .into_iter()
        .filter(|r| r.employment_id == employment.to_string())
        .flat_map(|r| r.days)
        .filter(|d| {
            let d = d.date.unwrap();
            (day(from).month, day(from).day) <= (d.month, d.day)
                && (d.month, d.day) <= (day(to).month, day(to).day)
        })
        .collect();
        assert_eq!(read[0].days.len(), expected.len());
        assert!(!expected.is_empty());
        for (got, want) in read[0].days.iter().zip(&expected) {
            assert_eq!(got.date, want.date);
            let worked = want.measures.get("worked").copied();
            assert_eq!(got.measures.get("worked").copied(), worked);
            assert!(got.measures.keys().all(|k| k == "worked"));
            #[allow(clippy::cast_precision_loss, reason = "test minutes")]
            let hours = worked.unwrap_or(0) as f64 / 60.0;
            assert_eq!(got.values.get("hours").copied(), Some(hours));
            assert!(!got.values.contains_key("broken"));
        }
        let outcome = outcome(&pool, job).await;
        assert_eq!(outcome.state, i32::from(ReportState::Done));
        assert_eq!(outcome.path, reports::object_path(job).to_string());
        assert_eq!(outcome.rows, i64::try_from(expected.len()).unwrap());
    }

    #[tokio::test]
    async fn periods_are_kept_only_when_their_last_day_is_allowed() {
        let (_pg, pool) = db().await;
        let (_rustfs, store) = s3().await;
        seed(&pool, 1).await;
        let input = synth::generate(synth::DEFAULT_SEED, 0, 2026);
        let employment = input.employments[0].id.0.to_string();
        let job = order(
            &pool,
            &store,
            &[ReportItem {
                employment_id: employment.clone(),
                from: Some(day(date(2026, 1, 1))),
                to: Some(day(date(2026, 6, 15))),
            }],
            Level::Period,
        )
        .await;

        reports::process_next(&pool, &store, &threads())
            .await
            .unwrap();

        let read = results(&store, job).await;
        assert!(read[0].days.is_empty());
        assert!(!read[0].periods.is_empty());
        for p in &read[0].periods {
            let end = p.end.unwrap();
            assert!((end.month, end.day) <= (6, 15), "{p:?}");
        }
    }

    #[tokio::test]
    async fn results_follow_the_order_of_the_items() {
        let (_pg, pool) = db().await;
        let (_rustfs, store) = s3().await;
        seed(&pool, 3).await;
        let employment = |i: u64| {
            synth::generate(synth::DEFAULT_SEED, i, 2026).employments[0]
                .id
                .0
                .to_string()
        };
        let item = |i: u64| ReportItem {
            employment_id: employment(i),
            from: Some(day(date(2026, 3, 1))),
            to: Some(day(date(2026, 3, 2))),
        };
        let job = order(&pool, &store, &[item(2), item(0), item(1)], Level::Day).await;

        reports::process_next(&pool, &store, &threads())
            .await
            .unwrap();

        let read: Vec<String> = results(&store, job)
            .await
            .into_iter()
            .map(|r| r.employment_id)
            .collect();
        assert_eq!(read, vec![employment(2), employment(0), employment(1)]);
    }

    #[tokio::test]
    async fn a_request_whose_items_are_missing_fails_after_the_last_attempt() {
        let (_pg, pool) = db().await;
        let (_rustfs, store) = s3().await;
        let job = Uuid::now_v7();
        let request = ReportRequest {
            id: job.to_string(),
            items_path: "report-requests/missing.pb.zst".to_owned(),
            item_count: 1,
            columns: vec![],
            level: Level::Day.into(),
        }
        .encode_to_vec();
        let mut conn = pool.acquire().await.unwrap();
        report_requests::accept(&mut conn, std::iter::once(request.as_slice()))
            .await
            .unwrap();

        for _ in 0..reports::MAX_ATTEMPTS {
            reports::process_next(&pool, &store, &threads())
                .await
                .unwrap();
        }

        let (state, _, _, _) = status(&pool, job).await;
        assert_eq!(state, "failed");
        let outcome = outcome(&pool, job).await;
        assert_eq!(outcome.state, i32::from(ReportState::Failed));
        assert!(!outcome.error.is_empty());
    }
}
