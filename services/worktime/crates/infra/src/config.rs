use std::fmt;
use std::net::SocketAddr;
use std::str::FromStr;
use std::time::Duration;

use sqlx::postgres::PgConnectOptions;

/// Configuration every role needs (D-035).
#[derive(Debug, Clone)]
pub struct Config {
    pub instance: String,
    pub database_url: String,
    pub http_addr: SocketAddr,
    pub shutdown_timeout: Duration,
    /// `None` disables telemetry export.
    pub otlp_endpoint: Option<String>,
}

/// All configuration problems at once, one per line.
#[derive(Debug, PartialEq, Eq)]
pub struct ConfigError(pub Vec<String>);

impl fmt::Display for ConfigError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "invalid configuration:\n{}", self.0.join("\n"))
    }
}

impl std::error::Error for ConfigError {}

impl Config {
    /// Reads the process environment.
    pub fn from_env(service: &str, default_addr: &str) -> Result<Self, ConfigError> {
        Self::load(service, default_addr, |k| std::env::var(k).ok())
    }

    /// `lookup` returns the variable's value; the database name must be `<instance>_<service>`.
    pub fn load(
        service: &str,
        default_addr: &str,
        lookup: impl Fn(&str) -> Option<String>,
    ) -> Result<Self, ConfigError> {
        let get = |k: &str| {
            lookup(k)
                .map(|v| v.trim().to_owned())
                .filter(|v| !v.is_empty())
        };
        let mut errors = Vec::new();

        let instance = get("CLOCKWISE_INSTANCE").unwrap_or_default();
        if instance.is_empty() {
            errors.push("CLOCKWISE_INSTANCE: required".to_owned());
        } else if !valid_instance(&instance) {
            errors.push(format!(
                "CLOCKWISE_INSTANCE: {instance:?} does not match ^[a-z][a-z0-9]{{0,15}}$"
            ));
        }

        let database_url = get("DATABASE_URL").unwrap_or_default();
        if database_url.is_empty() {
            errors.push("DATABASE_URL: required".to_owned());
        } else {
            let want = format!("{instance}_{service}");
            match PgConnectOptions::from_str(&database_url) {
                Err(_) => errors.push("DATABASE_URL: not a valid URL".to_owned()),
                Ok(opts) if opts.get_database() != Some(want.as_str()) => errors.push(format!(
                    "DATABASE_URL: database {:?}, expected {want:?}",
                    opts.get_database().unwrap_or_default()
                )),
                Ok(_) => {}
            }
        }

        let addr = get("HTTP_ADDR").unwrap_or_else(|| default_addr.to_owned());
        // ":8105" means every interface, as in Go.
        let addr = if addr.starts_with(':') {
            format!("0.0.0.0{addr}")
        } else {
            addr
        };
        let http_addr = addr.parse().unwrap_or_else(|_| {
            errors.push(format!("HTTP_ADDR: {addr:?} is not host:port"));
            SocketAddr::from(([0, 0, 0, 0], 0))
        });

        let shutdown_timeout = match get("SHUTDOWN_TIMEOUT") {
            None => Duration::from_secs(25),
            Some(v) => match v.parse::<jiff::SignedDuration>().map(Duration::try_from) {
                Ok(Ok(d)) if !d.is_zero() => d,
                _ => {
                    errors.push(format!(
                        "SHUTDOWN_TIMEOUT: {v:?} is not a positive duration"
                    ));
                    Duration::ZERO
                }
            },
        };

        if !errors.is_empty() {
            return Err(ConfigError(errors));
        }
        Ok(Self {
            instance,
            database_url,
            http_addr,
            shutdown_timeout,
            otlp_endpoint: get("OTEL_EXPORTER_OTLP_ENDPOINT"),
        })
    }
}

fn valid_instance(s: &str) -> bool {
    let mut chars = s.chars();
    s.len() <= 16
        && chars.next().is_some_and(|c| c.is_ascii_lowercase())
        && chars.all(|c| c.is_ascii_lowercase() || c.is_ascii_digit())
}

#[cfg(test)]
mod tests {
    use super::*;

    const OK_URL: &str = "postgres://worktime@localhost:5432/dev_worktime";

    fn load(vars: &[(&str, &str)]) -> Result<Config, ConfigError> {
        Config::load("worktime", ":8105", |k| {
            vars.iter()
                .find(|(name, _)| *name == k)
                .map(|(_, v)| (*v).to_owned())
        })
    }

    fn errors(vars: &[(&str, &str)]) -> String {
        load(vars).unwrap_err().to_string()
    }

    #[test]
    fn valid_with_defaults() {
        let c = load(&[("CLOCKWISE_INSTANCE", "dev"), ("DATABASE_URL", OK_URL)]).unwrap();
        assert_eq!(c.http_addr.port(), 8105);
        assert_eq!(c.shutdown_timeout, Duration::from_secs(25));
        assert_eq!(c.otlp_endpoint, None);
    }

    #[test]
    fn missing_instance() {
        assert!(errors(&[("DATABASE_URL", OK_URL)]).contains("CLOCKWISE_INSTANCE: required"));
    }

    #[test]
    fn instance_pattern() {
        let e = errors(&[("CLOCKWISE_INSTANCE", "Dev-1"), ("DATABASE_URL", OK_URL)]);
        assert!(
            e.contains("CLOCKWISE_INSTANCE: \"Dev-1\" does not match"),
            "{e}"
        );
    }

    #[test]
    fn database_name_mismatch() {
        let e = errors(&[
            ("CLOCKWISE_INSTANCE", "dev"),
            (
                "DATABASE_URL",
                "postgres://worktime@localhost/test_worktime",
            ),
        ]);
        assert!(
            e.contains(r#"DATABASE_URL: database "test_worktime", expected "dev_worktime""#),
            "{e}"
        );
    }

    #[test]
    fn two_missing_in_one_message() {
        let e = errors(&[]);
        assert!(
            e.contains("CLOCKWISE_INSTANCE: required") && e.contains("DATABASE_URL: required"),
            "{e}"
        );
    }

    #[test]
    fn bad_timeout() {
        let e = errors(&[
            ("CLOCKWISE_INSTANCE", "dev"),
            ("DATABASE_URL", OK_URL),
            ("SHUTDOWN_TIMEOUT", "soon"),
        ]);
        assert!(e.contains("SHUTDOWN_TIMEOUT"), "{e}");
    }
}
