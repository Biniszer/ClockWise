//! Engine input: facts about one person and the policy versions that apply to them.

use jiff::Timestamp;
use jiff::civil;
use jiff::tz::TimeZone;
use serde::{Deserialize, Serialize};
use uuid::Uuid;

macro_rules! id {
    ($(#[$doc:meta])* $name:ident) => {
        $(#[$doc])*
        #[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Hash, Serialize, Deserialize)]
        #[serde(transparent)]
        pub struct $name(pub Uuid);
    };
}

id!(
    /// Identifier of a person; attendance events belong to the person (D-005).
    PersonId
);
id!(
    /// Identifier of a raw attendance event.
    AttendanceEventId
);
id!(
    /// Identifier of a correction.
    CorrectionId
);
id!(
    /// Identifier of an employment (a person may have several, D-005).
    EmploymentId
);
id!(
    /// Identifier of an approved absence.
    AbsenceId
);

/// A duration in whole minutes. Never a float (core §5).
#[derive(
    Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Hash, Default, Serialize, Deserialize,
)]
#[serde(transparent)]
pub struct Minutes(pub i64);

impl Minutes {
    /// Zero minutes.
    pub const ZERO: Self = Self(0);

    /// Largest value; saturates instead of overflowing.
    pub const MAX: Self = Self(i64::MAX);

    /// Converts to a `jiff` duration for timestamp arithmetic.
    pub fn duration(self) -> jiff::SignedDuration {
        jiff::SignedDuration::from_mins(self.0)
    }

    /// Whole minutes between two instants (`end - start`), truncated toward zero.
    pub fn between(start: Timestamp, end: Timestamp) -> Self {
        Self(end.duration_since(start).as_mins())
    }
}

/// Inclusive range of calendar dates.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct DateRange {
    /// First date in the range.
    pub start: civil::Date,
    /// Last date in the range (inclusive).
    pub end: civil::Date,
}

impl DateRange {
    /// Whether `date` lies in the range.
    pub fn contains(&self, date: civil::Date) -> bool {
        self.start <= date && date <= self.end
    }
}

/// A value valid from a date, optionally until a date (inclusive), D-004, D-005.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Validity<T> {
    /// First date the value applies to.
    pub from: civil::Date,
    /// Last date the value applies to; `None` = open-ended.
    pub until: Option<civil::Date>,
    /// The value.
    pub value: T,
}

/// A property that changes over time: non-overlapping validity windows (D-018 "temporal property").
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(transparent)]
pub struct Temporal<T>(pub Vec<Validity<T>>);

impl<T> Temporal<T> {
    /// One value valid from `from` with no end.
    pub fn from(from: civil::Date, value: T) -> Self {
        Self(vec![Validity {
            from,
            until: None,
            value,
        }])
    }

    /// The value on `date`; `None` in a gap.
    pub fn at(&self, date: civil::Date) -> Option<&T> {
        self.0
            .iter()
            .find(|v| v.from <= date && v.until.is_none_or(|u| date <= u))
            .map(|v| &v.value)
    }
}

/// Employment fraction (FTE) as an exact ratio, e.g. 1/2, 7/8 (D-005).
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
    /// Full time, 1/1.
    pub const FULL: Self = Self {
        numerator: 1,
        denominator: 1,
    };

    /// `0 < numerator <= denominator`; `None` otherwise.
    pub fn new(numerator: u32, denominator: u32) -> Option<Self> {
        (numerator > 0 && numerator <= denominator).then_some(Self {
            numerator,
            denominator,
        })
    }

    /// Numerator of the ratio.
    pub fn numerator(self) -> u32 {
        self.numerator
    }

    /// Denominator of the ratio.
    pub fn denominator(self) -> u32 {
        self.denominator
    }
}

/// Full-time norm of an employment: daily and weekly, default 8 h / 40 h (D-005).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct FullTimeNorm {
    /// Daily full-time norm.
    pub daily: Minutes,
    /// Weekly full-time norm.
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

/// All facts needed to calculate one person. Attendance events belong to the person, not to an employment (D-005).
#[derive(Debug, Clone, PartialEq)]
pub struct PersonInput {
    /// Time zone of the person's workplace, resolved once at the boundary.
    pub time_zone: TimeZone,
    /// Raw attendance events, in any order.
    pub attendance_events: Vec<AttendanceEvent>,
    /// Append-only corrections, applied in order.
    pub corrections: Vec<Correction>,
    /// Employments of the person.
    pub employments: Vec<Employment>,
    /// Holidays from the organization calendar.
    pub holidays: Vec<civil::Date>,
}

/// A raw attendance event (D-023, D-025).
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct AttendanceEvent {
    /// Identifier.
    pub id: AttendanceEventId,
    /// Instant of the attendance event (server time anchor, D-025).
    pub at: Timestamp,
    /// What the attendance event records.
    pub kind: AttendanceEventKind,
    /// Device flagged the time as uncertain (D-025).
    pub uncertain: bool,
    /// Recorded remotely from the mobile or web app (D-031).
    pub remote: bool,
}

