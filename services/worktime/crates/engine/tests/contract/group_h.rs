//! Group H: policy content (D-029, D-031, D-036).
//! Common input: basic system, plan 6–14, off-plan threshold 15 min, lateness tolerance 5 min, paid break
//! 15 min, unpaid 0. Where a case lists only the attendance events in the middle of the day, In/Out follow the plan.

use engine::{AbsenceBehaviour, IssueKind, Measure, Minutes, OffPlanCategory, WorkingTimeSystem};

use crate::scenario::{Scenario, scenario};

fn common() -> Scenario {
    scenario().plan("06:00", "14:00")
}

fn m(s: &Scenario, measure: Measure) -> Minutes {
    Scenario::day(&s.run(), s.date(0)).get(measure)
}

fn h(hours: i64, minutes: i64) -> Minutes {
    Minutes(hours * 60 + minutes)
}

#[test]
fn t30_off_plan_time() {
    let s = common().attendance_events(["IN 05:40", "OUT 14:25"]);
    assert_eq!(m(&s, Measure::OffPlanUnapproved), h(0, 45));
    assert_eq!(m(&s, Measure::Worked), h(8, 0));

    let approved = s.approve("14:00", "14:25", OffPlanCategory::Overtime);
    assert_eq!(m(&approved, Measure::OvertimeDailyLower), h(0, 25));
    assert_eq!(m(&approved, Measure::OffPlanUnapproved), h(0, 20));
}

#[test]
fn t31_below_threshold() {
    let s = common().attendance_events(["IN 05:50", "OUT 14:10"]);
    assert_eq!(m(&s, Measure::OffPlanUnapproved), Minutes::ZERO);
    assert_eq!(m(&s, Measure::Worked), h(8, 0));
}

#[test]
fn t32_lateness() {
    let within = common().attendance_events(["IN 06:04", "OUT 14:00"]);
    assert_eq!(m(&within, Measure::Lateness), Minutes::ZERO);
    // Counted from the actual start, not from the tolerance.
    let late = common().attendance_events(["IN 06:07", "OUT 14:00"]);
    assert_eq!(m(&late, Measure::Lateness), h(0, 7));
}

#[test]
fn t33_making_up() {
    let s = common()
        .attendance_events([
            "IN 06:00",
            "PRIVATE_OUT 10:00",
            "PRIVATE_RETURN 11:00",
            "OUT 15:00",
        ])
        .approve("14:00", "15:00", OffPlanCategory::MakeUp);
    assert_eq!(m(&s, Measure::Worked), h(8, 0));
    assert_eq!(m(&s, Measure::MakeUp), h(1, 0));
    assert_eq!(
        m(&s, Measure::OvertimeDailyLower) + m(&s, Measure::OvertimeDailyHigher),
        Minutes::ZERO
    );
}

#[test]
fn t34_break_overrun() {
    let s = common()
        .policy(|p| p.unpaid_break = Minutes(30))
        .attendance_events([
            "IN 06:00",
            "BREAK_START 10:00",
            "BREAK_END 11:10",
            "OUT 14:00",
        ]);
    // 45 min within the limit (15 paid + 30 unpaid), 25 min over it; all but the paid part deducted.
    assert_eq!(m(&s, Measure::PaidBreaks), h(0, 15));
    assert_eq!(m(&s, Measure::BreakOverrun), h(0, 25));
    assert_eq!(m(&s, Measure::Worked), h(8, 0) - h(0, 30) - h(0, 25));
}

#[test]
fn t35_absence_and_attendance_events() {
    let r = common()
        .absence_days(AbsenceBehaviour::AnnualLeave, 0, 0)
        .attendance_events(["IN 06:00", "OUT 14:00"])
        .run();
    assert!(
        r.issues
            .iter()
            .any(|i| matches!(i.kind, IssueKind::AbsenceOverlap { .. }))
    );
    assert!(r.blocks_closing());
}

#[test]
fn t55_hourly_absence() {
    let base = scenario().plan("08:00", "16:00").absence_hours(
        AbsenceBehaviour::PaidAbsence,
        0,
        "12:00",
        0,
        "16:00",
    );
    let s = base.clone().attendance_events(["IN 08:00", "OUT 12:00"]);
    let r = s.run();
    let day = Scenario::day(&r, s.date(0));
    assert_eq!(day.get(Measure::Worked), h(4, 0));
    assert_eq!(
        day.get(Measure::Absence(engine::AbsenceKind::PaidAbsence)),
        h(4, 0)
    );
    assert!(r.issues.is_empty(), "{:?}", r.issues);

    let overlap = base.attendance_events(["IN 08:00", "OUT 14:00"]).run();
    assert!(
        overlap
            .issues
            .iter()
            .any(|i| matches!(i.kind, IssueKind::AbsenceOverlap { .. }))
    );
    assert!(overlap.blocks_closing());
}

