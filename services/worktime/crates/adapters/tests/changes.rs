#![allow(clippy::unwrap_used, reason = "integration test")]

#[allow(dead_code, reason = "helpers shared by several test binaries")]
mod common;

use std::time::Duration;

use adapters::changes::{Changes, Subscription};
use adapters::corrections::{self, Correction, Days, Op};
use axum::Router;
use axum::body::{Body, BodyDataStream};
use axum::http::{Request, StatusCode};
use common::{db, id};
use engine::{AttendanceEventId, CorrectionId, PersonId};
use futures_util::StreamExt;
use jiff::civil::date;
use sqlx::PgPool;
use tokio::sync::watch;
use tower::ServiceExt;

const ANNA: u128 = 1;
const OTHER: u128 = 2;

async fn hub(pool: &PgPool, max: usize) -> (Changes, watch::Sender<bool>) {
    let (stop_tx, stop) = watch::channel(false);
    let before = listeners(pool).await.len();
    let changes = Changes::new(max, stop);
    tokio::spawn(changes.clone().listen(pool.clone()));
    wait_for_listeners(pool, before + 1).await;
    (changes, stop_tx)
}

async fn listeners(pool: &PgPool) -> Vec<i32> {
    sqlx::query_scalar("SELECT pid FROM pg_stat_activity WHERE query ILIKE 'LISTEN %' ORDER BY pid")
        .fetch_all(pool)
        .await
        .unwrap()
}

async fn wait_for_listeners(pool: &PgPool, n: usize) {
    for _ in 0..200 {
        if listeners(pool).await.len() >= n {
            return;
        }
        tokio::time::sleep(Duration::from_millis(25)).await;
    }
    panic!("listener not connected");
}

async fn changed(s: &mut Subscription) -> bool {
    tokio::time::timeout(Duration::from_secs(2), s.changed.recv())
        .await
        .is_ok_and(|r| r.is_ok())
}

async fn quiet(s: &mut Subscription) -> bool {
    tokio::time::timeout(Duration::from_millis(500), s.changed.recv())
        .await
        .is_err()
}

async fn known(pool: &PgPool, persons: &[u128]) {
    for p in persons {
        sqlx::query("INSERT INTO persons_copy (id, version) VALUES ($1, 1)")
            .bind(id(*p))
            .execute(pool)
            .await
            .unwrap();
    }
}

fn correction(person: u128) -> Correction {
    let day = date(2026, 1, 12);
    Correction {
        id: CorrectionId(uuid::Uuid::now_v7()),
        person_id: PersonId(id(person)),
        op: Op::CancelAttendanceEvent {
            attendance_event: AttendanceEventId(uuid::Uuid::now_v7()),
        },
        reason: "test".to_owned(),
        author_person_id: PersonId(id(person)),
        request_id: None,
        created_at: jiff::Timestamp::now(),
        days: Days {
            first: day,
            last: day,
        },
    }
}

#[tokio::test]
async fn s02_correction_written_by_one_replica_reaches_a_stream_on_another() {
    let (_pg, pool) = db().await;
    let (a, _stop_a) = hub(&pool, 10).await;
    let (_b, _stop_b) = hub(&pool, 10).await;
    let mut anna = a.subscribe(id(ANNA)).unwrap();
    let mut other = a.subscribe(id(OTHER)).unwrap();
    let mut conn = pool.acquire().await.unwrap();
    assert!(
        corrections::insert_correction(&mut conn, &correction(ANNA))
            .await
            .unwrap()
    );
    assert!(changed(&mut anna).await);
    assert!(quiet(&mut other).await);
}

fn router(pool: &PgPool, changes: &Changes) -> Router {
    adapters::http::router(pool.clone()).layer(axum::Extension(changes.clone()))
}

async fn open(
    router: Router,
    actor: Option<u128>,
    expires: Option<jiff::Timestamp>,
    person: u128,
) -> axum::response::Response {
    let mut request = Request::get(format!("/v1/persons/{}/changes", id(person)))
        .body(Body::empty())
        .unwrap();
    if let Some(a) = actor {
        request.extensions_mut().insert(infra::auth::Person(id(a)));
    }
    if let Some(at) = expires {
        request.extensions_mut().insert(infra::auth::Expires(at));
    }
    router.oneshot(request).await.unwrap()
}

async fn next_text(body: &mut BodyDataStream) -> Option<String> {
    let chunk = tokio::time::timeout(Duration::from_secs(5), body.next())
        .await
        .unwrap()?;
    Some(String::from_utf8(chunk.unwrap().to_vec()).unwrap())
}

async fn problem_code(response: axum::response::Response) -> String {
    let bytes = axum::body::to_bytes(response.into_body(), usize::MAX)
        .await
        .unwrap();
    serde_json::from_slice::<serde_json::Value>(&bytes).unwrap()["code"]
        .as_str()
        .unwrap()
        .to_owned()
}

