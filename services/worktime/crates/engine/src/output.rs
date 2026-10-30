use std::collections::BTreeMap;

use jiff::Timestamp;
use jiff::civil;

use crate::model::{
    AbsenceId, AttendanceEventId, AttendanceEventKind, DateRange, EmploymentId, Minutes,
    SegmentKey, SuggestionKey,
};

#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct Calculation {
    pub segments: Vec<Segment>,
    pub days: Vec<DayResult>,
    pub periods: Vec<PeriodResult>,
    pub issues: Vec<Issue>,
}

impl Calculation {
    pub fn blocks_closing(&self) -> bool {
        self.issues.iter().any(|i| i.blocks_closing)
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Segment {
    pub key: SegmentKey,
    pub employment: Option<EmploymentId>,
    pub work_date: civil::Date,
    pub start: Timestamp,
    pub end: Timestamp,
    pub certain: bool,
    pub interruptions: Vec<Interruption>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Interruption {
    pub kind: InterruptionKind,
    pub start: Timestamp,
    pub end: Timestamp,
    pub certain: bool,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum InterruptionKind {
    Break,
    PrivateExit,
    BusinessExit,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct AttendanceEventSuggestion {
    pub key: SuggestionKey,
    pub kind: AttendanceEventKind,
    pub at: Timestamp,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct DayResult {
    pub employment: EmploymentId,
    pub date: civil::Date,
    pub measures: Measures,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct PeriodResult {
    pub employment: EmploymentId,
    pub period: DateRange,
    pub partial: bool,
    pub measures: Measures,
}

#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct Measures(pub BTreeMap<Measure, Minutes>);

impl Measures {
    pub fn get(&self, measure: Measure) -> Minutes {
        self.0.get(&measure).copied().unwrap_or_default()
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub enum Measure {
    PresenceGross,
    PrivateExits,
    BusinessExits,
    PresenceNet,
    Worked,
    DayNorm,
    PeriodNorm,
    OffPlanUnapproved,
    OvertimeDailyLower,
    OvertimeDailyHigher,
    OvertimeWeeklyAvg,
    MakeUp,
    AdditionalHours,
    Night,
    SundayHolidayWork,
    DayOffWork,
    CompensatoryDaysDue,
    Lateness,
    EarlyLeave,
    PaidBreaks,
    BreakOverrun,
    InterruptedGap,
    Absence(AbsenceKind),
    TimeBankBalance,
    PresenceDays,
    DailyRestViolation,
    WeeklyRestViolation,
    RemoteDays,
}

impl Measure {
    pub fn code(self) -> &'static str {
        match self {
            Self::PresenceGross => "presence_gross",
            Self::PrivateExits => "private_exits",
            Self::BusinessExits => "business_exits",
            Self::PresenceNet => "presence_net",
            Self::Worked => "worked",
            Self::DayNorm => "day_norm",
            Self::PeriodNorm => "period_norm",
            Self::OffPlanUnapproved => "off_plan_unapproved",
            Self::OvertimeDailyLower => "overtime_daily_lower",
            Self::OvertimeDailyHigher => "overtime_daily_higher",
            Self::OvertimeWeeklyAvg => "overtime_weekly_avg",
            Self::MakeUp => "make_up",
            Self::AdditionalHours => "additional_hours",
            Self::Night => "night",
            Self::SundayHolidayWork => "sunday_holiday_work",
            Self::DayOffWork => "day_off_work",
            Self::CompensatoryDaysDue => "compensatory_days_due",
            Self::Lateness => "lateness",
            Self::EarlyLeave => "early_leave",
            Self::PaidBreaks => "paid_breaks",
            Self::BreakOverrun => "break_overrun",
            Self::InterruptedGap => "interrupted_gap",
            Self::Absence(kind) => kind.measure_code(),
            Self::TimeBankBalance => "time_bank_balance",
            Self::PresenceDays => "presence_days",
            Self::DailyRestViolation => "daily_rest_violation",
            Self::WeeklyRestViolation => "weekly_rest_violation",
            Self::RemoteDays => "remote_days",
        }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub enum AbsenceKind {
    AnnualLeave,
    PaidAbsence,
    Sick,
    UnpaidAbsence,
    Unexcused,
    TimeOffOvertime1To1,
    TimeOffOvertime1To1_5,
    DayOffCompensation,
    WorkEquivalent,
}

impl AbsenceKind {
    fn measure_code(self) -> &'static str {
        match self {
            Self::AnnualLeave => "absence.annual_leave",
            Self::PaidAbsence => "absence.paid_absence",
            Self::Sick => "absence.sick",
            Self::UnpaidAbsence => "absence.unpaid_absence",
            Self::Unexcused => "absence.unexcused",
            Self::TimeOffOvertime1To1 => "absence.time_off_overtime_1_1",
            Self::TimeOffOvertime1To1_5 => "absence.time_off_overtime_1_5",
            Self::DayOffCompensation => "absence.day_off_compensation",
            Self::WorkEquivalent => "absence.work_equivalent",
        }
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Issue {
    pub kind: IssueKind,
    pub date: civil::Date,
    pub employment: Option<EmploymentId>,
    pub blocks_closing: bool,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum IssueKind {
    ExtraIn {
        attendance_event: AttendanceEventId,
    },
    ExtraOut {
        attendance_event: AttendanceEventId,
    },
    MissingOut {
        attendance_event: AttendanceEventId,
        suggestion: Option<AttendanceEventSuggestion>,
    },
    MissingIn {
        attendance_event: AttendanceEventId,
        suggestion: Option<AttendanceEventSuggestion>,
    },
    OpenBreak {
        attendance_event: AttendanceEventId,
        suggestion: AttendanceEventSuggestion,
    },
    UnmatchedAttendanceEvent {
        attendance_event: AttendanceEventId,
    },
    ExitWithoutReturn {
        attendance_event: AttendanceEventId,
    },
    MultiDayPair {
        segment: SegmentKey,
    },
    UncertainSegment {
        segment: SegmentKey,
    },
    AbsenceOverlap {
        segment: SegmentKey,
        absence: AbsenceId,
    },
    NoPresenceOrAbsence,
    DstWorkingDay {
        working_day_start: Timestamp,
    },
    NoPolicy,
    OverlappingPlans,
    TimeZoneConflict,
}
