use std::str::FromStr;
use std::time::Duration;

use sqlx::PgPool;
use sqlx::postgres::{PgConnectOptions, PgPoolOptions};

use crate::config::ConfigError;

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct PoolSettings {
    pub connections: u32,
    pub fixed: u32,
    pub statement_timeout: String,
}

impl PoolSettings {
    pub fn new(connections: u32, fixed: u32, statement_timeout: &str) -> Self {
        Self {
            connections,
            fixed,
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
        let fixed = defaults.fixed;
        let connections = match get("DB_CONNECTIONS_MAX") {
            (_, None) => defaults.connections,
            (key, Some(v)) => match v.parse::<u32>() {
                Ok(n) if n > 0 => {
                    let pool = n.saturating_sub(fixed);
                    if pool < 2 {
                        errors.push(format!(
                            "{key}: budget {n} is below {} ({fixed} fixed connections + a pool of at least 2)",
                            fixed + 2
                        ));
                        defaults.connections
                    } else {
                        n
                    }
                }
                _ => {
                    errors.push(format!("{key}: {v:?} is not a positive integer"));
                    defaults.connections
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
                connections,
                fixed,
                statement_timeout,
            })
        } else {
            Err(ConfigError(errors))
        }
    }

    pub fn pool_size(&self) -> u32 {
        self.connections.saturating_sub(self.fixed).max(1)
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
        .max_connections(settings.pool_size())
        .acquire_timeout(Duration::from_secs(1))
        .connect_lazy_with(options))
}

#[cfg(test)]
mod tests {
    use super::*;

    fn load(vars: &[(&str, &str)]) -> Result<PoolSettings, ConfigError> {
        PoolSettings::load("worktime", PoolSettings::new(27, 11, "2s"), |k| {
            vars.iter()
                .find(|(n, _)| *n == k)
                .map(|(_, v)| (*v).to_owned())
        })
    }

    #[test]
    fn defaults_apply_without_variables() {
        assert_eq!(load(&[]), Ok(PoolSettings::new(27, 11, "2s")));
    }

    #[test]
    fn variables_override_defaults() {
        let s = load(&[
            ("WORKTIME_DB_CONNECTIONS_MAX", "20"),
            ("WORKTIME_STATEMENT_TIMEOUT", "120s"),
        ]);
        assert_eq!(s, Ok(PoolSettings::new(20, 11, "120s")));
    }

    #[test]
    fn invalid_values_are_all_reported() {
        let err = load(&[
            ("WORKTIME_DB_CONNECTIONS_MAX", "0"),
            ("WORKTIME_STATEMENT_TIMEOUT", "2 hours"),
        ])
        .unwrap_err();
        assert_eq!(err.0.len(), 2);
    }

    #[test]
    fn connections_max_sets_pool_size() {
        let s = load(&[("WORKTIME_DB_CONNECTIONS_MAX", "20")]).unwrap();
        assert_eq!(s.connections, 20);
        assert_eq!(s.pool_size(), 9);
    }

    #[test]
    fn budget_below_fixed_plus_two_is_an_error() {
        let err = load(&[("WORKTIME_DB_CONNECTIONS_MAX", "12")]).unwrap_err();
        assert!(err.0.iter().any(|m| m.contains("below 13")));
    }

    #[test]
    fn pool_max_is_ignored() {
        assert_eq!(
            load(&[("WORKTIME_DB_POOL_MAX", "4")]),
            Ok(PoolSettings::new(27, 11, "2s"))
        );
    }

    #[test]
    fn pool_size_is_at_least_one() {
        assert_eq!(PoolSettings::new(1, 0, "0").pool_size(), 1);
        assert_eq!(PoolSettings::new(2, 5, "0").pool_size(), 1);
    }
}
