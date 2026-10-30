//! Properties of step 1 (brief 06).

use engine::{
    AttendanceEvent, AttendanceEventId, AttendanceEventKind, Correction, CorrectionId,
    CorrectionOp, Measure,
};
use proptest::prelude::*;
use uuid::Uuid;

use crate::scenario::{Scenario, scenario};

const KINDS: [AttendanceEventKind; 8] = [
    AttendanceEventKind::In,
    AttendanceEventKind::Out,
    AttendanceEventKind::PrivateOut,
    AttendanceEventKind::PrivateReturn,
    AttendanceEventKind::BusinessOut,
    AttendanceEventKind::BusinessReturn,
    AttendanceEventKind::BreakStart,
    AttendanceEventKind::BreakEnd,
];

/// Up to 12 attendance events a day (core §5) over two days, any kinds.
fn attendance_events() -> impl Strategy<Value = Vec<AttendanceEvent>> {
    prop::collection::vec((0i64..2 * 24 * 60, 0usize..KINDS.len()), 0..24).prop_map(|raw| {
        let s = scenario();
        raw.into_iter()
            .enumerate()
            .map(|(i, (minute, kind))| AttendanceEvent {
                id: AttendanceEventId(Uuid::from_u128(i as u128 + 1)),
                at: s.at("00:00") + jiff::SignedDuration::from_mins(minute),
                kind: KINDS[kind],
                uncertain: false,
                remote: false,
            })
            .collect()
    })
}

fn with_plan() -> Scenario {
    scenario()
        .plan("06:00", "14:00")
        .plan_on(1, "06:00", "14:00")
}

proptest! {
    #[test]
    fn input_order_does_not_matter(attendance_events in attendance_events(), seed in any::<u64>()) {
        let s = with_plan();
        let mut input = s.input();
        input.attendance_events = attendance_events.clone();
        let expected = s.run_input(&input);

        let mut shuffled = attendance_events;
        let len = shuffled.len().max(1);
        shuffled.rotate_left((seed as usize) % len);
        shuffled.reverse();
        input.attendance_events = shuffled;
        prop_assert_eq!(s.run_input(&input), expected);
    }

    #[test]
    fn cancelling_an_added_attendance_event_restores_the_result(
        attendance_events in attendance_events(),
        minute in 0i64..2 * 24 * 60,
        kind in 0usize..KINDS.len(),
    ) {
        let s = with_plan();
        let mut input = s.input();
        input.attendance_events = attendance_events;
        let before = s.run_input(&input);

        let added = AttendanceEvent {
            id: AttendanceEventId(Uuid::from_u128(10_000)),
            at: scenario().at("00:00") + jiff::SignedDuration::from_mins(minute),
            kind: KINDS[kind],
            uncertain: false,
            remote: false,
        };
        input.corrections = vec![
            Correction { id: CorrectionId(Uuid::from_u128(20_000)), op: CorrectionOp::AddAttendanceEvent(added) },
            Correction { id: CorrectionId(Uuid::from_u128(20_001)), op: CorrectionOp::CancelAttendanceEvent(added.id) },
        ];
        prop_assert_eq!(s.run_input(&input), before);
    }
}

fn two_employments() -> Scenario {
    let mut s = scenario().with_b();
    for day in 0..2 {
        s = s
            .plan_for('A', day, "06:00", "14:00")
            .plan_for('B', day, "15:00", "19:00");
    }
    s
}

