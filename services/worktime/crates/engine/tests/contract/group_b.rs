//! Group B: working day, periods, time bank (D-024, D-031) — the parts brief 07 covers.
//! Working-day splits (T-05, T-07, T-42 end of day) are not in the public output; they are checked
//! by unit tests next to the code (`engine::workday`). Overtime measures of T-05 come with brief 08.

use engine::{CorrectionOp, IssueKind, Measure, Minutes};
use jiff::civil;

use crate::scenario::{employment, scenario};

#[test]
fn t05_segments_keep_their_work_dates() {
    let s = scenario()
        .plan_on(0, "06:00", "14:00")
        .plan_on(1, "04:00", "12:00")
        .punches(["IN 06:00", "OUT 14:00", "+1 IN 04:00", "+1 OUT 12:00"]);
    let r = s.run();

    let dates: Vec<_> = r.segments.iter().map(|p| p.work_date).collect();
    assert_eq!(dates, [s.date(0), s.date(1)]);
    assert!(!r.blocks_closing());
}

#[test]
fn t07_night_shift_belongs_to_its_start_day() {
    let s = scenario()
        .plan("22:00", "06:00")
        .punches(["IN 22:00", "+1 OUT 06:00"]);
    let r = s.run();

    assert_eq!(r.segments.len(), 1);
    assert_eq!(r.segments[0].work_date, s.date(0));
    assert!(r.segments[0].certain);
}

#[test]
fn t42_working_day_across_dst_change() {
    // Night of the spring change (2:00 → 3:00).
    let s = scenario()
        .on(civil::date(2026, 3, 28))
        .plan("22:00", "06:00")
        .punches(["IN 22:00", "+1 OUT 06:00"]);
    let r = s.run();

    let worked = r.segments[0].end.duration_since(r.segments[0].start);
    assert_eq!(worked.as_hours(), 7);
    let start = s.at("22:00");
    assert!(r.issues.iter().any(|i| i.kind
        == IssueKind::DstWorkingDay {
            working_day_start: start
        }));
    assert!(r.blocks_closing());

    let accepted = s
        .correction(CorrectionOp::AcceptDstWarning {
            employment: employment('A'),
            working_day_start: start,
        })
        .run();
    assert!(!accepted.blocks_closing());
}

#[test]
fn t43_daily_rest_violation() {
    // OUT Mon 22:00, IN Tue 7:00 (pairs completed with IN Mon 14:00, OUT Tue 15:00): 9 h of rest.
    let s = scenario().punches(["IN 14:00", "OUT 22:00", "+1 IN 07:00", "+1 OUT 15:00"]);
    let r = s.run();

    let monday = r
        .days
        .iter()
        .find(|d| d.date == s.date(0))
        .expect("Monday has a day result");
    assert_eq!(
        monday.measures.get(Measure::DailyRestViolation),
        Minutes(120)
    );
    assert!(!r.blocks_closing());
}