#[test]
fn t56_business_trip_from_noon() {
    let s = scenario()
        .plan_on(0, "08:00", "16:00")
        .plan_on(1, "08:00", "16:00")
        .plan_on(2, "08:00", "16:00")
        .absence_hours(AbsenceBehaviour::WorkEquivalent, 0, "12:00", 2, "16:00")
        .attendance_events(["IN 08:00", "BUSINESS_OUT 12:00"]);
    let r = s.run();

    // Day 1: 4 h from attendance events + 4 h of the trip; days 2–3: hours from the plan.
    for day in 0..3 {
        assert_eq!(
            Scenario::day(&r, s.date(day)).get(Measure::Worked),
            h(8, 0),
            "day {day}"
        );
    }
    assert!(r.issues.is_empty(), "{:?}", r.issues);
}

#[test]
fn t57_suggestion_ends_at_absence() {
    let r = scenario()
        .plan("08:00", "16:00")
        .absence_hours(AbsenceBehaviour::PaidAbsence, 0, "12:00", 0, "16:00")
        .attendance_events(["IN 08:00"]);
    let at = r.at("12:00");
    let r = r.run();
    assert!(r.issues.iter().any(
        |i| matches!(i.kind, IssueKind::MissingOut { suggestion: Some(s), .. } if s.at == at)
    ));
}

#[test]
fn t40_plan_outside_entry_hours() {
    // Half time, plan 12–16 every day; Mon as planned, Tue In 7:00, Out 16:00.
    let s = scenario()
        .fte(1, 2)
        .plan_on(0, "12:00", "16:00")
        .plan_on(1, "12:00", "16:00")
        .plan_on(2, "12:00", "16:00")
        .attendance_events(["IN 12:00", "OUT 16:00", "+1 IN 07:00", "+1 OUT 16:00"]);
    let r = s.run();
    let tue = Scenario::day(&r, s.date(1));
    assert_eq!(
        r.segments
            .iter()
            .filter(|p| p.work_date == s.date(1))
            .count(),
        1
    );
    assert_eq!(tue.get(Measure::OffPlanUnapproved), h(5, 0));

    // Approved, the 5 h count in Monday's working day (12:00 → 12:00): 9 h = 4 h additional (to 8 h) + 1 h
    // overtime.
    let approved = s
        .correction(engine::CorrectionOp::ApproveOffPlan {
            employment: crate::scenario::employment('A'),
            start: r_at(1, "07:00"),
            end: r_at(1, "12:00"),
            category: OffPlanCategory::Overtime,
        })
        .run();
    let mon = Scenario::day(&approved, scenario().date(0));
    assert_eq!(mon.get(Measure::AdditionalHours), h(4, 0));
    assert_eq!(
        mon.get(Measure::OvertimeDailyLower) + mon.get(Measure::OvertimeDailyHigher),
        h(1, 0)
    );
}

fn r_at(day: i64, time: &str) -> jiff::Timestamp {
    scenario().at_on(day, time)
}

#[test]
fn t41_private_exit_counted() {
    let attendance_events = [
        "IN 06:00",
        "PRIVATE_OUT 10:00",
        "PRIVATE_RETURN 11:00",
        "OUT 14:00",
    ];
    let counted = common()
        .policy(|p| p.private_exit_counted = true)
        .attendance_events(attendance_events);
    assert_eq!(m(&counted, Measure::Worked), h(8, 0));
    assert_eq!(m(&counted, Measure::PrivateExits), h(1, 0));
    assert_eq!(m(&counted, Measure::MakeUp), Minutes::ZERO);

    let deducted = common().attendance_events(attendance_events);
    assert_eq!(m(&deducted, Measure::Worked), h(7, 0));
}

fn equivalent() -> Scenario {
    scenario()
        .policy(|p| {
            p.system = WorkingTimeSystem::Equivalent {
                max_daily: Minutes(12 * 60),
            }
        })
        .plan("07:00", "19:00")
}

#[test]
fn t58_equivalent_in_plan() {
    let s = equivalent().attendance_events(["IN 07:00", "OUT 19:00"]);
    assert_eq!(m(&s, Measure::Worked), h(12, 0));
    assert_eq!(m(&s, Measure::DayNorm), h(12, 0));
    assert_eq!(
        m(&s, Measure::OvertimeDailyLower) + m(&s, Measure::OvertimeDailyHigher),
        Minutes::ZERO
    );
}

#[test]
fn t59_equivalent_over_plan() {
    let s = equivalent().attendance_events(["IN 07:00", "OUT 20:00"]);
    assert_eq!(m(&s, Measure::OffPlanUnapproved), h(1, 0));
    assert_eq!(m(&s, Measure::Worked), h(12, 0));

    let approved = s.approve("19:00", "20:00", OffPlanCategory::Overtime);
    assert_eq!(m(&approved, Measure::OvertimeDailyLower), h(1, 0));
}

