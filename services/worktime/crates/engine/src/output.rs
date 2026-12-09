use std::collections::BTreeMap;

use jiff::Timestamp;
use jiff::civil;
use serde::{Serialize, Serializer};
use utoipa::ToSchema;

use crate::model::{
    AbsenceId, AttendanceEventId, AttendanceEventKind, DateRange, EmploymentId, Minutes,
    SegmentKey, SuggestionKey,
};

#[derive(Debug, Clone, PartialEq, Eq, Default, Serialize, ToSchema)]
#[serde(rename_all = "camelCase")]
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

#[derive(Debug, Clone, PartialEq, Eq, Serialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub struct Segment {
    pub key: SegmentKey,
    #[serde(rename = "employmentId")]
    pub employment: Option<EmploymentId>,
    #[schema(value_type = String, format = Date)]
    pub work_date: civil::Date,
    #[schema(value_type = String, format = DateTime)]
    pub start: Timestamp,
    #[schema(value_type = String, format = DateTime)]
    pub end: Timestamp,
    pub certain: bool,
    pub interruptions: Vec<Interruption>,
    pub in_progress: bool,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub struct Interruption {
    pub kind: InterruptionKind,
    #[schema(value_type = String, format = DateTime)]
    pub start: Timestamp,
    #[schema(value_type = String, format = DateTime)]
    pub end: Timestamp,
    pub certain: bool,
    pub in_progress: bool,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, ToSchema)]
#[serde(rename_all = "snake_case")]
pub enum InterruptionKind {
    Break,
    PrivateExit,
    BusinessExit,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub struct AttendanceEventSuggestion {
    pub key: SuggestionKey,
    pub kind: AttendanceEventKind,
    #[schema(value_type = String, format = DateTime)]
    pub at: Timestamp,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub struct DayResult {
    #[serde(rename = "employmentId")]
    pub employment: EmploymentId,
    #[schema(value_type = String, format = Date)]
    pub date: civil::Date,
    #[schema(value_type = std::collections::BTreeMap<String, i64>)]
    pub measures: Measures,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub struct PeriodResult {
    #[serde(rename = "employmentId")]
    pub employment: EmploymentId,
    #[serde(flatten)]
    pub period: DateRange,
    pub partial: bool,
    #[schema(value_type = std::collections::BTreeMap<String, i64>)]
    pub measures: Measures,
}

#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct Measures(pub BTreeMap<Measure, Minutes>);

impl Serialize for Measures {
    fn serialize<S: Serializer>(&self, s: S) -> Result<S::Ok, S::Error> {
        s.collect_map(self.0.iter().map(|(m, v)| (m.code(), v.0)))
    }
}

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
    TimeBankPayout,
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
            Self::TimeBankPayout => "time_bank_payout",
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

#[derive(Debug, Clone, PartialEq, Eq, Serialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub struct Issue {
    #[serde(flatten)]
    pub kind: IssueKind,
    #[schema(value_type = String, format = Date)]
    pub date: civil::Date,
    #[serde(rename = "employmentId", skip_serializing_if = "Option::is_none")]
    pub employment: Option<EmploymentId>,
    pub blocks_closing: bool,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, ToSchema)]
#[serde(tag = "code", rename_all = "snake_case")]
pub enum IssueKind {
    ExtraIn {
        #[serde(rename = "attendanceEvent")]
        attendance_event: AttendanceEventId,
    },
    ExtraOut {
        #[serde(rename = "attendanceEvent")]
        attendance_event: AttendanceEventId,
    },
    MissingOut {
        #[serde(rename = "attendanceEvent")]
        attendance_event: AttendanceEventId,
        suggestion: Option<AttendanceEventSuggestion>,
    },
    MissingIn {
        #[serde(rename = "attendanceEvent")]
        attendance_event: AttendanceEventId,
        suggestion: Option<AttendanceEventSuggestion>,
    },
    OpenBreak {
        #[serde(rename = "attendanceEvent")]
        attendance_event: AttendanceEventId,
        suggestion: AttendanceEventSuggestion,
    },
    UnmatchedAttendanceEvent {
        #[serde(rename = "attendanceEvent")]
        attendance_event: AttendanceEventId,
    },
    ExitWithoutReturn {
        #[serde(rename = "attendanceEvent")]
        attendance_event: AttendanceEventId,
    },
    UncertainAttendanceEvent {
        #[serde(rename = "attendanceEvent")]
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
        #[serde(rename = "workingDayStart")]
        #[schema(value_type = String, format = DateTime)]
        working_day_start: Timestamp,
    },
    NoPolicy,
    OverlappingPlans,
    TimeZoneConflict,
}

impl Measure {
    pub const ALL: [Self; 37] = [
        Self::PresenceGross,
        Self::PrivateExits,
        Self::BusinessExits,
        Self::PresenceNet,
        Self::Worked,
        Self::DayNorm,
        Self::PeriodNorm,
        Self::OffPlanUnapproved,
        Self::OvertimeDailyLower,
        Self::OvertimeDailyHigher,
        Self::OvertimeWeeklyAvg,
        Self::MakeUp,
        Self::AdditionalHours,
        Self::Night,
        Self::SundayHolidayWork,
        Self::DayOffWork,
        Self::CompensatoryDaysDue,
        Self::Lateness,
        Self::EarlyLeave,
        Self::PaidBreaks,
        Self::BreakOverrun,
        Self::InterruptedGap,
        Self::Absence(AbsenceKind::AnnualLeave),
        Self::Absence(AbsenceKind::PaidAbsence),
        Self::Absence(AbsenceKind::Sick),
        Self::Absence(AbsenceKind::UnpaidAbsence),
        Self::Absence(AbsenceKind::Unexcused),
        Self::Absence(AbsenceKind::TimeOffOvertime1To1),
        Self::Absence(AbsenceKind::TimeOffOvertime1To1_5),
        Self::Absence(AbsenceKind::DayOffCompensation),
        Self::Absence(AbsenceKind::WorkEquivalent),
        Self::TimeBankBalance,
        Self::TimeBankPayout,
        Self::PresenceDays,
        Self::DailyRestViolation,
        Self::WeeklyRestViolation,
        Self::RemoteDays,
    ];

    pub fn from_code(code: &str) -> Option<Self> {
        Self::ALL.into_iter().find(|m| m.code() == code)
    }
}

impl Serialize for Measure {
    fn serialize<S: Serializer>(&self, s: S) -> Result<S::Ok, S::Error> {
        s.serialize_str(self.code())
    }
}

impl<'de> serde::Deserialize<'de> for Measure {
    fn deserialize<D: serde::Deserializer<'de>>(d: D) -> Result<Self, D::Error> {
        let code = String::deserialize(d)?;
        Self::from_code(&code)
            .ok_or_else(|| serde::de::Error::custom(format!("unknown measure {code}")))
    }
}
