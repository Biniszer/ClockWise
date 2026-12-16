use std::collections::HashMap;
use std::sync::{Arc, Mutex, PoisonError};
use std::time::Duration;

use sqlx::PgPool;
use sqlx::postgres::PgListener;
use tokio::sync::{OwnedSemaphorePermit, Semaphore, broadcast, watch};
use uuid::Uuid;

use crate::copies::PERSON_CHANGED;

#[derive(Clone)]
pub struct Changes {
    subscribers: Arc<Mutex<HashMap<Uuid, broadcast::Sender<()>>>>,
    streams: Arc<Semaphore>,
    stop: watch::Receiver<bool>,
}

pub struct Subscription {
    pub person: Uuid,
    pub changed: broadcast::Receiver<()>,
    pub stop: watch::Receiver<bool>,
    subscribers: Arc<Mutex<HashMap<Uuid, broadcast::Sender<()>>>>,
    _permit: OwnedSemaphorePermit,
}

impl Drop for Subscription {
    fn drop(&mut self) {
        let mut subscribers = self
            .subscribers
            .lock()
            .unwrap_or_else(PoisonError::into_inner);
        if subscribers
            .get(&self.person)
            .is_some_and(|s| s.receiver_count() <= 1)
        {
            subscribers.remove(&self.person);
        }
    }
}

pub struct Group {
    pub receivers: Vec<(Uuid, broadcast::Receiver<()>)>,
    pub stop: watch::Receiver<bool>,
    pub permit: OwnedSemaphorePermit,
}

impl Changes {
    pub fn new(max_streams: usize, stop: watch::Receiver<bool>) -> Self {
        Self {
            subscribers: Arc::default(),
            streams: Arc::new(Semaphore::new(max_streams)),
            stop,
        }
    }

    pub fn subscribe(&self, person: Uuid) -> Option<Subscription> {
        let permit = self.streams.clone().try_acquire_owned().ok()?;
        let changed = self
            .subscribers
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .entry(person)
            .or_insert_with(|| broadcast::channel(1).0)
            .subscribe();
        Some(Subscription {
            person,
            changed,
            stop: self.stop.clone(),
            subscribers: self.subscribers.clone(),
            _permit: permit,
        })
    }

    pub fn subscribe_many(&self, persons: &[Uuid]) -> Option<Group> {
        let permit = self.streams.clone().try_acquire_owned().ok()?;
        let mut subscribers = self
            .subscribers
            .lock()
            .unwrap_or_else(PoisonError::into_inner);
        let receivers = persons
            .iter()
            .map(|p| {
                (
                    *p,
                    subscribers
                        .entry(*p)
                        .or_insert_with(|| broadcast::channel(1).0)
                        .subscribe(),
                )
            })
            .collect();
        Some(Group {
            receivers,
            stop: self.stop.clone(),
            permit,
        })
    }

    pub fn notify(&self, person: Uuid) {
        let mut subscribers = self
            .subscribers
            .lock()
            .unwrap_or_else(PoisonError::into_inner);
        if subscribers
            .get(&person)
            .is_some_and(|s| s.send(()).is_err())
        {
            subscribers.remove(&person);
        }
    }

    pub fn notify_all(&self) {
        for s in self
            .subscribers
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .values()
        {
            let _ = s.send(());
        }
    }

    pub async fn listen(self, pool: PgPool) {
        let mut stop = self.stop.clone();
        let mut delay = MIN_DELAY;
        let mut reconnect = false;
        while !*stop.borrow() {
            match self.forward(&pool, reconnect, &mut stop, &mut delay).await {
                Ok(()) => return,
                Err(e) => {
                    tracing::warn!(error = %e, delay = ?delay, "person changes listener lost, listening again");
                }
            }
            reconnect = true;
            tokio::select! {
                _ = stop.changed() => return,
                () = tokio::time::sleep(delay) => {}
            }
            delay = (delay * 2).min(MAX_DELAY);
        }
    }

    async fn forward(
        &self,
        pool: &PgPool,
        reconnect: bool,
        stop: &mut watch::Receiver<bool>,
        delay: &mut Duration,
    ) -> sqlx::Result<()> {
        let mut listener = PgListener::connect_with(pool).await?;
        listener.listen(PERSON_CHANGED).await?;
        *delay = MIN_DELAY;
        if reconnect {
            tracing::info!("person changes listener back");
            self.notify_all();
        }
        loop {
            tokio::select! {
                _ = stop.changed() => return Ok(()),
                received = listener.try_recv() => match received? {
                    Some(n) => match n.payload().parse::<Uuid>() {
                        Ok(person) => self.notify(person),
                        Err(e) => tracing::warn!(error = %e, payload = n.payload(), "malformed person change"),
                    },
                    None => return Err(sqlx::Error::Protocol("listener connection lost".into())),
                },
            }
        }
    }
}

const MIN_DELAY: Duration = Duration::from_millis(100);
const MAX_DELAY: Duration = Duration::from_secs(30);
