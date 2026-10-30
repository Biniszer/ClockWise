//! Adapters of the worktime service: Postgres copies, policies and bulk loading (D-018, D-038).
#![warn(missing_docs)]

pub mod copies;
pub mod fixtures;
mod load;

pub use load::{LoadError, Loaded, load};

/// Migrations of the worktime database (`worktime migrate`).
pub static MIGRATOR: sqlx::migrate::Migrator = sqlx::migrate!("../../migrations");
