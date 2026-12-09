use jiff::civil;
use serde::Serialize;
use utoipa::ToSchema;

use crate::model::{PolicyVersion, WorkingTimeSystem};

#[derive(Debug, Clone, PartialEq, Eq, Serialize, ToSchema)]
#[serde(untagged)]
pub enum Limit {
    Number(i64),
    Time(String),
}

impl Limit {
    fn time(t: civil::Time) -> Self {
        Self::Time(t.strftime("%H:%M").to_string())
    }
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, ToSchema)]
#[serde(rename_all = "camelCase")]
pub struct KpViolation {
    pub field: &'static str,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub minimum: Option<Limit>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub maximum: Option<Limit>,
    pub actual: Limit,
}

pub fn validate(policy: &PolicyVersion) -> Result<(), Vec<KpViolation>> {
    let mut out = Vec::new();
    let mut range = |field, actual: i64, minimum: Option<i64>, maximum: Option<i64>| {
        if minimum.is_some_and(|m| actual < m) || maximum.is_some_and(|m| actual > m) {
            out.push(KpViolation {
                field,
                minimum: minimum.map(Limit::Number),
                maximum: maximum.map(Limit::Number),
                actual: Limit::Number(actual),
            });
        }
    };
    range(
        "overtimeRateLower",
        i64::from(policy.overtime_rate_lower.0),
        Some(50),
        None,
    );
    range(
        "overtimeRateHigher",
        i64::from(policy.overtime_rate_higher.0),
        Some(100),
        None,
    );
    range("paidBreak", policy.paid_break.0, Some(15), None);
    range("unpaidBreak", policy.unpaid_break.0, Some(0), Some(60));
    range(
        "duplicateMergeThreshold",
        policy.duplicate_merge_threshold.0,
        Some(0),
        Some(5),
    );
    range(
        "offPlanThreshold",
        policy.off_plan_threshold.0,
        Some(0),
        None,
    );
    range(
        "latenessTolerance",
        policy.lateness_tolerance.0,
        Some(0),
        None,
    );
    let max_months = match policy.system {
        WorkingTimeSystem::Equivalent { .. } => 4,
        _ => 12,
    };
    range(
        "period.months",
        i64::from(policy.period.months),
        Some(1),
        Some(max_months),
    );
    range(
        "period.anchorMonth",
        i64::from(policy.period.anchor_month),
        Some(1),
        Some(12),
    );
    if let WorkingTimeSystem::Equivalent { max_daily } = policy.system {
        range(
            "system.equivalent.maxDaily",
            max_daily.0,
            Some(1),
            Some(24 * 60),
        );
    }

    let (earliest, latest) = (civil::time(21, 0, 0, 0), civil::time(23, 0, 0, 0));
    if policy.night_start < earliest || policy.night_start > latest {
        out.push(KpViolation {
            field: "nightStart",
            minimum: Some(Limit::time(earliest)),
            maximum: Some(Limit::time(latest)),
            actual: Limit::time(policy.night_start),
        });
    }

    if out.is_empty() { Ok(()) } else { Err(out) }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::model::{
        BankAtPeriodEnd, Minutes, OvertimeDestination, Percent, PeriodDefinition,
        UnpaidBreakWithoutAttendanceEvent, UnreturnedDayOff,
    };

    fn kp_minimum() -> PolicyVersion {
        PolicyVersion {
            system: WorkingTimeSystem::Basic,
            period: PeriodDefinition {
                months: 12,
                anchor_month: 1,
            },
            flexible_time: false,
            off_plan_threshold: Minutes(0),
            lateness_tolerance: Minutes(0),
            duplicate_merge_threshold: Minutes(5),
            private_exit_counted: false,
            paid_break: Minutes(15),
            unpaid_break: Minutes(60),
            unpaid_break_without_attendance_event: UnpaidBreakWithoutAttendanceEvent::NotDeducted,
            overtime_rate_lower: Percent(50),
            overtime_rate_higher: Percent(100),
            overtime_default: OvertimeDestination::Payout,
            bank_at_period_end: BankAtPeriodEnd::Payout,
            night_start: civil::time(21, 0, 0, 0),
            sunday_holiday_start: civil::time(6, 0, 0, 0),
            unreturned_day_off: UnreturnedDayOff::HigherSupplement,
            managerial: false,
            closing_requires_hr: false,
        }
    }

    fn fields(p: &PolicyVersion) -> Vec<&'static str> {
        validate(p)
            .err()
            .unwrap_or_default()
            .iter()
            .map(|v| v.field)
            .collect()
    }

    #[test]
    fn limit_values_pass() {
        assert_eq!(validate(&kp_minimum()), Ok(()));
        let mut late_night = kp_minimum();
        late_night.night_start = civil::time(23, 0, 0, 0);
        late_night.unpaid_break = Minutes(0);
        late_night.period.months = 1;
        assert_eq!(validate(&late_night), Ok(()));
    }

    #[test]
    fn one_step_worse_is_rejected() {
        type Worsen = fn(&mut PolicyVersion);
        let cases: [(&str, Worsen); 10] = [
            ("overtimeRateLower", |p| p.overtime_rate_lower = Percent(49)),
            ("overtimeRateHigher", |p| {
                p.overtime_rate_higher = Percent(99)
            }),
            ("paidBreak", |p| p.paid_break = Minutes(14)),
            ("unpaidBreak", |p| p.unpaid_break = Minutes(61)),
            ("unpaidBreak", |p| p.unpaid_break = Minutes(-1)),
            ("duplicateMergeThreshold", |p| {
                p.duplicate_merge_threshold = Minutes(6)
            }),
            ("period.months", |p| p.period.months = 13),
            ("period.months", |p| p.period.months = 0),
            ("nightStart", |p| p.night_start = civil::time(20, 59, 0, 0)),
            ("nightStart", |p| p.night_start = civil::time(23, 1, 0, 0)),
        ];
        for (field, worsen) in cases {
            let mut p = kp_minimum();
            worsen(&mut p);
            assert_eq!(fields(&p), [field], "{field}");
        }
    }

    #[test]
    fn equivalent_system_settles_at_most_four_months() {
        let mut p = kp_minimum();
        p.system = WorkingTimeSystem::Equivalent {
            max_daily: Minutes(12 * 60),
        };
        p.period.months = 4;
        assert_eq!(validate(&p), Ok(()));
        p.period.months = 5;
        assert_eq!(fields(&p), ["period.months"]);
    }

    #[test]
    fn t36_overtime_supplement_of_thirty_percent_is_rejected() {
        let mut p = kp_minimum();
        p.overtime_rate_lower = Percent(30);
        let violations = validate(&p).unwrap_err();
        assert_eq!(violations[0].field, "overtimeRateLower");
        assert_eq!(violations[0].minimum, Some(Limit::Number(50)));
        assert_eq!(violations[0].actual, Limit::Number(30));
    }
}
