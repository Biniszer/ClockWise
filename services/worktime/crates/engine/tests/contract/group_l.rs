use engine::{InterruptionKind, IssueKind, Measure};

use crate::scenario::{Scenario, scenario};

fn has(r: &engine::Calculation, matches: impl Fn(&IssueKind) -> bool) -> bool {
    r.issues.iter().any(|i| matches(&i.kind))
}

fn missing_out(r: &engine::Calculation) -> bool {
    has(r, |k| matches!(k, IssueKind::MissingOut { .. }))
}

#[test]
fn l01_open_segment_runs_until_now() {
    let s = scenario()
        .plan("08:00", "16:00")
        .attendance_events(["IN 08:00"])
        .now(0, "12:00");
    let r = s.run();

    assert_eq!(r.segments.len(), 1);
    let segment = &r.segments[0];
    assert_eq!((segment.start, segment.end), (s.at("08:00"), s.at("12:00")));
    assert!(segment.in_progress);
    assert!(segment.certain);
    assert!(r.issues.is_empty(), "{:?}", r.issues);
    let day = Scenario::day(&r, s.date(0));
    assert_eq!(day.get(Measure::Worked).0, 240);
    assert_eq!(day.get(Measure::EarlyLeave).0, 0);
}

#[test]
fn l02_without_plan() {
    let s = scenario().attendance_events(["IN 08:00"]).now(0, "12:00");
    let r = s.run();

    assert_eq!(r.segments.len(), 1);
    assert!(r.segments[0].in_progress);
    assert_eq!(r.segments[0].end, s.at("12:00"));
    assert!(!missing_out(&r));
}

#[test]
fn l03_open_break_runs_until_now() {
    let s = scenario()
        .plan("08:00", "16:00")
        .attendance_events(["IN 08:00", "BREAK_START 11:50"])
        .now(0, "12:00");
    let r = s.run();

    assert_eq!(r.segments.len(), 1);
    let segment = &r.segments[0];
    assert!(segment.in_progress);
    assert_eq!(segment.end, s.at("12:00"));
    let pause = &segment.interruptions[..];
    assert_eq!(pause.len(), 1);
    assert_eq!(pause[0].kind, InterruptionKind::Break);
    assert_eq!(
        (pause[0].start, pause[0].end),
        (s.at("11:50"), s.at("12:00"))
    );
    assert!(pause[0].in_progress);
    assert!(!has(&r, |k| matches!(k, IssueKind::OpenBreak { .. })));
}

#[test]
fn l04_open_private_exit_runs_until_now() {
    let s = scenario()
        .attendance_events(["IN 08:00", "PRIVATE_OUT 10:00"])
        .now(0, "10:30");
    let r = s.run();

    let pause = &r.segments[0].interruptions[..];
    assert_eq!(pause.len(), 1);
    assert_eq!(pause[0].kind, InterruptionKind::PrivateExit);
    assert!(pause[0].in_progress);
    assert_eq!(pause[0].end, s.at("10:30"));
    assert!(!has(&r, |k| matches!(
        k,
        IssueKind::ExitWithoutReturn { .. }
    )));
}

#[test]
fn l05_night_shift_in_progress_belongs_to_its_start_day() {
    let s = scenario()
        .plan("22:00", "06:00")
        .attendance_events(["IN 22:00"])
        .now(1, "02:00");
    let r = s.run();

    assert_eq!(r.segments.len(), 1);
    assert!(r.segments[0].in_progress);
    assert_eq!(r.segments[0].work_date, s.date(0));
    assert_eq!(r.segments[0].end, s.at_on(1, "02:00"));
}

#[test]
fn l06_older_than_a_day_is_missing_out() {
    let s = scenario()
        .plan("08:00", "16:00")
        .attendance_events(["IN 08:00"])
        .now(1, "09:00");
    let r = s.run();

    assert!(missing_out(&r));
    assert!(r.segments.iter().all(|s| !s.in_progress));
}

#[test]
fn l07_closed_segment_is_not_in_progress() {
    let s = scenario()
        .attendance_events(["IN 08:00", "OUT 12:00"])
        .now(0, "14:00");
    let r = s.run();

    assert_eq!(r.segments.len(), 1);
    assert!(!r.segments[0].in_progress);
    assert_eq!(r.segments[0].end, s.at("12:00"));
}

#[test]
fn l08_uncertain_in_stays_uncertain() {
    let s = scenario()
        .attendance_events(["IN 08:00"])
        .uncertain("IN 08:00")
        .now(0, "12:00");
    let r = s.run();

    assert!(r.segments[0].in_progress);
    assert!(!r.segments[0].certain);
    assert!(has(&r, |k| matches!(
        k,
        IssueKind::UncertainAttendanceEvent { .. }
    )));
}

#[test]
fn l09_every_part_of_a_split_segment_is_in_progress() {
    let s = scenario()
        .with_b()
        .plan_for('A', 0, "06:00", "14:00")
        .plan_for('B', 0, "15:00", "19:00")
        .attendance_events(["IN 05:50"])
        .now(0, "16:00");
    let r = s.run();

    assert_eq!(r.segments.len(), 3);
    assert!(r.segments.iter().all(|p| p.in_progress));
    assert_eq!(r.segments[2].end, s.at("16:00"));
    assert!(!missing_out(&r));
}
