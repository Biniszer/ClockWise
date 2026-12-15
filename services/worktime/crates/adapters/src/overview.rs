use engine::{AbsenceSpan, DayType, Employment, InterruptionKind, Segment};
use jiff::Timestamp;
use jiff::civil::Date;
use serde::Serialize;
use utoipa::ToSchema;

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, ToSchema)]
#[serde(rename_all = "snake_case")]
pub enum TodayState {
    AtWork,
    OnBreak,
    Late,
    Absent,
    OnAbsence,
    OffPlan,
    OffDuty,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub struct Today {
    pub state: TodayState,
    #[schema(value_type = Option<String>, format = DateTime)]
    pub since: Option<Timestamp>,
}

pub fn today(employment: &Employment, segments: &[Segment], today: Date, now: Timestamp) -> Today {
    let tolerance = employment
        .policy
        .at(today)
        .map_or(jiff::SignedDuration::ZERO, |p| {
            jiff::SignedDuration::from_mins(p.lateness_tolerance.0)
        });
    let plan = employment.plans.iter().find(|p| p.date == today);
    let shift = plan
        .filter(|p| matches!(p.day_type, DayType::Work))
        .and_then(|p| p.shifts.iter().min_by_key(|s| s.start));
    let open = segments
        .iter()
        .find(|s| s.in_progress && s.employment.is_none_or(|e| e == employment.id));
    if let Some(segment) = open {
        if let Some(i) = segment.interruptions.iter().find(|i| i.in_progress) {
            return match i.kind {
                InterruptionKind::Break => Today {
                    state: TodayState::OnBreak,
                    since: Some(i.start),
                },
                InterruptionKind::PrivateExit => Today {
                    state: TodayState::OffDuty,
                    since: Some(i.start),
                },
                InterruptionKind::BusinessExit => Today {
                    state: TodayState::AtWork,
                    since: Some(segment.start),
                },
            };
        }
        let state = match shift {
            None => TodayState::OffPlan,
            Some(s) if segment.start > s.start + tolerance => TodayState::Late,
            Some(_) => TodayState::AtWork,
        };
        return Today {
            state,
            since: Some(segment.start),
        };
    }
    let absent = employment.absences.iter().any(|a| match a.span {
        AbsenceSpan::Days(r) => r.start <= today && today <= r.end,
        AbsenceSpan::Hours { start, end } => start <= now && now < end,
    });
    if absent {
        return Today {
            state: TodayState::OnAbsence,
            since: None,
        };
    }
    match shift {
        Some(s) if s.start + tolerance <= now && now < s.end => Today {
            state: TodayState::Absent,
            since: Some(s.start),
        },
        _ => Today {
            state: TodayState::OffDuty,
            since: None,
        },
    }
}
