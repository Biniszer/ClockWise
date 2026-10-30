//! Safety net for engine optimizations: the full result of 1 000 synthetic people × year must not change.
//!
//! A deliberate change of the result updates `EXPECTED` — say why in the commit.

use engine::DateRange;
use jiff::civil;
use rayon::prelude::*;

const PEOPLE: u64 = 1_000;
const YEAR: i16 = 2026;
const EXPECTED: u64 = 0x3393_0f15_dda6_9c32;

/// FNV-1a: stable across Rust releases, unlike `DefaultHasher`.
fn fnv1a(hash: u64, bytes: &[u8]) -> u64 {
    bytes.iter().fold(hash, |h, b| {
        (h ^ u64::from(*b)).wrapping_mul(0x0100_0000_01B3)
    })
}

#[test]
fn result_of_thousand_people_year_is_unchanged() {
    let year = DateRange {
        start: civil::date(YEAR, 1, 1),
        end: civil::date(YEAR, 12, 31),
    };
    let results: Vec<String> = (0..PEOPLE)
        .into_par_iter()
        .map(|i| {
            format!(
                "{:?}",
                engine::calculate(&synth::generate(synth::DEFAULT_SEED, i, YEAR), year)
            )
        })
        .collect();
    let hash = results
        .iter()
        .fold(0xCBF2_9CE4_8422_2325, |h, r| fnv1a(h, r.as_bytes()));
    assert_eq!(hash, EXPECTED, "engine result changed: {hash:#018x}");
}
