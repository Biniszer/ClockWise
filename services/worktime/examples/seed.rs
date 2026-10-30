//! Loads N synthetic people × year into the database from `DATABASE_URL` (brief 10):
//! `nx run worktime:seed -- [people] [year]`, default 400 people, 2026. Migrations must have run.
#![allow(clippy::print_stdout, reason = "progress goes to stdout")]

use std::error::Error;
use std::time::Instant;

use sqlx::postgres::PgPoolOptions;

const BATCH: u64 = 1_000;

#[tokio::main]
async fn main() -> Result<(), Box<dyn Error>> {
    let args: Vec<String> = std::env::args().skip(1).collect();
    let people: u64 = args.first().map_or(Ok(400), |a| a.parse())?;
    let year: i16 = args.get(1).map_or(Ok(2026), |a| a.parse())?;
    let pool = PgPoolOptions::new()
        .max_connections(1)
        .connect(&std::env::var("DATABASE_URL")?)
        .await?;
    let started = Instant::now();
    let mut next = 0;
    while next < people {
        let end = (next + BATCH).min(people);
        let batch: Vec<_> = (next..end)
            .map(|i| {
                (
                    synth::person_id(i),
                    synth::generate(synth::DEFAULT_SEED, i, year),
                )
            })
            .collect();
        let refs: Vec<_> = batch.iter().map(|(p, input)| (*p, input)).collect();
        let mut tx = pool.begin().await?;
        adapters::fixtures::insert(&mut tx, &refs).await?;
        tx.commit().await?;
        next = end;
        println!(
            "{next:>7} / {people} people, {:.0} s",
            started.elapsed().as_secs_f64()
        );
    }
    Ok(())
}