/// Attendance event kinds catalog; a new kind is a contract change (D-023, D-025).
#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case", rename_all_fields = "camelCase")]
pub enum AttendanceEventKind {
    /// Start of work.
    In,
    /// End of work.
    Out,
    /// Private exit (deducted or counted per policy, D-031).
    PrivateOut,
    /// Return from a private exit.
    PrivateReturn,
    /// Business exit (always counted).
    BusinessOut,
    /// Return from a business exit.
    BusinessReturn,
    /// Start of a break.
    BreakStart,
    /// End of a break.
    BreakEnd,
}

/// One employment of the person with its time-varying attributes (D-005).
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Employment {
    /// Identifier.
    pub id: EmploymentId,
    /// Employment fraction.
    pub fte: Temporal<Fte>,
    /// Full-time norm (daily + weekly).
    pub full_time_norm: Temporal<FullTimeNorm>,
    /// Threshold of additional hours for part-time work (D-005).
    pub additional_hours_threshold: Temporal<Minutes>,
    /// Settlement policy; a gap is a "no policy" issue that blocks closing (D-033).
    pub policy: Temporal<PolicyVersion>,
    /// Published day plans only.
    pub plans: Vec<DayPlan>,
    /// Approved absences only.
    pub absences: Vec<Absence>,
    /// Time bank balance at the start of the calculated facts.
    pub time_bank_opening: Minutes,
}

/// Plan of one day of an employment (D-026).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct DayPlan {
    /// The day the plan is for (a night shift belongs to the day it starts on).
    pub date: civil::Date,
    /// Day type.
    pub day_type: DayType,
    /// Shifts of the day, ordered by start.
    pub shifts: Vec<Shift>,
}

/// Type of a planned day (D-026).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case", rename_all_fields = "camelCase")]
pub enum DayType {
    /// Working day.
    Work,
    /// Day off.
    DayOff,
    /// Sunday or holiday day off.
    SundayHoliday,
}

/// One planned shift.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Shift {
    /// Start of the shift.
    pub start: Timestamp,
    /// End of the shift.
    pub end: Timestamp,
    /// Planned break length, if any.
    pub break_minutes: Option<Minutes>,
}

/// An approved absence (D-027).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Absence {
    /// Identifier.
    pub id: AbsenceId,
    /// What the absence does to norms, work and limits (D-029).
    pub behaviour: AbsenceBehaviour,
    /// Whole days or hours.
    pub span: AbsenceSpan,
}

/// Extent of an absence.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case", rename_all_fields = "camelCase")]
pub enum AbsenceSpan {
    /// Whole days.
    Days(DateRange),
    /// Part of a day (D-031).
    Hours {
        /// Start of the absence.
        start: Timestamp,
        /// End of the absence.
        end: Timestamp,
    },
}

/// Absence behaviour catalog (D-027, D-029).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case", rename_all_fields = "camelCase")]
pub enum AbsenceBehaviour {
    /// Annual leave.
    AnnualLeave,
    /// Paid absence.
    PaidAbsence,
    /// Sick leave.
    Sick,
    /// Unpaid absence.
    UnpaidAbsence,
    /// Unexcused absence (does not lower the norm).
    Unexcused,
    /// Time off for overtime, 1:1 from the time bank.
    TimeOffOvertime1To1,
    /// Time off for overtime at the employer's initiative, 1:1.5.
    TimeOffOvertime1To1_5,
    /// Day off given for work on a day off.
    DayOffCompensation {
        /// The day worked that this day off compensates.
        for_date: civil::Date,
    },
    /// Counts as work (business trip, training, D-031).
    WorkEquivalent,
}

impl AbsenceBehaviour {
    /// Whether the absence counts as work (may overlap attendance events without an issue, D-031).
    pub fn is_work(self) -> bool {
        matches!(self, Self::WorkEquivalent)
    }
}

/// An append-only change to records; author and reason stay in `domain` (D-023).
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Correction {
    /// Identifier.
    pub id: CorrectionId,
    /// What the correction does.
    pub op: CorrectionOp,
}

/// Correction operations (D-023, D-024, D-029, D-031).
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum CorrectionOp {
    /// Add an attendance event.
    AddAttendanceEvent(AttendanceEvent),
    /// Cancel an attendance event.
    CancelAttendanceEvent(AttendanceEventId),
    /// Cancel one attendance event and add another in one correction.
    ReplaceAttendanceEvent {
        /// Attendance event to cancel.
        cancel: AttendanceEventId,
        /// Attendance event to add.
        add: AttendanceEvent,
    },
    /// Assign a segment to an employment (D-005).
    AssignSegment {
        /// The segment.
        segment: SegmentKey,
        /// Target employment.
        employment: EmploymentId,
    },
    /// Accept an attendance event suggestion as a fact (D-023).
    AcceptSuggestion(SuggestionKey),
    /// Approve time outside the plan (D-029 A).
    ApproveOffPlan {
        /// Employment the time belongs to.
        employment: EmploymentId,
        /// Start of the approved time.
        start: Timestamp,
        /// End of the approved time.
        end: Timestamp,
        /// How the time counts.
        category: OffPlanCategory,
    },
    /// Choose bank or payout for a day's overtime (D-024).
    SetOvertimeDestination {
        /// Employment.
        employment: EmploymentId,
        /// Work date.
        date: civil::Date,
        /// Destination.
        destination: OvertimeDestination,
    },
    /// Accept the warning about a working day crossing a DST change (D-031).
    AcceptDstWarning {
        /// Employment.
        employment: EmploymentId,
        /// Start of the working day the warning is about.
        working_day_start: Timestamp,
    },
}

