use engine::{AttendanceEvent, AttendanceEventId, CorrectionOp, IssueKind, Measure};
use uuid::Uuid;

use crate::scenario::{Scenario, scenario};

fn uncertain_out() -> Scenario {
    scenario()
        .plan("08:00", "16:00")
        .attendance_events(["IN 08:00", "OUT 16:00"])
        .uncertain("OUT 16:00")
}

fn uncertain_issues(r: &engine::Calculation) -> Vec<(AttendanceEventId, bool)> {
    r.issues
        .iter()
        .filter_map(|i| match i.kind {
            IssueKind::UncertainAttendanceEvent { attendance_event } => {
                Some((attendance_event, i.blocks_closing))
            }
            _ => None,
        })
        .collect()
}

#[test]
fn n01_uncertain_out_marks_segment_and_blocks_closing() {
    let s = uncertain_out();
    let r = s.run();

    assert_eq!(r.segments.len(), 1);
    assert!(!r.segments[0].certain);
    assert_eq!(uncertain_issues(&r), [(s.id("OUT 16:00"), true)]);
    assert_eq!(r.issues[0].date, s.date(0));

    let certain = scenario()
        .plan("08:00", "16:00")
        .attendance_events(["IN 08:00", "OUT 16:00"])
        .run();
    assert_eq!(
        Scenario::day(&r, s.date(0)).get(Measure::PresenceGross),
        Scenario::day(&certain, s.date(0)).get(Measure::PresenceGross),
    );
}

#[test]
fn n02_confirmation_removes_uncertainty_and_keeps_key() {
    let s = uncertain_out();
    let before = s.run();
    let s = s
        .clone()
        .correction(CorrectionOp::ConfirmAttendanceEvent(s.id("OUT 16:00")));
    let r = s.run();

    assert_eq!(r.segments.len(), 1);
    assert!(r.segments[0].certain);
    assert_eq!(r.segments[0].key, before.segments[0].key);
    assert!(r.issues.is_empty());
}

#[test]
fn n03_replacement_is_certain() {
    let s = uncertain_out();
    let out = s.attendance_event("OUT 16:00");
    let s = s.clone().correction(CorrectionOp::ReplaceAttendanceEvent {
        cancel: out.id,
        add: AttendanceEvent {
            id: AttendanceEventId(Uuid::from_u128(500)),
            uncertain: false,
            ..out
        },
    });
    let r = s.run();

    assert_eq!(r.segments.len(), 1);
    assert!(r.segments[0].certain);
    assert!(r.issues.is_empty());
}

#[test]
fn n04_uncertain_break_start() {
    let s = scenario()
        .plan("08:00", "16:00")
        .attendance_events([
            "IN 08:00",
            "BREAK_START 12:00",
            "BREAK_END 12:15",
            "OUT 16:00",
        ])
        .uncertain("BREAK_START 12:00");
    let r = s.run();

    assert_eq!(r.segments.len(), 1);
    assert!(!r.segments[0].certain);
    assert_eq!(uncertain_issues(&r), [(s.id("BREAK_START 12:00"), true)]);
    assert_eq!(r.issues.len(), 1);
}

#[test]
fn unmatched_uncertain_event_reports_its_own_day() {
    let s = scenario()
        .attendance_events(["BREAK_END 12:15"])
        .uncertain("BREAK_END 12:15");
    let r = s.run();

    assert_eq!(uncertain_issues(&r), [(s.id("BREAK_END 12:15"), true)]);
    assert!(r.issues.iter().all(|i| i.date == s.date(0)));
}
