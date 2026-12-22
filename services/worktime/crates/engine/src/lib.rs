mod assignment;
mod ctx;
mod measures;
mod model;
mod output;
pub mod policy;
mod segments;
mod spans;
mod workday;

pub use measures::{period_norm, settlement_periods};
pub use model::*;
pub use output::*;

pub fn calculate(
    input: &PersonInput,
    range: DateRange,
    now: Option<jiff::Timestamp>,
) -> Calculation {
    let ctx = ctx::Ctx::new(input);
    let (mut segments, mut issues) = segments::build(&ctx, input, &[], now);
    let accepted = segments::accepted_suggestions(input, &issues);
    if !accepted.is_empty() {
        (segments, issues) = segments::build(&ctx, input, &accepted, now);
    }

    let (mut segments, assignment_issues) = assignment::assign(&ctx, input, segments);
    issues.extend(assignment_issues);

    let task = |employment: Option<EmploymentId>, date| {
        let e = match employment {
            Some(id) => input.employments.iter().find(|e| e.id == id),
            None => input.employments.first(),
        };
        e.and_then(|e| e.policy.at(date))
            .is_some_and(|p| p.system == WorkingTimeSystem::Task)
    };
    segments.retain(|s| !task(s.employment, s.work_date));
    issues.retain(|i| !task(i.employment, i.date));

    let working_days = workday::working_days(&ctx, &workday::pieces(&segments));
    issues.extend(workday::dst_issues(&ctx, input, &working_days));
    let measured = measures::measure(&ctx, input, &segments, range);
    issues.extend(measured.issues);
    let mut days = measured.days;
    for ((employment, date), values) in workday::rest_measures(&ctx, &segments) {
        let index = match days
            .iter()
            .position(|d| d.employment == employment && d.date == date)
        {
            Some(i) => i,
            None => {
                days.push(DayResult {
                    employment,
                    date,
                    measures: Measures::default(),
                });
                days.len() - 1
            }
        };
        days[index].measures.0.extend(values);
    }
    days.sort_by_key(|d| (d.employment, d.date));

    segments.retain(|s| range.contains(s.work_date));
    issues.retain(|i| range.contains(i.date));
    days.retain(|d| range.contains(d.date));
    Calculation {
        segments,
        days,
        periods: measured.periods,
        issues,
    }
}
