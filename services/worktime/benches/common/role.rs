use std::error::Error;
use std::process::{Child, Command};
use std::time::Duration;

pub struct Role(Child);

impl Role {
    pub fn start(
        role: &str,
        addr: &str,
        cpus: &str,
        env: &[(&str, &str)],
    ) -> std::io::Result<Self> {
        let exe = env!("CARGO_BIN_EXE_worktime");
        let mut command = match std::env::var(cpus) {
            Ok(list) => {
                let mut c = Command::new("taskset");
                c.args(["-c", &list, exe]);
                c
            }
            Err(_) => Command::new(exe),
        };
        Ok(Self(
            command
                .arg(role)
                .env("HTTP_ADDR", addr)
                .envs(env.iter().copied())
                .env_remove("OTEL_EXPORTER_OTLP_ENDPOINT")
                .spawn()?,
        ))
    }

    pub fn peak_memory_mb(&self) -> u64 {
        std::fs::read_to_string(format!("/proc/{}/status", self.0.id()))
            .ok()
            .and_then(|s| {
                s.lines()
                    .find(|l| l.starts_with("VmHWM:"))
                    .and_then(|l| l.split_whitespace().nth(1)?.parse::<u64>().ok())
            })
            .map_or(0, |kb| kb / 1024)
    }
}

impl Drop for Role {
    fn drop(&mut self) {
        let _ = self.0.kill();
        let _ = self.0.wait();
    }
}

pub async fn ready(http: &reqwest::Client, addr: &str) -> Result<(), Box<dyn Error>> {
    for _ in 0..600 {
        if let Ok(r) = http.get(format!("http://{addr}/readyz")).send().await
            && r.status().is_success()
        {
            return Ok(());
        }
        tokio::time::sleep(Duration::from_millis(100)).await;
    }
    Err(format!("{addr} not ready").into())
}