proptest! {
    /// Parts of one segment tile it exactly: no minute lost or gained by the split.
    #[test]
    fn split_preserves_minutes(attendance_events in attendance_events()) {
        let s = two_employments();
        let mut input = s.input();
        input.attendance_events = attendance_events;
        let r = s.run_input(&input);

        let mut by_key: std::collections::BTreeMap<_, Vec<_>> = std::collections::BTreeMap::new();
        for p in &r.segments {
            by_key.entry(p.key).or_default().push((p.start, p.end));
        }
        for parts in by_key.values() {
            for pair in parts.windows(2) {
                prop_assert_eq!(pair[0].1, pair[1].0);
            }
        }
    }

    /// No minute belongs to two parts (and so to two employments).
    #[test]
    fn no_minute_in_two_employments(attendance_events in attendance_events()) {
        let s = two_employments();
        let mut input = s.input();
        input.attendance_events = attendance_events;
        let r = s.run_input(&input);

        let mut spans: Vec<_> = r.segments.iter().map(|p| (p.start, p.end)).collect();
        spans.sort();
        for pair in spans.windows(2) {
            prop_assert!(pair[0].1 <= pair[1].0, "overlap: {:?}", pair);
        }
    }

    /// Recalculating with the proposals confirmed keeps every part where it was, now certain.
    #[test]
    fn confirming_proposals_is_idempotent(attendance_events in attendance_events()) {
        let s = two_employments();
        let mut input = s.input();
        input.attendance_events = attendance_events;
        let first = s.run_input(&input);

        for (i, issue) in first.issues.iter().enumerate() {
            if let engine::IssueKind::UncertainSegment { segment } = issue.kind {
                let employment = issue.employment.expect("a proposal names an employment");
                input.corrections.push(Correction {
                    id: CorrectionId(Uuid::from_u128(30_000 + i as u128)),
                    op: CorrectionOp::AssignSegment { segment, employment },
                });
            }
        }
        let second = s.run_input(&input);

        // Which employment owns which minutes; part boundaries may merge once a proposal is certain.
        let placement = |r: &engine::Calculation| {
            let mut spans: Vec<(jiff::Timestamp, jiff::Timestamp, Option<engine::EmploymentId>)> = Vec::new();
            for p in &r.segments {
                match spans.last_mut() {
                    Some(last) if last.1 == p.start && last.2 == p.employment => last.1 = p.end,
                    _ => spans.push((p.start, p.end, p.employment)),
                }
            }
            spans
        };
        prop_assert_eq!(placement(&second), placement(&first));
        let still_uncertain = second
            .issues
            .iter()
            .any(|i| matches!(i.kind, engine::IssueKind::UncertainSegment { .. }));
        prop_assert!(!still_uncertain);
    }
}

/// Up to three absences of any behaviour within the two planned days.
fn absences() -> impl Strategy<Value = Vec<(usize, i64, i64)>> {
    prop::collection::vec((0usize..6, 0i64..2 * 24 * 60, 30i64..600), 0..4)
}

fn with_absences(s: Scenario, raw: &[(usize, i64, i64)]) -> Scenario {
    let behaviours = [
        engine::AbsenceBehaviour::AnnualLeave,
        engine::AbsenceBehaviour::Sick,
        engine::AbsenceBehaviour::PaidAbsence,
        engine::AbsenceBehaviour::Unexcused,
        engine::AbsenceBehaviour::TimeOffOvertime1To1,
        engine::AbsenceBehaviour::WorkEquivalent,
    ];
    raw.iter().fold(s, |s, &(b, start, len)| {
        let at = |m: i64| {
            let day = m / (24 * 60);
            let rest = m % (24 * 60);
            (day, format!("{:02}:{:02}", rest / 60, rest % 60))
        };
        let (d1, t1) = at(start);
        let (d2, t2) = at((start + len).min(2 * 24 * 60 - 1));
        s.absence_hours(behaviours[b], d1, &t1, d2, &t2)
    })
}

proptest! {
    /// Worked ≤ gross presence on every day (no absences: a work equivalent adds time without presence).
    #[test]
    fn worked_within_presence(attendance_events in attendance_events()) {
        let s = with_plan();
        let mut input = s.input();
        input.attendance_events = attendance_events;
        let r = s.run_input(&input);
        for d in &r.days {
            prop_assert!(d.measures.get(Measure::Worked) <= d.measures.get(Measure::PresenceGross), "{:?}", d);
        }
    }

    /// Daily overtime never exceeds worked time over a period.
    #[test]
    fn overtime_within_worked(attendance_events in attendance_events(), raw in absences()) {
        let s = with_absences(with_plan(), &raw);
        let mut input = s.input();
        input.attendance_events = attendance_events;
        let r = s.run_input(&input);
        for p in &r.periods {
            let overtime = p.measures.get(Measure::OvertimeDailyLower) + p.measures.get(Measure::OvertimeDailyHigher);
            prop_assert!(overtime <= p.measures.get(Measure::Worked), "{:?}", p);
        }
    }

    /// Absences in any order give the same result.
    #[test]
    fn absence_order_does_not_matter(attendance_events in attendance_events(), raw in absences()) {
        let s = with_absences(with_plan(), &raw);
        let mut input = s.input();
        input.attendance_events = attendance_events;
        let expected = s.run_input(&input);
        input.employments[0].absences.reverse();
        prop_assert_eq!(s.run_input(&input), expected);
    }
}
