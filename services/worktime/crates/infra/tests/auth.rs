#![allow(clippy::unwrap_used, reason = "integration test")]

use std::sync::Arc;
use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use aws_lc_rs::rand::SystemRandom;
use aws_lc_rs::rsa::{KeyPair, KeySize, PublicKeyComponents};
use aws_lc_rs::signature::{KeyPair as _, RSA_PKCS1_SHA256};
use axum::Router;
use axum::body::Body;
use axum::http::{Request, StatusCode};
use axum::routing::get;
use base64::Engine;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use infra::auth::{Authenticator, Person, Resolved, Resolver, middleware};
use serde_json::{Value, json};
use tokio::sync::Mutex;
use tower::ServiceExt;
use uuid::Uuid;

const ISSUER: &str = "http://idp.test";
const AUDIENCE: &str = "clockwise";
const KNOWN: Uuid = Uuid::from_u128(7);

struct Key {
    kid: String,
    pair: KeyPair,
    n: String,
    e: String,
    published: bool,
}

struct Idp {
    keys: Mutex<Vec<Key>>,
    fetches: AtomicUsize,
    down: AtomicBool,
    slow: AtomicBool,
}

impl Idp {
    async fn add(&self, kid: &str, published: bool) {
        let pair = KeyPair::generate(KeySize::Rsa2048).unwrap();
        let public: PublicKeyComponents<Vec<u8>> = pair.public_key().into();
        self.keys.lock().await.push(Key {
            kid: kid.to_owned(),
            n: URL_SAFE_NO_PAD.encode(public.n),
            e: URL_SAFE_NO_PAD.encode(public.e),
            pair,
            published,
        });
    }

    async fn jwks(&self) -> Value {
        let keys = self.keys.lock().await;
        let published: Vec<Value> = keys
            .iter()
            .filter(|k| k.published)
            .map(|k| json!({ "kty": "RSA", "kid": k.kid, "alg": "RS256", "use": "sig", "n": k.n, "e": k.e }))
            .collect();
        json!({ "keys": published })
    }

    async fn token(&self, kid: &str, claims: Value) -> String {
        let keys = self.keys.lock().await;
        let key = keys.iter().find(|k| k.kid == kid).unwrap();
        let header = json!({ "alg": "RS256", "typ": "JWT", "kid": kid });
        let input = format!(
            "{}.{}",
            URL_SAFE_NO_PAD.encode(header.to_string()),
            URL_SAFE_NO_PAD.encode(claims.to_string())
        );
        let mut signature = vec![0; key.pair.public_modulus_len()];
        key.pair
            .sign(
                &RSA_PKCS1_SHA256,
                &SystemRandom::new(),
                input.as_bytes(),
                &mut signature,
            )
            .unwrap();
        format!("{input}.{}", URL_SAFE_NO_PAD.encode(signature))
    }
}

fn claims(sub: &str) -> Value {
    let now = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .unwrap()
        .as_secs();
    json!({ "iss": ISSUER, "aud": [AUDIENCE, "other"], "sub": sub, "iat": now, "nbf": now, "exp": now + 3600 })
}

async fn setup() -> (Arc<Idp>, Router) {
    let idp = Arc::new(Idp {
        keys: Mutex::new(Vec::new()),
        fetches: AtomicUsize::new(0),
        down: AtomicBool::new(false),
        slow: AtomicBool::new(false),
    });
    let served = idp.clone();
    let jwks = Router::new().route(
        "/keys",
        get(move || {
            let idp = served.clone();
            async move {
                idp.fetches.fetch_add(1, Ordering::SeqCst);
                if idp.slow.load(Ordering::SeqCst) {
                    tokio::time::sleep(Duration::from_millis(200)).await;
                }
                if idp.down.load(Ordering::SeqCst) {
                    return Err(StatusCode::BAD_GATEWAY);
                }
                Ok(axum::Json(idp.jwks().await))
            }
        }),
    );
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let url = format!("http://{}/keys", listener.local_addr().unwrap());
    tokio::spawn(axum::serve(listener, jwks).into_future());
    let resolve: Resolver = Arc::new(|sub: String| {
        Box::pin(async move {
            Ok(match sub.as_str() {
                "known" => Resolved::Person(KNOWN),
                "blocked" => Resolved::Blocked,
                _ => Resolved::Unknown,
            })
        })
    });
    let auth = Arc::new(Authenticator::new(ISSUER, AUDIENCE, &url, resolve));
    let app = Router::new()
        .route(
            "/v1/me",
            get(|axum::Extension(Person(id)): axum::Extension<Person>| async move { id.to_string() }),
        )
        .layer(axum::middleware::from_fn_with_state(auth, middleware));
    (idp, app)
}

