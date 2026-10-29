//! Working-time calculation engine: facts + policy → measures (core §4, §5).
//!
//! Pure and synchronous: no IO, no clock, no async runtime (D-018). The pipeline:
//! punches + corrections → segments → assignment to employments (D-005) → policy → measures.
#![warn(missing_docs)]

mod assignment;
mod ctx;
mod model;
mod output;
mod segments;
mod workday;

pub use model::*;
pub use output::*;

/// Calculates one person over a range of work dates.
///
/// Pure: same input → same output. Input facts must cover the range ±1 day (night shifts, working day)
/// and whole settlement periods for period measures (otherwise [`PeriodResult::partial`] is `true`).
///
/// Implemented so far: segments with record errors and suggestions (D-031), assignment to employments
/// and work dates (D-005), working days with the DST warning, rest measures. Other measures come with
/// brief 08.
pub fn calculate(input: &PersonInput, range: DateRange) -> Calculation {
    let ctx = ctx::Ctx::new(input);
    let (mut segments, mut issues) = segments::build(&ctx, input, &[]);
    // Accepted suggestions become punches; a second pass pairs them like any fact (D-023).
    let accepted = segments::accepted_suggestions(input, &issues);
    if !accepted.is_empty() {
        (segments, issues) = segments::build(&ctx, input, &accepted);
    }

    let (mut segments, assignment_issues) = assignment::assign(&ctx, input, segments);
    issues.extend(assignment_issues);

    let working_days = workday::working_days(&ctx, &segments);
    issues.extend(workday::dst_issues(&ctx, input, &working_days));
    let mut days: Vec<DayResult> = workday::rest_measures(&ctx, &segments)
        .into_iter()
        .map(|((employment, date), values)| DayResult {
            employment,
            date,
            measures: Measures(values.into_iter().collect()),
        })
        .collect();

    segments.retain(|s| range.contains(s.work_date));
    issues.retain(|i| range.contains(i.date));
    days.retain(|d| range.contains(d.date));
    Calculation {
        segments,
        days,
        periods: Vec::new(),
        issues,
    }
}
