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
    let r = engine::calculate(&input, range, None);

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

fn march_and_april(s: &Scenario) -> engine::Calculation {
    engine::calculate(
        &s.input(),
        engine::DateRange {
            start: civil::date(2026, 3, 1),
            end: civil::date(2026, 4, 30),
        },
        None,
    )
}

fn bank(r: &engine::Calculation) -> Vec<(Minutes, Minutes)> {
    r.periods
        .iter()
        .map(|p| {
            (
                p.measures.get(Measure::TimeBankBalance),
                p.measures.get(Measure::TimeBankPayout),
            )
        })
        .collect()
}

#[test]
fn bank_paid_out_at_period_end_starts_the_next_period_at_zero() {
    let s = scenario().bank_opening(90);
    assert_eq!(
        bank(&march_and_april(&s)),
        [(Minutes(90), Minutes(90)), (Minutes(0), Minutes(0))]
    );
}

#[test]
fn bank_carried_over_opens_the_next_period() {
    let s = scenario()
        .bank_opening(90)
        .policy(|p| p.bank_at_period_end = engine::BankAtPeriodEnd::CarryOver);
    assert_eq!(
        bank(&march_and_april(&s)),
        [(Minutes(90), Minutes(0)), (Minutes(90), Minutes(0))]
    );
}

#[test]
fn negative_bank_is_carried_over_even_when_paid_out() {
    let s = scenario()
        .plan("08:00", "16:00")
        .absence_hours(
            engine::AbsenceBehaviour::TimeOffOvertime1To1,
            0,
            "14:00",
            0,
            "16:00",
        )
        .attendance_events(["IN 08:00", "OUT 14:00"]);
    assert_eq!(
        bank(&march_and_april(&s)),
        [(Minutes(-120), Minutes(0)), (Minutes(-120), Minutes(0))]
    );
}

#[test]
fn every_measure_code_maps_back_to_its_measure() {
    for m in Measure::ALL {
        assert_eq!(Measure::from_code(m.code()), Some(m));
    }
}

#[test]
fn period_adjustments_add_to_measures_and_the_bank() {
    let s = scenario()
        .bank_opening(30)
        .correction(engine::CorrectionOp::AdjustPeriod {
            employment: employment('A'),
            date: civil::date(2026, 3, 10),
            measure: Measure::TimeBankBalance,
            minutes: Minutes(60),
        })
        .correction(engine::CorrectionOp::AdjustPeriod {
            employment: employment('A'),
            date: civil::date(2026, 3, 10),
            measure: Measure::Night,
            minutes: Minutes(45),
        });
    let r = march_and_april(&s);
    assert_eq!(
        r.periods[0].measures.get(Measure::TimeBankBalance),
        Minutes(90)
    );
    assert_eq!(r.periods[0].measures.get(Measure::Night), Minutes(45));
    assert_eq!(r.periods[1].measures.get(Measure::Night), Minutes(0));
}
