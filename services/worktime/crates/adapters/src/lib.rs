pub mod copies;
pub mod fixtures;
mod load;

pub use load::{LoadError, Loaded, load};

pub static MIGRATOR: sqlx::migrate::Migrator = sqlx::migrate!("../../migrations");
