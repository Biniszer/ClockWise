//! Engine output: segments, measures per day and period, and issues.

use std::collections::BTreeMap;

use jiff::Timestamp;
use jiff::civil;

use crate::model::{
    AbsenceId, AttendanceEventId, AttendanceEventKind, DateRange, EmploymentId, Minutes,
    SegmentKey, SuggestionKey,
};

/// Result of [`crate::calculate`] for one person and a range of work dates.
#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct Calculation {
    /// Work segments after corrections, ordered by start.
    pub segments: Vec<Segment>,
    /// Measures per employment × work date.
    pub days: Vec<DayResult>,
    /// Measures per employment × settlement period intersecting the range.
    pub periods: Vec<PeriodResult>,
    /// Record errors, suggestions and warnings.
    pub issues: Vec<Issue>,
}

impl Calculation {
    /// Whether anything blocks closing.
    pub fn blocks_closing(&self) -> bool {
        self.issues.iter().any(|i| i.blocks_closing)
    }
}

/// A pair of attendance events (in–out) after corrections; the unit assigned to an employment (D-005, D-023).
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Segment {
    /// Stable key, used by corrections.
    pub key: SegmentKey,
    /// Assigned employment; `None` until assignment (brief 07) or when it is uncertain.
    pub employment: Option<EmploymentId>,
    /// Work date the segment belongs to (D-031).
    pub work_date: civil::Date,
    /// Start of work.
    pub start: Timestamp,
    /// End of work (a suggested end when the closing attendance event is missing).
    pub end: Timestamp,
    /// `false` when the segment rests on a suggestion or has a record error; blocks closing.
    pub certain: bool,
    /// Breaks and exits inside the segment, ordered by start.
    pub interruptions: Vec<Interruption>,
}

/// A break or an exit inside a segment.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Interruption {
    /// What kind of interruption.
    pub kind: InterruptionKind,
    /// Start.
    pub start: Timestamp,
    /// End (a suggested end for a break without its end attendance event).
    pub end: Timestamp,
    /// `false` when the end is only suggested.
    pub certain: bool,
}

/// Kind of an interruption.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum InterruptionKind {
    /// Break.
    Break,
    /// Private exit.
    PrivateExit,
    /// Business exit.
    BusinessExit,
}

/// A missing attendance event computed from the plan or the break limit; never a fact without a correction (D-023).
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct AttendanceEventSuggestion {
    /// Stable key for `AcceptSuggestion`.
    pub key: SuggestionKey,
    /// Suggested attendance event kind.
    pub kind: AttendanceEventKind,
    /// Suggested instant.
    pub at: Timestamp,
}

/// Measures of one employment on one work date.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct DayResult {
    /// Employment.
    pub employment: EmploymentId,
    /// Work date.
    pub date: civil::Date,
    /// Measures.
    pub measures: Measures,
}

/// Measures of one employment in one settlement period.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct PeriodResult {
    /// Employment.
    pub employment: EmploymentId,
    /// The period.
    pub period: DateRange,
    /// `true` when the input facts did not cover the whole period.
    pub partial: bool,
    /// Measures.
    pub measures: Measures,
}

/// Measure values; a measure not present is zero.
#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct Measures(pub BTreeMap<Measure, Minutes>);

impl Measures {
    /// Value of `measure`, zero when absent.
    pub fn get(&self, measure: Measure) -> Minutes {
        self.0.get(&measure).copied().unwrap_or_default()
    }
}

/// Measure catalog; [`Measure::code`] is the contract with reports (D-036).
#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Hash)]
#[allow(missing_docs)] // each variant is documented by its code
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
    /// Code used by reports and the API (D-036). Unit: minutes; `_days` suffix = days.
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

/// Absence behaviour without its data, for `absence.<behaviour>` measures.
#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Hash)]
#[allow(missing_docs)] // mirrors `AbsenceBehaviour`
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

/// A record error, suggestion or warning (D-023, D-031).
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Issue {
    /// What is wrong.
    pub kind: IssueKind,
    /// Work date the issue belongs to.
    pub date: civil::Date,
    /// Employment, when known.
    pub employment: Option<EmploymentId>,
    /// Whether the issue blocks closing the period.
    pub blocks_closing: bool,
}

/// Issue catalog; text codes for the API come in stage 2.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum IssueKind {
    /// Second `In` above the merge threshold; fixes: cancel it or add an `Out` (D-031).
    ExtraIn {
        /// The extra (later) `In`.
        attendance_event: AttendanceEventId,
    },
    /// Second `Out` above the merge threshold; fixes: cancel the earlier one or add an `In` (D-031).
    ExtraOut {
        /// The earlier `Out`.
        attendance_event: AttendanceEventId,
    },
    /// `In` without `Out`.
    MissingOut {
        /// The `In`.
        attendance_event: AttendanceEventId,
        /// Suggested `Out`, when a plan exists on the same work date.
        suggestion: Option<AttendanceEventSuggestion>,
    },
    /// `Out` without `In`.
    MissingIn {
        /// The `Out`.
        attendance_event: AttendanceEventId,
        /// Suggested `In`, when a plan exists on the same work date.
        suggestion: Option<AttendanceEventSuggestion>,
    },
    /// Break without its end; suggestion = start + remaining break limit (D-031).
    OpenBreak {
        /// The `BreakStart`.
        attendance_event: AttendanceEventId,
        /// Suggested `BreakEnd`.
        suggestion: AttendanceEventSuggestion,
    },
    /// Break or exit attendance event without its counterpart, or outside work (D-031).
    UnmatchedAttendanceEvent {
        /// The attendance event.
        attendance_event: AttendanceEventId,
    },
    /// Private or business exit without return (D-031).
    ExitWithoutReturn {
        /// The exit attendance event.
        attendance_event: AttendanceEventId,
    },
    /// A pair longer than 24 hours (D-031).
    MultiDayPair {
        /// The segment.
        segment: SegmentKey,
    },
    /// Segment that cannot be assigned to an employment with certainty (D-005).
    UncertainSegment {
        /// The segment.
        segment: SegmentKey,
    },
    /// Work overlaps an absence without work (D-031).
    AbsenceOverlap {
        /// The segment.
        segment: SegmentKey,
        /// The absence.
        absence: AbsenceId,
    },
    /// Task system: working day per plan with neither presence nor absence (D-036).
    NoPresenceOrAbsence,
    /// Working day crossing a DST change; blocks until accepted (D-031).
    DstWorkingDay {
        /// Start of the working day.
        working_day_start: Timestamp,
    },
    /// No policy for the employment on the date (D-033).
    NoPolicy,
    /// Plans of two employments overlap; publication should have refused them (D-005, D-026).
    OverlappingPlans,
    /// Employments of the person resolve to different time zones (or the zone changes in the range);
    /// added by the loader, which resolves the zone from departments (D-040).
    TimeZoneConflict,
}
