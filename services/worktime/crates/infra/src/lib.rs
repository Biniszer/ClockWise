//! Technical infrastructure of the worktime binary: configuration, telemetry, health, HTTP server.
//! No domain rules here (core §6.3).

pub mod config;
pub mod health;
pub mod server;
pub mod telemetry;
