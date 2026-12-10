use std::convert::Infallible;
use std::time::Duration;

use axum::Extension;
use axum::extract::State;
use axum::http::StatusCode;
use axum::response::sse::{Event, KeepAlive, Sse};
use axum::response::{IntoResponse, Response};
use futures_util::stream::{self, Stream};
use infra::auth::Expires;
use sqlx::PgPool;
use tokio::sync::broadcast::error::RecvError;
use uuid::Uuid;

use super::{ApiError, PathId, Problem};
use crate::access::{self, Actor};
use crate::changes::{Changes, Subscription};

const PING: Duration = Duration::from_secs(20);

#[utoipa::path(get, path = "/v1/persons/{id}/changes",
    params(("id" = Uuid, Path)), responses(
    (status = 200, body = String, content_type = "text/event-stream"),
    (status = 404, body = Problem, content_type = "application/problem+json"),
    (status = 503, body = Problem, content_type = "application/problem+json"),
))]
pub(super) async fn person_changes(
    State(pool): State<PgPool>,
    actor: Actor,
    Extension(changes): Extension<Changes>,
    expires: Option<Extension<Expires>>,
    PathId(id): PathId<Uuid>,
) -> Result<Response, ApiError> {
    let known = sqlx::query_scalar!(
        r#"SELECT EXISTS (SELECT 1 FROM persons_copy WHERE id = $1) AS "known!""#,
        id
    )
    .fetch_one(&pool)
    .await?;
    if !known {
        return Err(ApiError::PersonNotFound);
    }
    if let Actor::Person(a) = actor
        && a != id
    {
        let model = access::model(&pool, a, &[id]).await?;
        let employments = crate::corrections::employments_of(&pool, &[id])
            .await?
            .remove(&id)
            .unwrap_or_default();
        if !access::covers(
            &model,
            a,
            "measures.read",
            None,
            &employments,
            access::today(),
        ) {
            return Err(ApiError::Forbidden);
        }
    }
    let subscription = changes.subscribe(id).ok_or(ApiError::Rule(
        StatusCode::SERVICE_UNAVAILABLE,
        "too_many_streams",
    ))?;
    let until = expires.map(|Extension(Expires(at))| at);
    Ok(Sse::new(events(subscription, until))
        .keep_alive(KeepAlive::new().interval(PING).text(" ping"))
        .into_response())
}

fn person_event(kind: &str, person: Uuid) -> Event {
    Event::default()
        .event(kind)
        .data(format!(r#"{{"personId":"{person}"}}"#))
}

enum Step {
    Ready,
    Waiting,
}

fn events(
    subscription: Subscription,
    until: Option<jiff::Timestamp>,
) -> impl Stream<Item = Result<Event, Infallible>> {
    stream::unfold(
        (Step::Ready, subscription),
        move |(step, mut s)| async move {
            let person = s.person;
            if let Step::Ready = step {
                return Some((Ok(person_event("ready", person)), (Step::Waiting, s)));
            }
            let expiry = async {
                match until {
                    Some(at) => {
                        let left = at.duration_since(jiff::Timestamp::now());
                        tokio::time::sleep(Duration::try_from(left).unwrap_or_default()).await;
                    }
                    None => std::future::pending().await,
                }
            };
            if *s.stop.borrow() {
                return None;
            }
            tokio::select! {
                received = s.changed.recv() => match received {
                    Ok(()) | Err(RecvError::Lagged(_)) => {
                        Some((Ok(person_event("changed", person)), (Step::Waiting, s)))
                    }
                    Err(RecvError::Closed) => None,
                },
                _ = s.stop.changed() => None,
                () = expiry => None,
            }
        },
    )
}

const MAX_PERSONS: usize = 500;

fn persons_of(query: Option<&str>) -> Result<Vec<Uuid>, ApiError> {
    let mut out = Vec::new();
    for pair in query
        .unwrap_or_default()
        .split('&')
        .filter(|p| !p.is_empty())
    {
        let (key, value) = pair.split_once('=').unwrap_or((pair, ""));
        if key != "person" {
            return Err(ApiError::Validation(format!("unknown parameter {key}")));
        }
        let id = value
            .parse::<Uuid>()
            .map_err(|_| ApiError::Validation(format!("invalid person {value}")))?;
        if !out.contains(&id) {
            out.push(id);
        }
    }
    if out.is_empty() || out.len() > MAX_PERSONS {
        return Err(ApiError::Validation(format!(
            "between 1 and {MAX_PERSONS} persons"
        )));
    }
    Ok(out)
}

#[utoipa::path(get, path = "/v1/changes",
    params(("person" = Vec<Uuid>, Query, description = "1–500 persons, repeated")), responses(
    (status = 200, body = String, content_type = "text/event-stream"),
    (status = 400, body = Problem, content_type = "application/problem+json"),
    (status = 403, body = Problem, content_type = "application/problem+json"),
    (status = 503, body = Problem, content_type = "application/problem+json"),
))]
pub(super) async fn group_changes(
    State(pool): State<PgPool>,
    actor: Actor,
    Extension(changes): Extension<Changes>,
    expires: Option<Extension<Expires>>,
    axum::extract::RawQuery(query): axum::extract::RawQuery,
) -> Result<Response, ApiError> {
    let persons = persons_of(query.as_deref())?;
    if let Actor::Person(a) = actor {
        let others: Vec<Uuid> = persons.iter().copied().filter(|p| *p != a).collect();
        if !others.is_empty() {
            let model = access::model(&pool, a, &others).await?;
            let employments = crate::corrections::employments_of(&pool, &others).await?;
            let today = access::today();
            let allowed = others.iter().all(|p| {
                access::covers(
                    &model,
                    a,
                    "measures.read",
                    None,
                    employments.get(p).map_or(&[][..], Vec::as_slice),
                    today,
                )
            });
            if !allowed {
                return Err(ApiError::Forbidden);
            }
        }
    }
    let group = changes.subscribe_many(&persons).ok_or(ApiError::Rule(
        StatusCode::SERVICE_UNAVAILABLE,
        "too_many_streams",
    ))?;
    let until = expires.map(|Extension(Expires(at))| at);
    let ready = Event::default()
        .event("ready")
        .data(serde_json::json!({ "personIds": persons }).to_string());
    let permit = group.permit;
    let mut stop = group.stop;
    let merged = stream::select_all(group.receivers.into_iter().map(|(person, rx)| {
        Box::pin(stream::unfold(rx, move |mut rx| async move {
            match rx.recv().await {
                Ok(()) | Err(RecvError::Lagged(_)) => Some((person, rx)),
                Err(RecvError::Closed) => None,
            }
        }))
    }));
    let end = async move {
        let expiry = async {
            match until {
                Some(at) => {
                    let left = at.duration_since(jiff::Timestamp::now());
                    tokio::time::sleep(Duration::try_from(left).unwrap_or_default()).await;
                }
                None => std::future::pending().await,
            }
        };
        tokio::select! {
            _ = stop.wait_for(|s| *s) => {}
            () = expiry => {}
        }
        drop(permit);
    };
    let changed =
        futures_util::StreamExt::map(merged, |p| Ok::<_, Infallible>(person_event("changed", p)));
    let events = futures_util::StreamExt::take_until(
        futures_util::StreamExt::chain(stream::once(async { Ok::<_, Infallible>(ready) }), changed),
        end,
    );
    Ok(Sse::new(events)
        .keep_alive(KeepAlive::new().interval(PING).text(" ping"))
        .into_response())
}
