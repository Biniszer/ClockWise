use std::collections::HashMap;
use std::future::Future;
use std::pin::Pin;
use std::sync::Arc;
use std::time::Duration;

use axum::extract::{Request, State};
use axum::http::{HeaderValue, StatusCode, header};
use axum::middleware::Next;
use axum::response::Response;
use jsonwebtoken::jwk::JwkSet;
use jsonwebtoken::{Algorithm, DecodingKey, Validation};
use serde::Deserialize;
use tokio::sync::Mutex;
use tokio::time::Instant;
use uuid::Uuid;

use crate::server::problem;

const REFRESH_INTERVAL: Duration = Duration::from_secs(60);
const LEEWAY: u64 = 60;

/// What a token subject resolves to in the copy of identities.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Resolved {
    Person(Uuid),
    Blocked,
    Unknown,
}

type ResolveFuture = Pin<Box<dyn Future<Output = Result<Resolved, String>> + Send>>;
pub type Resolver = Arc<dyn Fn(String) -> ResolveFuture + Send + Sync>;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Person(pub Uuid);

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Expires(pub jiff::Timestamp);

#[derive(Default)]
struct Keys {
    by_kid: HashMap<String, (DecodingKey, Algorithm)>,
    fetched: Option<Instant>,
}

pub struct Authenticator {
    issuer: String,
    audience: String,
    jwks_url: String,
    http: reqwest::Client,
    keys: Mutex<Keys>,
    resolve: Resolver,
}

#[derive(Deserialize)]
struct Claims {
    sub: String,
    exp: i64,
}

impl Authenticator {
    pub fn new(issuer: &str, audience: &str, jwks_url: &str, resolve: Resolver) -> Self {
        Self {
            issuer: issuer.to_owned(),
            audience: audience.to_owned(),
            jwks_url: jwks_url.to_owned(),
            http: reqwest::Client::builder()
                .timeout(Duration::from_secs(5))
                .build()
                .unwrap_or_default(),
            keys: Mutex::new(Keys::default()),
            resolve,
        }
    }

    async fn key(&self, kid: &str) -> Result<(DecodingKey, Algorithm), String> {
        let mut keys = self.keys.lock().await;
        if let Some(found) = keys.by_kid.get(kid) {
            return Ok(found.clone());
        }
        if keys
            .fetched
            .is_some_and(|at| at.elapsed() < REFRESH_INTERVAL)
        {
            return Err(format!("unknown key {kid:?}"));
        }
        keys.fetched = Some(Instant::now());
        let set: JwkSet = self
            .http
            .get(&self.jwks_url)
            .send()
            .await
            .and_then(reqwest::Response::error_for_status)
            .map_err(|e| format!("fetch jwks: {e}"))?
            .json()
            .await
            .map_err(|e| format!("decode jwks: {e}"))?;
        keys.by_kid = set
            .keys
            .iter()
            .filter_map(|jwk| {
                let kid = jwk.common.key_id.clone()?;
                let algorithm = match jwk.common.key_algorithm {
                    Some(jsonwebtoken::jwk::KeyAlgorithm::ES256) => Algorithm::ES256,
                    _ => Algorithm::RS256,
                };
                Some((kid, (DecodingKey::from_jwk(jwk).ok()?, algorithm)))
            })
            .collect();
        keys.by_kid
            .get(kid)
            .cloned()
            .ok_or_else(|| format!("unknown key {kid:?}"))
    }

    pub async fn subject(&self, token: &str) -> Result<(String, jiff::Timestamp), String> {
        let header = jsonwebtoken::decode_header(token).map_err(|e| e.to_string())?;
        if !matches!(header.alg, Algorithm::RS256 | Algorithm::ES256) {
            return Err(format!("algorithm {:?} not allowed", header.alg));
        }
        let kid = header.kid.ok_or("token without kid")?;
        let (key, algorithm) = self.key(&kid).await?;
        if algorithm != header.alg {
            return Err("algorithm does not match the key".to_owned());
        }
        let mut validation = Validation::new(algorithm);
        validation.set_issuer(&[&self.issuer]);
        validation.set_audience(&[&self.audience]);
        validation.validate_nbf = true;
        validation.leeway = LEEWAY;
        validation.set_required_spec_claims(&["exp", "iss", "aud", "sub"]);
        let data =
            jsonwebtoken::decode::<Claims>(token, &key, &validation).map_err(|e| e.to_string())?;
        let exp = jiff::Timestamp::from_second(data.claims.exp).map_err(|e| e.to_string())?;
        Ok((data.claims.sub, exp))
    }
}

fn unauthenticated(error: Option<&str>) -> Response {
    let mut response = problem(
        StatusCode::UNAUTHORIZED,
        "unauthenticated",
        None,
        serde_json::Map::new(),
    );
    let value = if error.is_some() {
        HeaderValue::from_static("Bearer error=\"invalid_token\"")
    } else {
        HeaderValue::from_static("Bearer")
    };
    response
        .headers_mut()
        .insert(header::WWW_AUTHENTICATE, value);
    response
}

pub async fn middleware(
    State(auth): State<Arc<Authenticator>>,
    mut request: Request,
    next: Next,
) -> Response {
    let Some(token) = request
        .headers()
        .get(header::AUTHORIZATION)
        .and_then(|v| v.to_str().ok())
        .and_then(|v| v.strip_prefix("Bearer "))
        .map(str::trim)
        .filter(|t| !t.is_empty())
    else {
        return unauthenticated(None);
    };
    let (subject, expires) = match auth.subject(token).await {
        Ok(claims) => claims,
        Err(e) => {
            tracing::debug!(error = %e, "token rejected");
            return unauthenticated(Some(&e));
        }
    };
    match (auth.resolve)(subject).await {
        Ok(Resolved::Person(person)) => {
            request.extensions_mut().insert(Person(person));
            request.extensions_mut().insert(Expires(expires));
            next.run(request).await
        }
        Ok(Resolved::Blocked) => problem(
            StatusCode::FORBIDDEN,
            "account_blocked",
            None,
            serde_json::Map::new(),
        ),
        Ok(Resolved::Unknown) => problem(
            StatusCode::FORBIDDEN,
            "unknown_identity",
            None,
            serde_json::Map::new(),
        ),
        Err(e) => {
            tracing::error!(error = %e, "resolve identity");
            problem(
                StatusCode::INTERNAL_SERVER_ERROR,
                "internal",
                None,
                serde_json::Map::new(),
            )
        }
    }
}
