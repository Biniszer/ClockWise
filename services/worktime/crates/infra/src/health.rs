//! `/livez` and `/readyz` (D-033, D-035). Neither is exposed by the gateway.

use std::future::Future;
use std::pin::Pin;
use std::sync::Arc;
use std::time::Duration;

use axum::http::StatusCode;
use axum::routing::get;
use axum::{Json, Router};
use serde_json::{Map, Value, json};
use sqlx::PgPool;

type CheckFuture = Pin<Box<dyn Future<Output = Result<(), String>> + Send>>;

/// A named readiness check; `Err` carries the reason.
pub type Check = (&'static str, Arc<dyn Fn() -> CheckFuture + Send + Sync>);

const CHECK_TIMEOUT: Duration = Duration::from_secs(1);

/// `SELECT 1` on the pool.
pub fn database(pool: PgPool) -> Check {
    (
        "database",
        Arc::new(move || {
            let pool = pool.clone();
            Box::pin(async move {
                sqlx::query("SELECT 1")
                    .execute(&pool)
                    .await
                    .map(drop)
                    .map_err(|e| e.to_string())
            })
        }),
    )
}

/// Router with `/livez` and `/readyz`; every check gets a one-second budget.
pub fn router(checks: Vec<Check>) -> Router {
    let checks = Arc::new(checks);
    Router::new()
        .route("/livez", get(|| async { Json(json!({ "status": "ok" })) }))
        .route(
            "/readyz",
            get(move || {
                let checks = Arc::clone(&checks);
                async move {
                    let mut failed = Map::new();
                    for (name, check) in checks.iter() {
                        let result = tokio::time::timeout(CHECK_TIMEOUT, check())
                            .await
                            .unwrap_or_else(|_| Err("timeout".to_owned()));
                        if let Err(reason) = result {
                            failed.insert((*name).to_owned(), Value::String(reason));
                        }
                    }
                    if failed.is_empty() {
                        (StatusCode::OK, Json(json!({ "status": "ok" })))
                    } else {
                        (
                            StatusCode::SERVICE_UNAVAILABLE,
                            Json(json!({ "status": "unavailable", "checks": failed })),
                        )
                    }
                }
            }),
        )
}
