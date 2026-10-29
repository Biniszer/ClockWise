#![allow(clippy::unwrap_used, reason = "integration test")]

use axum::body::Body;
use axum::http::{Request, StatusCode};
use sqlx::postgres::PgPoolOptions;
use testcontainers_modules::postgres::Postgres;
use testcontainers_modules::testcontainers::ImageExt;
use testcontainers_modules::testcontainers::runners::AsyncRunner;
use tower::ServiceExt;

async fn status(router: &axum::Router, path: &str) -> StatusCode {
    let req = Request::get(path).body(Body::empty()).unwrap();
    router.clone().oneshot(req).await.unwrap().status()
}

#[tokio::test]
async fn readiness_follows_database() {
    let pg = Postgres::default().with_tag("18.6").start().await.unwrap();
    let port = pg.get_host_port_ipv4(5432).await.unwrap();
    let pool = PgPoolOptions::new()
        .acquire_timeout(std::time::Duration::from_millis(500))
        .connect(&format!(
            "postgres://postgres:postgres@127.0.0.1:{port}/postgres"
        ))
        .await
        .unwrap();
    let router = infra::health::router(vec![infra::health::database(pool)]);

    assert_eq!(status(&router, "/readyz").await, StatusCode::OK);
    pg.stop().await.unwrap();
    assert_eq!(
        status(&router, "/readyz").await,
        StatusCode::SERVICE_UNAVAILABLE
    );
    assert_eq!(status(&router, "/livez").await, StatusCode::OK);
}
