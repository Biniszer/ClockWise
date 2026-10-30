//! Group B: working day, periods, time bank (D-024, D-031) — the parts brief 07 covers.
//! Working-day splits (T-05, T-07, T-42 end of day) are not in the public output; they are checked
//! by unit tests next to the code (`engine::workday`). Overtime measures of T-05 come with brief 08.

use engine::{CorrectionOp, IssueKind, Measure, Minutes};
use jiff::civil;

use crate::scenario::{Scenario, employment, scenario};

#[test]
fn t05_segments_keep_their_work_dates() {
    let s = scenario()
        .plan_on(0, "06:00", "14:00")
        .plan_on(1, "04:00", "12:00")
        .attendance_events(["IN 06:00", "OUT 14:00", "+1 IN 04:00", "+1 OUT 12:00"]);
    let r = s.run();

    let dates: Vec<_> = r.segments.iter().map(|p| p.work_date).collect();
    assert_eq!(dates, [s.date(0), s.date(1)]);
    assert!(!r.blocks_closing());
}

#[test]
fn t07_night_shift_belongs_to_its_start_day() {
    let s = scenario()
        .plan("22:00", "06:00")
        .attendance_events(["IN 22:00", "+1 OUT 06:00"]);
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
        .attendance_events(["IN 22:00", "+1 OUT 06:00"]);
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
    let s = scenario().attendance_events(["IN 14:00", "OUT 22:00", "+1 IN 07:00", "+1 OUT 15:00"]);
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

#[test]
fn t05_daily_overtime_in_monday_working_day() {
    let r = scenario()
        .plan_on(0, "06:00", "14:00")
        .plan_on(1, "04:00", "12:00")
        .attendance_events(["IN 06:00", "OUT 14:00", "+1 IN 04:00", "+1 OUT 12:00"]);
    let mon = Scenario::day(&r.run(), r.date(0));
    // Tue 4–6 elapses in Monday's working day: 2 h of daily overtime there (night hours → higher rate).
    assert_eq!(
        mon.get(Measure::OvertimeDailyLower) + mon.get(Measure::OvertimeDailyHigher),
        Minutes(120)
    );
}

#[test]
fn t06_flexible_time() {
    let r = scenario()
        .policy(|p| p.flexible_time = true)
        .plan_on(0, "06:00", "14:00")
        .plan_on(1, "04:00", "12:00")
        .attendance_events(["IN 06:00", "OUT 14:00", "+1 IN 04:00", "+1 OUT 12:00"])
        .run();
    let overtime: i64 = r
        .days
        .iter()
        .map(|d| {
            d.measures.get(Measure::OvertimeDailyLower).0
                + d.measures.get(Measure::OvertimeDailyHigher).0
        })
        .sum();
    assert_eq!(overtime, 0);
}

#[test]
fn t08_period_cut() {
    // Quarterly (from January) until 14.02, monthly from 15.02.
    let s = scenario()
        .on(civil::date(2026, 1, 1))
        .attendance_events(["+44 IN 08:00", "+44 OUT 16:00"]);
    let mut input = s.input();
    let quarterly = input.employments[0].policy.0[0].value.clone();
    let monthly = engine::PolicyVersion {
        period: engine::PeriodDefinition {
            months: 1,
            anchor_month: 1,
        },
        ..quarterly.clone()
    };
    input.employments[0].policy = engine::Temporal(vec![
        engine::Validity {
            from: civil::date(2025, 12, 1),
            until: Some(civil::date(2026, 2, 14)),
            value: engine::PolicyVersion {
                period: engine::PeriodDefinition {
                    months: 3,
                    anchor_month: 1,
                },
                ..quarterly
            },
        },
        engine::Validity {
            from: civil::date(2026, 2, 15),
            until: None,
            value: monthly,
        },
    ]);
    let range = engine::DateRange {
        start: civil::date(2026, 1, 1),
        end: civil::date(2026, 4, 30),
    };
    let r = engine::calculate(&input, range);

    let periods: Vec<_> = r
        .periods
        .iter()
        .map(|p| (p.period.start, p.period.end))
        .collect();
    assert_eq!(
        periods,
        [
            (civil::date(2026, 1, 1), civil::date(2026, 2, 14)),
            (civil::date(2026, 2, 15), civil::date(2026, 2, 28)),
            (civil::date(2026, 3, 1), civil::date(2026, 3, 31)),
            (civil::date(2026, 4, 1), civil::date(2026, 4, 30)),
        ]
    );
}

#[test]
fn t09_time_off_at_employer_initiative() {
    // Balance 3 h, time off 1:1.5 for 3 h → balance 1 h (1 h of balance = 1.5 h off).
    let r = scenario()
        .bank_opening(180)
        .plan("08:00", "16:00")
        .absence_hours(
            engine::AbsenceBehaviour::TimeOffOvertime1To1_5,
            0,
            "13:00",
            0,
            "16:00",
        )
        .attendance_events(["IN 08:00", "OUT 13:00"])
        .run();
    assert_eq!(
        r.periods[0].measures.get(Measure::TimeBankBalance),
        Minutes(60)
    );
}
