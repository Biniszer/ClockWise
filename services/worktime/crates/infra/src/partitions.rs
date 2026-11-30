use std::time::Duration;

use sqlx::PgPool;
use tokio::sync::watch;

use crate::config::ConfigError;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Window {
    pub years: i32,
    pub ahead_months: i32,
}

impl Default for Window {
    fn default() -> Self {
        Self {
            years: 3,
            ahead_months: 3,
        }
    }
}

impl Window {
    pub fn from_env() -> Result<Self, ConfigError> {
        Self::load(|k| std::env::var(k).ok())
    }

    pub fn load(lookup: impl Fn(&str) -> Option<String>) -> Result<Self, ConfigError> {
        let mut errors = Vec::new();
        let mut read = |key: &str, default: i32| match lookup(key)
            .map(|v| v.trim().to_owned())
            .filter(|v| !v.is_empty())
        {
            None => default,
            Some(v) => match v.parse::<i32>() {
                Ok(n) if n > 0 => n,
                _ => {
                    errors.push(format!("{key}: {v:?} is not a positive integer"));
                    default
                }
            },
        };
        let defaults = Self::default();
        let years = read("HOT_DATA_WINDOW_YEARS", defaults.years);
        let ahead_months = read("PARTITIONS_AHEAD_MONTHS", defaults.ahead_months);
        if errors.is_empty() {
            Ok(Self {
                years,
                ahead_months,
            })
        } else {
            Err(ConfigError(errors))
        }
    }
}

pub async fn ensure(pool: &PgPool, window: Window, tables: &[&str]) -> sqlx::Result<()> {
    for table in tables {
        let (created, last_month): (i32, String) = sqlx::query_as(
            "SELECT ensure_monthly_partitions($1::regclass,
                 make_date(extract(year FROM now())::int - $2, 1, 1),
                 (date_trunc('month', now()) + make_interval(months => $3 + 1))::date),
                 to_char(date_trunc('month', now()) + make_interval(months => $3), 'YYYY-MM')",
        )
        .bind(table)
        .bind(window.years)
        .bind(window.ahead_months)
        .fetch_one(pool)
        .await?;
        if created > 0 {
            tracing::info!(table, created, last_month, "monthly partitions created");
        }
    }
    Ok(())
}

pub async fn maintain(
    pool: PgPool,
    window: Window,
    tables: &'static [&'static str],
    mut stop: watch::Receiver<bool>,
) {
    let mut hourly = tokio::time::interval(Duration::from_secs(3600));
    hourly.tick().await;
    loop {
        tokio::select! {
            _ = hourly.tick() => {
                if let Err(e) = ensure(&pool, window, tables).await {
                    tracing::error!(error = %e, "partitions not ensured, retrying in an hour");
                }
            }
            _ = stop.changed() => return,
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn window_from_env() {
        let env = |pairs: &'static [(&'static str, &'static str)]| {
            move |k: &str| {
                pairs
                    .iter()
                    .find(|(key, _)| *key == k)
                    .map(|(_, v)| (*v).to_owned())
            }
        };
        assert_eq!(Window::load(env(&[])).ok(), Some(Window::default()));
        assert_eq!(
            Window::load(env(&[
                ("HOT_DATA_WINDOW_YEARS", "5"),
                ("PARTITIONS_AHEAD_MONTHS", " 2 ")
            ]))
            .ok(),
            Some(Window {
                years: 5,
                ahead_months: 2
            })
        );
        let err = Window::load(env(&[
            ("HOT_DATA_WINDOW_YEARS", "0"),
            ("PARTITIONS_AHEAD_MONTHS", "x"),
        ]))
        .err()
        .map(|e| e.0.len());
        assert_eq!(err, Some(2));
    }
}
