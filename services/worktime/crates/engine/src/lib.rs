//! Working-time calculation engine: facts + policy → measures (core §4, §5).
//!
//! Pure and synchronous: no IO, no clock, no async runtime (D-018). The pipeline:
//! punches + corrections → segments → assignment to employments (D-005) → policy → measures.
#![warn(missing_docs)]

mod model;
mod output;
mod segments;

pub use model::*;
pub use output::*;

/// Calculates one person over a range of work dates.
///
/// Pure: same input → same output. Input facts must cover the range ±1 day (night shifts, working day)
/// and whole settlement periods for period measures (otherwise [`PeriodResult::partial`] is `true`).
///
/// Implemented so far: segments, record errors and suggestions (step 1, D-031). Days and periods
/// come with briefs 07–08.
pub fn calculate(input: &PersonInput, range: DateRange) -> Calculation {
    let (mut segments, mut issues) = segments::build(input, &[]);
    // Accepted suggestions become punches; a second pass pairs them like any fact (D-023).
    let accepted = segments::accepted_suggestions(input, &issues);
    if !accepted.is_empty() {
        (segments, issues) = segments::build(input, &accepted);
    }
    segments.retain(|s| range.contains(s.work_date));
    issues.retain(|i| range.contains(i.date));
    Calculation {
        segments,
        days: Vec::new(),
        periods: Vec::new(),
        issues,
    }
}
