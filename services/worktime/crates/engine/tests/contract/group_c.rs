//! Group C: attendance events without a pair and corrections (D-023, D-031).
//! Common input: plan 6–14, duplicate merge threshold 2 min.

use engine::{AttendanceEventKind, CorrectionOp, InterruptionKind, IssueKind, SuggestionKey};

use crate::scenario::{Scenario, scenario};

fn common() -> Scenario {
    scenario().plan("06:00", "14:00")
}

#[test]
fn t10_missing_out() {
    let s = common().attendance_events(["IN 06:00"]);
    let r = s.run();

    assert_eq!(r.issues.len(), 1);
    let IssueKind::MissingOut {
        suggestion: Some(suggestion),
        ..
    } = r.issues[0].kind
    else {
        panic!("expected missing out with suggestion: {:?}", r.issues)
    };
    assert_eq!(
        (suggestion.kind, suggestion.at),
        (AttendanceEventKind::Out, s.at("14:00"))
    );
    // Counted live, flagged.
    assert_eq!(
        (r.segments[0].start, r.segments[0].end),
        (s.at("06:00"), s.at("14:00"))
    );
    assert!(!r.segments[0].certain);
    assert!(r.blocks_closing());
}

#[test]
fn t11_fact_beats_suggestion() {
    let s = common().attendance_events(["IN 06:00", "OUT 13:30"]);
    let r = s.run();

    assert_eq!(
        (r.segments[0].start, r.segments[0].end),
        (s.at("06:00"), s.at("13:30"))
    );
    assert!(r.segments[0].certain);
    assert!(r.issues.is_empty());
    assert!(!r.blocks_closing());
}

#[test]
fn t12_double_attendance_event_merged() {
    let s = common().attendance_events(["IN 06:00", "IN 06:01", "OUT 14:00"]);
    let r = s.run();

    assert_eq!(r.segments.len(), 1);
    assert_eq!(
        (r.segments[0].start, r.segments[0].end),
        (s.at("06:00"), s.at("14:00"))
    );
    assert!(r.segments[0].certain);
    assert!(r.issues.is_empty());
}

#[test]
fn t37_two_ins_above_threshold() {
    let s = common().attendance_events(["IN 06:00", "IN 06:40", "OUT 14:00"]);
    let r = s.run();

    assert_eq!(r.segments.len(), 1);
    assert_eq!(
        (r.segments[0].start, r.segments[0].end),
        (s.at("06:00"), s.at("14:00"))
    );
    assert!(!r.segments[0].certain);
    // Error without a timed suggestion; the fixes are "cancel the second In" or "add an Out".
    assert_eq!(r.issues.len(), 1);
    assert_eq!(
        r.issues[0].kind,
        IssueKind::ExtraIn {
            attendance_event: s.id("IN 06:40")
        }
    );
    assert!(r.blocks_closing());

    let fixed = s
        .clone()
        .correction(CorrectionOp::CancelAttendanceEvent(s.id("IN 06:40")))
        .run();
    assert!(fixed.segments[0].certain);
    assert!(fixed.issues.is_empty());
}

#[test]
fn t38_break_without_end() {
    let s =
        common()
            .break_limit(15)
            .attendance_events(["IN 06:00", "BREAK_START 10:00", "OUT 14:00"]);
    let r = s.run();

    assert_eq!(r.issues.len(), 1);
    let IssueKind::OpenBreak { suggestion, .. } = r.issues[0].kind else {
        panic!("expected open break: {:?}", r.issues)
    };
    assert_eq!(
        (suggestion.kind, suggestion.at),
        (AttendanceEventKind::BreakEnd, s.at("10:15"))
    );
    assert!(!r.segments[0].certain);
    assert!(r.blocks_closing());

    // A late break end from the kiosk makes the suggestion disappear.
    let late = s.attendance_events(["BREAK_END 10:25"]).run();
    assert!(late.issues.is_empty());
    assert!(late.segments[0].certain);
    let b = late.segments[0].interruptions[0];
    assert_eq!(
        (b.kind, b.start, b.end),
        (InterruptionKind::Break, base_at("10:00"), base_at("10:25"))
    );
}

fn base_at(time: &str) -> jiff::Timestamp {
    scenario().at(time)
}

#[test]
fn t39_private_exit_without_return() {
    let s = common().attendance_events(["IN 06:00", "PRIVATE_OUT 10:00", "OUT 14:00"]);
    let r = s.run();

    assert_eq!(r.issues.len(), 1);
    assert_eq!(
        r.issues[0].kind,
        IssueKind::ExitWithoutReturn {
            attendance_event: s.id("PRIVATE_OUT 10:00")
        }
    );
    assert!(!r.segments[0].certain);
    assert!(r.blocks_closing());
}