#[tokio::test]
async fn s01_s03_stream_sends_ready_then_changes_and_ends_when_the_token_expires() {
    let (_pg, pool) = db().await;
    known(&pool, &[ANNA, OTHER]).await;
    let (changes, _stop) = hub(&pool, 10).await;
    let api = router(&pool, &changes);

    let response = open(api.clone(), None, None, ANNA).await;
    assert_eq!(response.status(), StatusCode::UNAUTHORIZED);
    let response = open(api.clone(), Some(OTHER), None, ANNA).await;
    assert_eq!(response.status(), StatusCode::FORBIDDEN);
    let response = open(api.clone(), Some(ANNA), None, 99).await;
    assert_eq!(response.status(), StatusCode::NOT_FOUND);

    let expires = jiff::Timestamp::now() + jiff::SignedDuration::from_secs(2);
    let response = open(api, Some(ANNA), Some(expires), ANNA).await;
    assert_eq!(response.status(), StatusCode::OK);
    assert_eq!(
        response.headers()["content-type"].to_str().unwrap(),
        "text/event-stream"
    );
    let mut body = response.into_body().into_data_stream();
    let ready = format!("event: ready\ndata: {{\"personId\":\"{}\"}}\n\n", id(ANNA));
    assert_eq!(next_text(&mut body).await.unwrap(), ready);
    adapters::copies::persons_changed(
        &pool,
        &[id(OTHER)],
        adapters::copies::ChangeSource::Correction,
    )
    .await
    .unwrap();
    adapters::copies::persons_changed(
        &pool,
        &[id(ANNA)],
        adapters::copies::ChangeSource::Correction,
    )
    .await
    .unwrap();
    let event = format!(
        "event: changed\ndata: {{\"personId\":\"{}\"}}\n\n",
        id(ANNA)
    );
    assert_eq!(next_text(&mut body).await.unwrap(), event);
    assert_eq!(next_text(&mut body).await, None);
}

#[tokio::test]
async fn s05_lost_listener_comes_back_and_tells_every_subscriber() {
    let (_pg, pool) = db().await;
    let (changes, _stop) = hub(&pool, 10).await;
    let mut anna = changes.subscribe(id(ANNA)).unwrap();
    let mut other = changes.subscribe(id(OTHER)).unwrap();
    let pid = listeners(&pool).await[0];
    sqlx::query("SELECT pg_terminate_backend($1)")
        .bind(pid)
        .execute(&pool)
        .await
        .unwrap();
    assert!(changed(&mut anna).await);
    assert!(changed(&mut other).await);
    wait_for_listeners(&pool, 1).await;
    adapters::copies::persons_changed(
        &pool,
        &[id(ANNA)],
        adapters::copies::ChangeSource::Correction,
    )
    .await
    .unwrap();
    assert!(changed(&mut anna).await);
    assert!(quiet(&mut other).await);
}

#[tokio::test]
async fn s06_stream_limit_and_shutdown_end_streams_at_once() {
    let (_pg, pool) = db().await;
    known(&pool, &[ANNA]).await;
    let (changes, stop) = hub(&pool, 2).await;
    let api = router(&pool, &changes);
    let mut open_streams = Vec::new();
    for _ in 0..2 {
        let response = open(api.clone(), Some(ANNA), None, ANNA).await;
        assert_eq!(response.status(), StatusCode::OK);
        let mut body = response.into_body().into_data_stream();
        assert!(
            next_text(&mut body)
                .await
                .unwrap()
                .starts_with("event: ready")
        );
        open_streams.push(body);
    }
    let response = open(api.clone(), Some(ANNA), None, ANNA).await;
    assert_eq!(response.status(), StatusCode::SERVICE_UNAVAILABLE);
    assert_eq!(problem_code(response).await, "too_many_streams");

    let started = tokio::time::Instant::now();
    stop.send(true).unwrap();
    for mut body in open_streams {
        assert_eq!(next_text(&mut body).await, None);
    }
    assert!(started.elapsed() < Duration::from_secs(1));
}

async fn open_group(router: Router, actor: u128, query: &str) -> axum::response::Response {
    let mut request = Request::get(format!("/v1/changes?{query}"))
        .body(Body::empty())
        .unwrap();
    request
        .extensions_mut()
        .insert(infra::auth::Person(id(actor)));
    router.oneshot(request).await.unwrap()
}

#[tokio::test]
async fn s08_one_stream_for_many_persons_checks_each_of_them() {
    let (_pg, pool) = db().await;
    known(&pool, &[ANNA, OTHER]).await;
    let (changes, _stop) = hub(&pool, 10).await;
    let api = router(&pool, &changes);

    let response = open_group(api.clone(), ANNA, "").await;
    assert_eq!(response.status(), StatusCode::BAD_REQUEST);
    let both = format!("person={}&person={}", id(ANNA), id(OTHER));
    let response = open_group(api.clone(), ANNA, &both).await;
    assert_eq!(response.status(), StatusCode::FORBIDDEN);

    let response = open_group(api, ANNA, &format!("person={}", id(ANNA))).await;
    assert_eq!(response.status(), StatusCode::OK);
    let mut body = response.into_body().into_data_stream();
    let ready = format!(
        "event: ready\ndata: {{\"personIds\":[\"{}\"]}}\n\n",
        id(ANNA)
    );
    assert_eq!(next_text(&mut body).await.unwrap(), ready);
    adapters::copies::persons_changed(
        &pool,
        &[id(ANNA)],
        adapters::copies::ChangeSource::Correction,
    )
    .await
    .unwrap();
    let event = format!(
        "event: changed\ndata: {{\"personId\":\"{}\"}}\n\n",
        id(ANNA)
    );
    assert_eq!(next_text(&mut body).await.unwrap(), event);
}