/// How approved off-plan time counts (D-029 A).
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum OffPlanCategory {
    /// Overtime.
    Overtime,
    /// Making up private exits.
    MakeUp,
}

/// Where overtime goes (D-024).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case", rename_all_fields = "camelCase")]
pub enum OvertimeDestination {
    /// Time bank.
    Bank,
    /// Payout.
    Payout,
}

/// Stable key of a segment between recalculations: the first real attendance event that opens it.
#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub struct SegmentKey(pub AttendanceEventId);

/// Stable key of a suggestion: the attendance event it completes and the kind of the missing attendance event (D-023).
#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub struct SuggestionKey {
    /// The existing attendance event the suggestion pairs with.
    pub anchor: AttendanceEventId,
    /// Kind of the suggested (missing) attendance event.
    pub missing: AttendanceEventKind,
}

/// One version of a settlement policy (D-029). The engine has no defaults: every value comes from here.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct PolicyVersion {
    /// Working-time system.
    pub system: WorkingTimeSystem,
    /// Settlement period.
    pub period: PeriodDefinition,
    /// Flexible working time (D-024).
    pub flexible_time: bool,
    /// Off-plan time below this is ignored (D-029 A).
    pub off_plan_threshold: Minutes,
    /// Tolerance for the lateness measure.
    pub lateness_tolerance: Minutes,
    /// Two attendance events of the same kind closer than this are merged (D-023).
    pub duplicate_merge_threshold: Minutes,
    /// Private exits counted as work instead of deducted (D-031).
    pub private_exit_counted: bool,
    /// Paid break per day.
    pub paid_break: Minutes,
    /// Unpaid break per day (0–60 min, art. 141).
    pub unpaid_break: Minutes,
    /// Unpaid break without an attendance event: deducted per plan or not.
    pub unpaid_break_without_attendance_event: UnpaidBreakWithoutAttendanceEvent,
    /// Lower overtime supplement.
    pub overtime_rate_lower: Percent,
    /// Higher overtime supplement.
    pub overtime_rate_higher: Percent,
    /// Default destination of overtime.
    pub overtime_default: OvertimeDestination,
    /// What happens to the time bank at the end of a period.
    pub bank_at_period_end: BankAtPeriodEnd,
    /// Start of the 8-hour night window.
    pub night_start: civil::Time,
    /// Start of the Sunday and holiday day (D-036).
    pub sunday_holiday_start: civil::Time,
    /// Effect of a day off not given back by the end of the period (D-029 F).
    pub unreturned_day_off: UnreturnedDayOff,
    /// Managerial staff exception.
    pub managerial: bool,
}

impl PolicyVersion {
    /// Daily break limit: paid + unpaid (D-031).
    pub fn break_limit(&self) -> Minutes {
        Minutes(self.paid_break.0 + self.unpaid_break.0)
    }
}

/// Working-time system (D-029).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case", rename_all_fields = "camelCase")]
pub enum WorkingTimeSystem {
    /// Basic system.
    Basic,
    /// Equivalent system with a daily maximum (12 / 16 / 24 h).
    Equivalent {
        /// Maximum daily working time.
        max_daily: Minutes,
    },
    /// Interrupted system (one gap of up to 5 h).
    Interrupted,
    /// Task-based system (presence days and absences only).
    Task,
}

/// Settlement period: length in months and the month it is anchored to (D-024).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct PeriodDefinition {
    /// Length in months.
    pub months: u8,
    /// Month (1–12) a period starts in; periods repeat from it.
    pub anchor_month: u8,
}

/// A percentage, e.g. 50 or 100.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(transparent)]
pub struct Percent(pub u16);

/// Unpaid break when nobody recorded it (D-029 C).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case", rename_all_fields = "camelCase")]
pub enum UnpaidBreakWithoutAttendanceEvent {
    /// Deducted per plan.
    DeductPerPlan,
    /// Not deducted.
    NotDeducted,
}

/// Time bank at the end of a period (D-024).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case", rename_all_fields = "camelCase")]
pub enum BankAtPeriodEnd {
    /// Balance carries over.
    CarryOver,
    /// Balance is paid out.
    Payout,
}

/// Effect of a day off not given back by the end of the period (D-029 F).
// TODO(decyzja): variants beyond the labour-code default are open until brief 08.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case", rename_all_fields = "camelCase")]
pub enum UnreturnedDayOff {
    /// Labour-code default: paid with the higher overtime supplement.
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