fn interrupted() -> Scenario {
    scenario()
        .policy(|p| p.system = WorkingTimeSystem::Interrupted)
        .plan_shifts(0, [("06:00", "10:00"), ("14:00", "18:00")])
}

#[test]
fn t60_interrupted_in_plan() {
    let s = interrupted().attendance_events(["IN 06:00", "OUT 10:00", "IN 14:00", "OUT 18:00"]);
    assert_eq!(m(&s, Measure::Worked), h(8, 0));
    assert_eq!(m(&s, Measure::InterruptedGap), h(4, 0));
    assert_eq!(
        m(&s, Measure::OvertimeDailyLower) + m(&s, Measure::OvertimeDailyHigher),
        Minutes::ZERO
    );
    assert!(s.run().issues.is_empty());
}

#[test]
fn t61_interrupted_early_return() {
    let s = interrupted().attendance_events(["IN 06:00", "OUT 10:00", "IN 13:30", "OUT 18:00"]);
    assert_eq!(m(&s, Measure::OffPlanUnapproved), h(0, 30));
    assert_eq!(m(&s, Measure::InterruptedGap), h(3, 30));
    assert_eq!(m(&s, Measure::Worked), h(8, 0));
}

#[test]
fn t62_interrupted_longer_first_part() {
    let s = interrupted().attendance_events(["IN 06:00", "OUT 11:00", "IN 14:00", "OUT 18:00"]);
    assert_eq!(m(&s, Measure::OffPlanUnapproved), h(1, 0));
    assert_eq!(m(&s, Measure::InterruptedGap), h(3, 0));
    assert_eq!(m(&s, Measure::Worked), h(8, 0));

    let approved = s.approve("10:00", "11:00", OffPlanCategory::Overtime);
    assert_eq!(m(&approved, Measure::Worked), h(9, 0));
    assert_eq!(m(&approved, Measure::OvertimeDailyLower), h(1, 0));
}

#[test]
fn t63_interrupted_shift() {
    let attendance_events = ["IN 06:00", "OUT 11:00", "IN 15:00", "OUT 18:00"];
    let s = interrupted().attendance_events(attendance_events);
    assert_eq!(m(&s, Measure::OffPlanUnapproved), h(1, 0));
    assert_eq!(m(&s, Measure::Lateness), h(1, 0));
    assert_eq!(m(&s, Measure::InterruptedGap), h(3, 0));
    assert_eq!(m(&s, Measure::Worked), h(7, 0));

    // The engine does not balance by itself; the plan of the day changes.
    let replanned = scenario()
        .policy(|p| p.system = WorkingTimeSystem::Interrupted)
        .plan_shifts(0, [("06:00", "11:00"), ("15:00", "18:00")])
        .attendance_events(attendance_events);
    assert_eq!(m(&replanned, Measure::Worked), h(8, 0));
    assert_eq!(m(&replanned, Measure::InterruptedGap), h(4, 0));
    assert_eq!(m(&replanned, Measure::OffPlanUnapproved), Minutes::ZERO);
    assert_eq!(m(&replanned, Measure::Lateness), Minutes::ZERO);
}

#[test]
fn t64_task_system() {
    // Plan Mon–Thu; Mon 9:00–17:30, Tue In 8:00 without Out, Wed annual leave, Thu nothing, Sat no plan.
    let mut s = scenario().policy(|p| p.system = WorkingTimeSystem::Task);
    for day in 0..4 {
        s = s.plan_on(day, "08:00", "16:00");
    }
    let s = s
        .absence_days(AbsenceBehaviour::AnnualLeave, 2, 2)
        .attendance_events(["IN 09:00", "OUT 17:30", "+1 IN 08:00"]);
    let r = s.run();

    let period = &r.periods[0].measures;
    assert_eq!(period.get(Measure::PresenceDays), Minutes(2));
    let leave_days = (0..7)
        .filter(|&d| {
            Scenario::day(&r, s.date(d)).get(Measure::Absence(engine::AbsenceKind::AnnualLeave))
                > Minutes::ZERO
        })
        .count();
    assert_eq!(leave_days, 1);
    // No hours, overtime, segments or suggestions.
    assert!(r.segments.is_empty());
    assert_eq!(period.get(Measure::Worked), Minutes::ZERO);
    assert_eq!(
        period.get(Measure::OvertimeDailyLower) + period.get(Measure::OvertimeDailyHigher),
        Minutes::ZERO
    );
    assert!(
        !r.issues
            .iter()
            .any(|i| matches!(i.kind, IssueKind::MissingOut { .. }))
    );
    // Thursday: no presence and no absence; Saturday: nothing.
    let errors: Vec<_> = r.issues.iter().map(|i| (i.kind.clone(), i.date)).collect();
    assert_eq!(errors, [(IssueKind::NoPresenceOrAbsence, s.date(3))]);
    assert!(r.blocks_closing());
}
