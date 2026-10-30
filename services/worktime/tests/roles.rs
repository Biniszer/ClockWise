#![allow(clippy::unwrap_used, reason = "integration test")]

use std::process::Command;

#[test]
fn worker_refuses_zero_report_threads() {
    let out = Command::new(env!("CARGO_BIN_EXE_worktime"))
        .arg("worker-reports")
        .env("CLOCKWISE_INSTANCE", "test")
        .env(
            "DATABASE_URL",
            "postgres://worktime@127.0.0.1:1/test_worktime",
        )
        .env("WORKTIME_REPORT_THREADS", "0")
        .output()
        .unwrap();

    assert!(!out.status.success());
    assert!(String::from_utf8_lossy(&out.stderr).contains("WORKTIME_REPORT_THREADS"));
}
