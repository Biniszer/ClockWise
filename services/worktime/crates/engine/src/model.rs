use jiff::Timestamp;
use jiff::civil;
use jiff::tz::TimeZone;
use serde::{Deserialize, Serialize};
use utoipa::ToSchema;
use uuid::Uuid;

macro_rules! id {
    ($name:ident) => {
        #[derive(
            Debug,
            Clone,
            Copy,
            PartialEq,
            Eq,
            PartialOrd,
            Ord,
            Hash,
            Serialize,
            Deserialize,
            ToSchema,
        )]
        #[serde(transparent)]
        pub struct $name(pub Uuid);
    };
}

id!(PersonId);
id!(AttendanceEventId);
id!(CorrectionId);
id!(EmploymentId);
id!(AbsenceId);

#[derive(
    Debug,
    Clone,
    Copy,
    PartialEq,
    Eq,
    PartialOrd,
    Ord,
    Hash,
    Default,
    Serialize,
    Deserialize,
    ToSchema,
)]
#[serde(transparent)]
pub struct Minutes(pub i64);

impl Minutes {
    pub const ZERO: Self = Self(0);

    pub const MAX: Self = Self(i64::MAX);

    pub fn duration(self) -> jiff::SignedDuration {
        jiff::SignedDuration::from_mins(self.0)
    }