#[test]
fn t44_second_break_without_end() {
    // IN 06:00 added to the original input (user decision 2026-10-29).
    let s = common().break_limit(15).attendance_events([
        "IN 06:00",
        "BREAK_START 10:00",
        "BREAK_END 10:10",
        "BREAK_START 12:00",
        "OUT 12:03",
    ]);
    let r = s.run();

    assert_eq!(r.issues.len(), 1);
    let IssueKind::OpenBreak { suggestion, .. } = r.issues[0].kind else {
        panic!("expected open break: {:?}", r.issues)
    };
    // Remaining 5 min would end at 12:05; clipped to the Out.
    assert_eq!(
        (suggestion.kind, suggestion.at),
        (AttendanceEventKind::BreakEnd, s.at("12:03"))
    );
}

#[test]
fn t45_no_plan_on_work_date() {
    // Plan Tue 12–16; Wed (no plan) In 9:00 without Out.
    let s = scenario()
        .plan_on(1, "12:00", "16:00")
        .attendance_events(["+2 IN 09:00"]);
    let r = s.run();

    assert_eq!(r.issues.len(), 1);
    assert_eq!(
        r.issues[0].kind,
        IssueKind::MissingOut {
            attendance_event: s.id("+2 IN 09:00"),
            suggestion: None
        }
    );
    assert_eq!(r.issues[0].date, s.date(2));
    assert!(r.blocks_closing());
}

#[test]
fn t13_accept_suggestion() {
    let s = common().attendance_events(["IN 06:00"]);
    let key = SuggestionKey {
        anchor: s.id("IN 06:00"),
        missing: AttendanceEventKind::Out,
    };
    let r = s.correction(CorrectionOp::AcceptSuggestion(key)).run();

    assert_eq!(
        (r.segments[0].start, r.segments[0].end),
        (base_at("06:00"), base_at("14:00"))
    );
    assert!(r.segments[0].certain);
    assert!(!r.blocks_closing());
}

// Not contract tests: remaining rows of the D-031 table.

#[test]
fn two_outs_above_threshold() {
    let s = common().attendance_events(["IN 06:00", "OUT 10:00", "OUT 14:00"]);
    let r = s.run();

    assert_eq!(r.segments.len(), 1);
    assert_eq!(r.segments[0].end, s.at("14:00"));
    assert!(!r.segments[0].certain);
    assert_eq!(r.issues.len(), 1);
    assert_eq!(
        r.issues[0].kind,
        IssueKind::ExtraOut {
            attendance_event: s.id("OUT 10:00")
        }
    );
}

#[test]
fn break_end_without_start() {
    let s = common().attendance_events(["IN 06:00", "BREAK_END 10:00", "OUT 14:00"]);
    let r = s.run();

    assert_eq!(r.issues.len(), 1);
    assert_eq!(
        r.issues[0].kind,
        IssueKind::UnmatchedAttendanceEvent {
            attendance_event: s.id("BREAK_END 10:00")
        }
    );
    assert!(r.blocks_closing());
}

#[test]
fn pair_over_several_days() {
    let s = common().attendance_events(["IN 06:00", "+2 OUT 14:00"]);
    let r = s.run();

    assert_eq!(r.segments.len(), 1);
    assert!(!r.segments[0].certain);
    assert!(matches!(r.issues[..], [ref i] if matches!(i.kind, IssueKind::MultiDayPair { .. })));
}

#[test]
fn missing_out_on_night_shift_across_dst() {
    // Sat 28.03.2026 22:00 – Sun 6:00; clocks jump 2:00 → 3:00, so the shift lasts 7 h.
    let s = scenario()
        .on(jiff::civil::date(2026, 3, 28))
        .plan("22:00", "06:00")
        .attendance_events(["IN 22:00"]);
    let r = s.run();

    let IssueKind::MissingOut {
        suggestion: Some(suggestion),
        ..
    } = r.issues[0].kind
    else {
        panic!("expected missing out with suggestion: {:?}", r.issues)
    };
    assert_eq!(suggestion.at, s.at_on(1, "06:00"));
    assert_eq!(suggestion.at.duration_since(s.at("22:00")).as_hours(), 7);
    // The segment belongs to the day the shift starts on (D-031).
    assert_eq!(r.segments[0].work_date, s.date(0));
}
