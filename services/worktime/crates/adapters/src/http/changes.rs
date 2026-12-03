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
