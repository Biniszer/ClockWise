//! Group A: splitting attendance events between employments (D-005).
//! Common input: employment A plan 6–14, employment B plan 15–19.

use engine::{CorrectionOp, IssueKind};

use crate::scenario::{Scenario, employment, scenario};

fn common() -> Scenario {
    scenario()
        .with_b()
        .plan_for('A', 0, "06:00", "14:00")
        .plan_for('B', 0, "15:00", "19:00")
}

#[test]
fn t01_two_segments_each_in_its_plan() {
    let s = common().attendance_events(["IN 05:50", "OUT 14:20", "IN 14:55", "OUT 19:10"]);
    let r = s.run();

    let parts: Vec<_> = r
        .segments
        .iter()
        .map(|p| (p.start, p.end, p.employment, p.certain))
        .collect();
    assert_eq!(
        parts,
        [
            (s.at("05:50"), s.at("14:20"), Some(employment('A')), true),
            (s.at("14:55"), s.at("19:10"), Some(employment('B')), true),
        ]
    );
    assert!(!r.blocks_closing());
}

#[test]
fn t02_bridge_between_plans() {
    let s = common().attendance_events(["IN 05:50", "OUT 19:10"]);
    let r = s.run();

    let parts: Vec<_> = r
        .segments
        .iter()
        .map(|p| (p.start, p.end, p.employment, p.certain))
        .collect();
    assert_eq!(
        parts,
        [
            // Edges extend exactly one shift: certain (clarified 2026-10-29).
            (s.at("05:50"), s.at("14:00"), Some(employment('A')), true),
            // Bridge: a proposal (tie → employment started earlier), flagged.
            (s.at("14:00"), s.at("15:00"), Some(employment('A')), false),
            (s.at("15:00"), s.at("19:10"), Some(employment('B')), true),
        ]
    );
    assert_eq!(r.issues.len(), 1);
    assert_eq!(
        r.issues[0].kind,
        IssueKind::UncertainSegment {
            segment: r.segments[0].key
        }
    );
    assert!(r.blocks_closing());

    // The forced correction settles it.
    let fixed = s
        .clone()
        .correction(CorrectionOp::AssignSegment {
            segment: r.segments[0].key,
            employment: employment('B'),
        })
        .run();
    assert!(fixed.segments.iter().all(|p| p.certain));
    assert_eq!(fixed.segments[1].employment, Some(employment('B')));
    assert!(!fixed.blocks_closing());
}

#[test]
fn t03_segment_detached_from_plans() {
    // Plans Mon–Fri; Saturday without a plan.
    let mut s = scenario().with_b();
    for day in 0..5 {
        s = s
            .plan_for('A', day, "06:00", "14:00")
            .plan_for('B', day, "15:00", "19:00");
    }
    let s = s.attendance_events(["+5 IN 10:00", "+5 OUT 13:00"]);
    let r = s.run();

    assert_eq!(r.segments.len(), 1);
    // Nearest plan in time: Friday B 15–19 (15 h away) over Monday A (41 h away).
    assert_eq!(r.segments[0].employment, Some(employment('B')));
    assert!(!r.segments[0].certain);
    // Work date stays Saturday (clarified 2026-10-29).
    assert_eq!(r.segments[0].work_date, s.date(5));
    assert!(
        matches!(r.issues[..], [ref i] if matches!(i.kind, IssueKind::UncertainSegment { .. }))
    );
    assert!(r.blocks_closing());
}