    pub fn between(start: Timestamp, end: Timestamp) -> Self {
        Self(end.duration_since(start).as_mins())
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub struct DateRange {
    #[schema(value_type = String, format = Date)]
    pub start: civil::Date,
    #[schema(value_type = String, format = Date)]
    pub end: civil::Date,
}

impl DateRange {
    pub fn contains(&self, date: civil::Date) -> bool {
        self.start <= date && date <= self.end
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Validity<T> {
    pub from: civil::Date,
    pub until: Option<civil::Date>,
    pub value: T,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(transparent)]
pub struct Temporal<T>(pub Vec<Validity<T>>);

impl<T> Temporal<T> {
    pub fn from(from: civil::Date, value: T) -> Self {
        Self(vec![Validity {
            from,
            until: None,
            value,
        }])
    }

    pub fn at(&self, date: civil::Date) -> Option<&T> {
        self.0
            .iter()
            .find(|v| v.from <= date && v.until.is_none_or(|u| date <= u))
            .map(|v| &v.value)
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(try_from = "RawFte")]
pub struct Fte {
    numerator: u32,
    denominator: u32,
}

#[derive(Deserialize)]
struct RawFte {
    numerator: u32,
    denominator: u32,
}

impl TryFrom<RawFte> for Fte {
    type Error = String;

    fn try_from(raw: RawFte) -> Result<Self, Self::Error> {
        Self::new(raw.numerator, raw.denominator).ok_or_else(|| {
            format!(
                "fte {}/{} outside 0 < n <= d",
                raw.numerator, raw.denominator
            )
        })
    }
}

impl Fte {
    pub const FULL: Self = Self {
        numerator: 1,
        denominator: 1,
    };

    pub fn new(numerator: u32, denominator: u32) -> Option<Self> {
        (numerator > 0 && numerator <= denominator).then_some(Self {
            numerator,
            denominator,
        })
    }

    pub fn numerator(self) -> u32 {
        self.numerator
    }

    pub fn denominator(self) -> u32 {
        self.denominator
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct FullTimeNorm {
    pub daily: Minutes,
    pub weekly: Minutes,
}

impl Default for FullTimeNorm {
    fn default() -> Self {
        Self {
            daily: Minutes(8 * 60),
            weekly: Minutes(40 * 60),
        }
    }
}

#[derive(Debug, Clone, PartialEq)]
pub struct PersonInput {
    pub time_zone: TimeZone,
    pub attendance_events: Vec<AttendanceEvent>,
    pub corrections: Vec<Correction>,
    pub employments: Vec<Employment>,
    pub holidays: Vec<civil::Date>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct AttendanceEvent {
    pub id: AttendanceEventId,
    pub at: Timestamp,
    pub kind: AttendanceEventKind,
    pub uncertain: bool,
    pub remote: bool,
}

#[derive(
    Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Hash, Serialize, Deserialize, ToSchema,
)]
#[serde(rename_all = "snake_case", rename_all_fields = "camelCase")]
pub enum AttendanceEventKind {
    In,
    Out,
    PrivateOut,
    PrivateReturn,
    BusinessOut,
    BusinessReturn,
    BreakStart,
    BreakEnd,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Employment {
    pub id: EmploymentId,
    pub fte: Temporal<Fte>,
    pub full_time_norm: Temporal<FullTimeNorm>,
    pub additional_hours_threshold: Temporal<Option<Minutes>>,
    pub policy: Temporal<PolicyVersion>,
    pub plans: Vec<DayPlan>,
    pub absences: Vec<Absence>,
    pub time_bank_opening: Minutes,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct DayPlan {
    pub date: civil::Date,
    pub day_type: DayType,
    pub shifts: Vec<Shift>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case", rename_all_fields = "camelCase")]
pub enum DayType {
    Work,
    DayOff,
    SundayHoliday,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Shift {
    pub start: Timestamp,
    pub end: Timestamp,
    pub break_minutes: Option<Minutes>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Absence {
    pub id: AbsenceId,
    pub behaviour: AbsenceBehaviour,
    pub span: AbsenceSpan,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case", rename_all_fields = "camelCase")]
pub enum AbsenceSpan {
    Days(DateRange),
    Hours { start: Timestamp, end: Timestamp },
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case", rename_all_fields = "camelCase")]
pub enum AbsenceBehaviour {
    AnnualLeave,
    PaidAbsence,
    Sick,
    UnpaidAbsence,
    Unexcused,
    TimeOffOvertime1To1,
    TimeOffOvertime1To1_5,
    DayOffCompensation { for_date: civil::Date },
    WorkEquivalent,
}

impl AbsenceBehaviour {
    pub fn is_work(self) -> bool {
        matches!(self, Self::WorkEquivalent)
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Correction {
    pub id: CorrectionId,
    pub op: CorrectionOp,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum CorrectionOp {
    AddAttendanceEvent(AttendanceEvent),
    CancelAttendanceEvent(AttendanceEventId),
    ReplaceAttendanceEvent {
        cancel: AttendanceEventId,
        add: AttendanceEvent,
    },
    AssignSegment {
        segment: SegmentKey,
        employment: EmploymentId,
    },
    AcceptSuggestion(SuggestionKey),
    ApproveOffPlan {
        employment: EmploymentId,
        start: Timestamp,
        end: Timestamp,
        category: OffPlanCategory,
    },
    SetOvertimeDestination {
        employment: EmploymentId,
        date: civil::Date,
        destination: OvertimeDestination,
    },
    AcceptDstWarning {
        employment: EmploymentId,
        working_day_start: Timestamp,
    },
    ConfirmAttendanceEvent(AttendanceEventId),
    AdjustPeriod {
        employment: EmploymentId,
        date: civil::Date,
        measure: crate::Measure,
        minutes: Minutes,
    },
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum OffPlanCategory {
    Overtime,
    MakeUp,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize, ToSchema)]
#[serde(rename_all = "snake_case", rename_all_fields = "camelCase")]
pub enum OvertimeDestination {
    Bank,
    Payout,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Hash, Serialize, ToSchema)]
#[serde(transparent)]
pub struct SegmentKey(pub AttendanceEventId);

#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Hash, Serialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub struct SuggestionKey {
    pub anchor: AttendanceEventId,
    pub missing: AttendanceEventKind,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub struct PolicyVersion {
    pub system: WorkingTimeSystem,
    pub period: PeriodDefinition,
    pub flexible_time: bool,
    pub off_plan_threshold: Minutes,
    pub lateness_tolerance: Minutes,
    pub duplicate_merge_threshold: Minutes,
    pub private_exit_counted: bool,
    pub paid_break: Minutes,
    pub unpaid_break: Minutes,
    pub unpaid_break_without_attendance_event: UnpaidBreakWithoutAttendanceEvent,
    pub overtime_rate_lower: Percent,
    pub overtime_rate_higher: Percent,
    pub overtime_default: OvertimeDestination,
    pub bank_at_period_end: BankAtPeriodEnd,
    #[schema(value_type = String, example = "22:00:00")]
    pub night_start: civil::Time,
    #[schema(value_type = String, example = "22:00:00")]
    pub sunday_holiday_start: civil::Time,
    pub unreturned_day_off: UnreturnedDayOff,
    pub managerial: bool,
    #[serde(default)]
    pub closing_requires_hr: bool,
}

impl PolicyVersion {
    pub fn break_limit(&self) -> Minutes {
        Minutes(self.paid_break.0 + self.unpaid_break.0)
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize, ToSchema)]
#[serde(rename_all = "snake_case", rename_all_fields = "camelCase")]
pub enum WorkingTimeSystem {
    Basic,
    Equivalent {
        #[serde(rename = "maxDaily")]
        max_daily: Minutes,
    },
    Interrupted,
    Task,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub struct PeriodDefinition {
    pub months: u8,
    pub anchor_month: u8,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize, ToSchema)]
#[serde(transparent)]
pub struct Percent(pub u16);

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize, ToSchema)]
#[serde(rename_all = "snake_case", rename_all_fields = "camelCase")]
pub enum UnpaidBreakWithoutAttendanceEvent {
    DeductPerPlan,
    NotDeducted,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize, ToSchema)]
#[serde(rename_all = "snake_case", rename_all_fields = "camelCase")]
pub enum BankAtPeriodEnd {
    CarryOver,
    Payout,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize, ToSchema)]
#[serde(rename_all = "snake_case", rename_all_fields = "camelCase")]
pub enum UnreturnedDayOff {
    HigherSupplement,
}

impl std::ops::Add for Minutes {
    type Output = Self;

    fn add(self, other: Self) -> Self {
        Self(self.0 + other.0)
    }
}

impl std::ops::Sub for Minutes {
    type Output = Self;

    fn sub(self, other: Self) -> Self {
        Self(self.0 - other.0)
    }
}
