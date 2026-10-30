//! Engine throughput (brief 09): `nx run worktime:bench [-- 400|10000|100000 ...]`, all three by default.
//!
//! Generation happens in batches outside the measured time; only `calculate` on a fixed-size `rayon` pool
//! is timed. The live-path estimate is 1 person × month, single-threaded, without a database.
#![allow(clippy::print_stdout, reason = "the report goes to stdout")]

use std::error::Error;
use std::hint::black_box;
use std::time::{Duration, Instant};

use engine::{DateRange, PersonInput};
use jiff::civil;
use rayon::prelude::*;

const YEAR: i16 = 2026;
const BATCH: u64 = 1_000;
const LIVE_SAMPLES: usize = 10_000;
const LIVE_PEOPLE: u64 = 1_000;
const SCENARIOS: [u64; 3] = [400, 10_000, 100_000];

struct Run {
    people: u64,
    compute: Duration,
}

fn main() -> Result<(), Box<dyn Error>> {
    // `cargo bench` passes `--bench` to custom harnesses.
    let args: Vec<u64> = std::env::args()
        .skip(1)
        .filter(|a| a != "--bench")
        .map(|a| a.parse())
        .collect::<Result<_, _>>()?;
    let scenarios = if args.is_empty() {
        SCENARIOS.to_vec()
    } else {
        args
    };
    let threads = std::thread::available_parallelism()?.get();
    let pool = rayon::ThreadPoolBuilder::new()
        .num_threads(threads)
        .build()?;
    let seed = synth::DEFAULT_SEED;
    let cpu = cpu_model();
    println!("engine throughput — seed {seed:#x}, year {YEAR}, {threads} threads, {cpu}");

    let year = DateRange {
        start: civil::date(YEAR, 1, 1),
        end: civil::date(YEAR, 12, 31),
    };
    let mut runs = Vec::new();
    for people in scenarios {
        let mut compute = Duration::ZERO;
        let mut next = 0;
        while next < people {
            let end = (next + BATCH).min(people);
            let batch: Vec<PersonInput> = pool.install(|| {
                (next..end)
                    .into_par_iter()
                    .map(|i| synth::generate(seed, i, YEAR))
                    .collect()
            });
            let started = Instant::now();
            let results: Vec<_> = pool.install(|| {
                batch
                    .par_iter()
                    .map(|p| engine::calculate(p, year))
                    .collect()
            });
            compute += started.elapsed();
            black_box(&results);
            next = end;
        }
        let run = Run { people, compute };
        println!(
            "{:>7} people × year: {:>8.3} s  {:>9.0} people/s  {:.3} ms per person-year",
            run.people,
            run.compute.as_secs_f64(),
            run.people as f64 / run.compute.as_secs_f64(),
            run.compute.as_secs_f64() * 1_000.0 / run.people as f64,
        );
        runs.push(run);
    }

    let (p50, p95) = live_month(seed);
    let peak = peak_memory_mb();
    println!(
        "1 person × month (live, 1 thread, {LIVE_SAMPLES} samples): p50 {p50:.3} ms, p95 {p95:.3} ms"
    );
    println!("peak memory: {peak:.0} MB");

    let scenarios: Vec<String> = runs
        .iter()
        .map(|r| {
            format!(
                r#"{{"people":{},"seconds":{:.3},"people_per_s":{:.0},"ms_per_person_year":{:.4}}}"#,
                r.people,
                r.compute.as_secs_f64(),
                r.people as f64 / r.compute.as_secs_f64(),
                r.compute.as_secs_f64() * 1_000.0 / r.people as f64,
            )
        })
        .collect();
    println!(
        r#"{{"seed":{seed},"year":{YEAR},"threads":{threads},"cpu":"{}","scenarios":[{}],"live_month_p50_ms":{p50:.3},"live_month_p95_ms":{p95:.3},"peak_memory_mb":{peak:.0}}}"#,
        cpu.replace('"', "'"),
        scenarios.join(","),
    );
    Ok(())
}

/// p50 / p95 of one person × one month: the facts of the month ±1 day, as the live path loads them.
fn live_month(seed: u64) -> (f64, f64) {
    let people: Vec<PersonInput> = (0..LIVE_PEOPLE)
        .map(|i| synth::generate(seed, i, YEAR))
        .collect();
    let mut samples = Vec::with_capacity(LIVE_SAMPLES);
    for k in 0..LIVE_SAMPLES {
        let month = (k % 12) as i8 + 1;
        let start = civil::date(YEAR, month, 1);
        let range = DateRange {
            start,
            end: start.last_of_month(),
        };
        let input = month_slice(&people[k % people.len()], range);
        let started = Instant::now();
        black_box(engine::calculate(&input, range));
        samples.push(started.elapsed().as_secs_f64() * 1_000.0);
    }
    samples.sort_by(f64::total_cmp);
    (
        samples[samples.len() / 2],
        samples[samples.len() * 95 / 100],
    )
}

fn month_slice(person: &PersonInput, range: DateRange) -> PersonInput {
    let from = range.start.saturating_sub(jiff::Span::new().days(1));
    let to = range.end.saturating_add(jiff::Span::new().days(1));
    let mut input = person.clone();
    input.attendance_events.retain(|p| {
        let date = input.time_zone.to_datetime(p.at).date();
        from <= date && date <= to
    });
    for e in &mut input.employments {
        e.plans.retain(|p| from <= p.date && p.date <= to);
    }
    input
}

fn cpu_model() -> String {
    std::fs::read_to_string("/proc/cpuinfo")
        .ok()
        .and_then(|s| {
            s.lines()
                .find(|l| l.starts_with("model name"))
                .map(|l| l.split(':').nth(1).unwrap_or("").trim().to_owned())
        })
        .unwrap_or_else(|| "unknown CPU".to_owned())
}

/// Peak resident memory (`VmHWM`), Linux only.
fn peak_memory_mb() -> f64 {
    std::fs::read_to_string("/proc/self/status")
        .ok()
        .and_then(|s| {
            s.lines()
                .find(|l| l.starts_with("VmHWM:"))
                .and_then(|l| l.split_whitespace().nth(1)?.parse::<f64>().ok())
        })
        .map_or(0.0, |kb| kb / 1024.0)
}
