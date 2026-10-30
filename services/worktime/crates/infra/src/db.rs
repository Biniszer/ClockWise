use std::str::FromStr;
use std::time::Duration;

use sqlx::PgPool;
use sqlx::postgres::{PgConnectOptions, PgPoolOptions};

use crate::config::ConfigError;

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct PoolSettings {
    pub max_connections: u32,
    pub statement_timeout: String,
}

impl PoolSettings {
    pub fn new(max_connections: u32, statement_timeout: &str) -> Self {
        Self {
            max_connections,
            statement_timeout: statement_timeout.to_owned(),
        }
    }

    pub fn from_env(service: &str, defaults: Self) -> Result<Self, ConfigError> {
        Self::load(service, defaults, |k| std::env::var(k).ok())
    }

    pub fn load(
        service: &str,
        defaults: Self,
        lookup: impl Fn(&str) -> Option<String>,
    ) -> Result<Self, ConfigError> {
        let prefix = service.to_uppercase();
        let get = |suffix: &str| {
            let key = format!("{prefix}_{suffix}");
            let value = lookup(&key)
                .map(|v| v.trim().to_owned())
                .filter(|v| !v.is_empty());
            (key, value)
        };
        let mut errors = Vec::new();
        let max_connections = match get("DB_POOL_MAX") {
            (_, None) => defaults.max_connections,
            (key, Some(v)) => match v.parse::<u32>() {
                Ok(n) if n > 0 => n,
                _ => {
                    errors.push(format!("{key}: {v:?} is not a positive integer"));
                    defaults.max_connections
                }
            },
        };
        let statement_timeout = match get("STATEMENT_TIMEOUT") {
            (_, None) => defaults.statement_timeout,
            (key, Some(v)) => {
                if valid_timeout(&v) {
                    v
                } else {
                    errors.push(format!("{key}: {v:?} is not like 2s, 500ms, 5min or 0"));
                    defaults.statement_timeout
                }
            }
        };
        if errors.is_empty() {
            Ok(Self {
                max_connections,
                statement_timeout,
            })
        } else {
            Err(ConfigError(errors))
        }
    }
}

fn valid_timeout(v: &str) -> bool {
    let digits = v.trim_end_matches(|c: char| c.is_ascii_alphabetic());
    let unit = &v[digits.len()..];
    !digits.is_empty()
        && digits.bytes().all(|b| b.is_ascii_digit())
        && matches!(unit, "" | "ms" | "s" | "min")
}

pub fn pool(database_url: &str, settings: &PoolSettings) -> Result<PgPool, sqlx::Error> {
    let options = PgConnectOptions::from_str(database_url)?.options([
        ("statement_timeout", settings.statement_timeout.as_str()),
        ("jit", "off"),
    ]);
    Ok(PgPoolOptions::new()
        .max_connections(settings.max_connections)
        .acquire_timeout(Duration::from_secs(1))
        .connect_lazy_with(options))
}

#[cfg(test)]
mod tests {
    use super::*;

    fn load(vars: &[(&str, &str)]) -> Result<PoolSettings, ConfigError> {
        PoolSettings::load("worktime", PoolSettings::new(16, "2s"), |k| {
            vars.iter()
                .find(|(n, _)| *n == k)
                .map(|(_, v)| (*v).to_owned())
        })
    }

    #[test]
    fn defaults_apply_without_variables() {
        assert_eq!(load(&[]), Ok(PoolSettings::new(16, "2s")));
    }

    #[test]
    fn variables_override_defaults() {
        let s = load(&[
            ("WORKTIME_DB_POOL_MAX", "4"),
            ("WORKTIME_STATEMENT_TIMEOUT", "120s"),
        ]);
        assert_eq!(s, Ok(PoolSettings::new(4, "120s")));
    }

    #[test]
    fn invalid_values_are_all_reported() {
        let err = load(&[
            ("WORKTIME_DB_POOL_MAX", "0"),
            ("WORKTIME_STATEMENT_TIMEOUT", "2 hours"),
        ])
        .unwrap_err();
        assert_eq!(err.0.len(), 2);
    }
}