async fn call(app: &Router, token: Option<&str>) -> (StatusCode, String) {
    let mut request = Request::get("/v1/me");
    if let Some(token) = token {
        request = request.header("Authorization", format!("Bearer {token}"));
    }
    let response = app
        .clone()
        .oneshot(request.body(Body::empty()).unwrap())
        .await
        .unwrap();
    let status = response.status();
    let body = axum::body::to_bytes(response.into_body(), 1 << 16)
        .await
        .unwrap();
    let body: Value = serde_json::from_slice(&body).unwrap_or(Value::Null);
    (status, body["code"].as_str().unwrap_or_default().to_owned())
}

#[tokio::test]
async fn tokens_are_verified_and_mapped_to_persons() {
    let (idp, app) = setup().await;
    idp.add("k1", true).await;
    idp.add("forged", false).await;

    assert_eq!(
        call(&app, Some(&idp.token("k1", claims("known")).await))
            .await
            .0,
        StatusCode::OK
    );

    let mut expired = claims("known");
    expired["exp"] = json!(1);
    let mut wrong_audience = claims("known");
    wrong_audience["aud"] = json!("someone-else");
    let mut wrong_issuer = claims("known");
    wrong_issuer["iss"] = json!("http://evil.test");
    for token in [
        None,
        Some("not-a-jwt".to_owned()),
        Some(idp.token("forged", claims("known")).await),
        Some(idp.token("k1", expired).await),
        Some(idp.token("k1", wrong_audience).await),
        Some(idp.token("k1", wrong_issuer).await),
    ] {
        assert_eq!(
            call(&app, token.as_deref()).await,
            (StatusCode::UNAUTHORIZED, "unauthenticated".to_owned())
        );
    }
    assert_eq!(
        call(&app, Some(&idp.token("k1", claims("stranger")).await)).await,
        (StatusCode::FORBIDDEN, "unknown_identity".to_owned())
    );
    assert_eq!(
        call(&app, Some(&idp.token("k1", claims("blocked")).await)).await,
        (StatusCode::FORBIDDEN, "account_blocked".to_owned())
    );
}

#[tokio::test]
async fn unknown_keys_are_fetched_at_most_once_per_minute() {
    let (idp, app) = setup().await;
    idp.add("k1", true).await;
    assert_eq!(
        call(&app, Some(&idp.token("k1", claims("known")).await))
            .await
            .0,
        StatusCode::OK
    );
    assert_eq!(idp.fetches.load(Ordering::SeqCst), 1);
    idp.add("k2", true).await;
    for _ in 0..3 {
        assert_eq!(
            call(&app, Some(&idp.token("k2", claims("known")).await))
                .await
                .0,
            StatusCode::UNAUTHORIZED
        );
    }
    assert_eq!(idp.fetches.load(Ordering::SeqCst), 1);
}

#[tokio::test]
async fn abandoned_request_does_not_lose_the_keys() {
    let (idp, app) = setup().await;
    idp.add("k1", true).await;
    idp.slow.store(true, Ordering::SeqCst);
    let token = idp.token("k1", claims("known")).await;
    let abandoned = tokio::time::timeout(Duration::from_millis(50), call(&app, Some(&token))).await;
    assert!(abandoned.is_err());
    assert_eq!(call(&app, Some(&token)).await.0, StatusCode::OK);
    assert_eq!(idp.fetches.load(Ordering::SeqCst), 1);
}

#[tokio::test]
async fn failed_fetch_is_retried_after_a_second() {
    let (idp, app) = setup().await;
    idp.add("k1", true).await;
    idp.down.store(true, Ordering::SeqCst);
    let token = idp.token("k1", claims("known")).await;
    assert_eq!(call(&app, Some(&token)).await.0, StatusCode::UNAUTHORIZED);
    idp.down.store(false, Ordering::SeqCst);
    assert_eq!(call(&app, Some(&token)).await.0, StatusCode::UNAUTHORIZED);
    assert_eq!(idp.fetches.load(Ordering::SeqCst), 1);
    tokio::time::sleep(Duration::from_millis(1100)).await;
    assert_eq!(call(&app, Some(&token)).await.0, StatusCode::OK);
}
