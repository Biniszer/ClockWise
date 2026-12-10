#![allow(clippy::unwrap_used, reason = "integration test")]

use adapters::overview::{TodayState, today};
use engine::{
    Absence, AbsenceBehaviour, AbsenceId, AbsenceSpan, AttendanceEventId, DateRange, DayPlan,
    DayType, Employment, Interruption, InterruptionKind, Segment, SegmentKey, Shift,
};
use jiff::Timestamp;
use jiff::civil::{Date, date};
use jiff::tz::TimeZone;
use uuid::Uuid;

const DAY: Date = date(2026, 3, 2);

fn at(hour: i8, minute: i8) -> Timestamp {
    DAY.at(hour, minute, 0, 0)
        .to_zoned_datetime(TimeZone::UTC)
        .unwrap()
        .timestamp()
}

fn employment(shift: bool) -> Employment {
    let mut e = synth::generate(synth::DEFAULT_SEED, 0, 2026)
        .employments
        .remove(0);
    let mut policy = e.policy.0[0].clone();
    policy.from = date(2000, 1, 1);
    policy.until = None;
    policy.value.lateness_tolerance = engine::Minutes(5);
    e.policy.0 = vec![policy];
    e.absences.clear();
    e.plans = if shift {
        vec![DayPlan {
            date: DAY,
            day_type: DayType::Work,
            shifts: vec![Shift {
                start: at(6, 0),
                end: at(14, 0),
                break_minutes: None,
            }],
        }]
    } else {
        Vec::new()
    };
    e
}

fn segment(e: &Employment, start: Timestamp, interruption: Option<InterruptionKind>) -> Segment {
    Segment {
        key: SegmentKey(AttendanceEventId(Uuid::nil())),
        employment: Some(e.id),
        work_date: DAY,
        start,
        end: at(12, 0),
        certain: true,
        interruptions: interruption
            .map(|kind| Interruption {
                kind,
                start: at(10, 0),
                end: at(12, 0),
                certain: true,
                in_progress: true,
            })
            .into_iter()
            .collect(),
        in_progress: true,
    }
}

#[test]
fn today_states() {
    let planned = employment(true);
    let cases = [
        (
            today(
                &planned,
                &[segment(&planned, at(6, 4), None)],
                DAY,
                at(9, 0),
            )
            .state,
            TodayState::AtWork,
        ),
        (
            today(
                &planned,
                &[segment(&planned, at(6, 6), None)],
                DAY,
                at(9, 0),
            )
            .state,
            TodayState::Late,
        ),
        (
            today(
                &planned,
                &[segment(&planned, at(6, 0), Some(InterruptionKind::Break))],
                DAY,
                at(10, 30),
            )
            .state,
            TodayState::OnBreak,
        ),
        (
            today(&planned, &[], DAY, at(6, 4)).state,
            TodayState::OffDuty,
        ),
        (
            today(&planned, &[], DAY, at(6, 6)).state,
            TodayState::Absent,
        ),
        (
            today(&planned, &[], DAY, at(15, 0)).state,
            TodayState::OffDuty,
        ),
    ];
    for (i, (got, want)) in cases.into_iter().enumerate() {
        assert_eq!(got, want, "case {i}");
    }
    let unplanned = employment(false);
    assert_eq!(
        today(
            &unplanned,
            &[segment(&unplanned, at(6, 0), None)],
            DAY,
            at(9, 0)
        )
        .state,
        TodayState::OffPlan
    );
    let mut away = employment(true);
    away.absences.push(Absence {
        id: AbsenceId(Uuid::nil()),
        behaviour: AbsenceBehaviour::Sick,
        span: AbsenceSpan::Days(DateRange {
            start: DAY,
            end: DAY,
        }),
    });
    assert_eq!(
        today(&away, &[], DAY, at(9, 0)).state,
        TodayState::OnAbsence
    );
    let late = today(
        &planned,
        &[segment(&planned, at(6, 6), None)],
        DAY,
        at(9, 0),
    );
    assert_eq!(late.since, Some(at(6, 6)));
}
