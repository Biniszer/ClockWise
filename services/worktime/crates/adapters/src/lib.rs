pub mod copies;
pub mod fixtures;
pub mod http;
mod load;
pub mod policies;

pub use load::{LoadError, Loaded, load};

pub static MIGRATOR: sqlx::migrate::Migrator = sqlx::migrate!("../../migrations");
