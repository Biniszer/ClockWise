//! Scenario builder for contract tests: local times in Europe/Warsaw; employment A, optionally B.

use engine::{
    BankAtPeriodEnd, Calculation, Correction, CorrectionId, CorrectionOp, DateRange, DayPlan,
    DayType, Employment, EmploymentId, Fte, FullTimeNorm, Minutes, OvertimeDestination, Percent,
    PeriodDefinition, PersonInput, PolicyVersion, Punch, PunchId, PunchKind, Shift, Temporal,
    UnpaidBreakWithoutPunch, UnreturnedDayOff, WorkingTimeSystem,
};
use jiff::tz::TimeZone;
use jiff::{Timestamp, civil};
use uuid::Uuid;

/// Monday, outside DST changes.
const BASE: civil::Date = civil::date(2026, 3, 2);

pub fn scenario() -> Scenario {
    Scenario {
        tz: TimeZone::get("Europe/Warsaw").unwrap(),
        base: BASE,
        employments: vec!['A'],
        plans: Vec::new(),
        punches: Vec::new(),
        corrections: Vec::new(),
        policy: policy(),
    }
}

/// Group C common policy: merge threshold 2 min, break limit 15 min.
fn policy() -> PolicyVersion {
    PolicyVersion {
        system: WorkingTimeSystem::Basic,
        period: PeriodDefinition {
            months: 1,
            anchor_month: 1,
        },
        flexible_time: false,
        off_plan_threshold: Minutes(0),
        lateness_tolerance: Minutes(0),
        duplicate_merge_threshold: Minutes(2),
        private_exit_counted: false,
        paid_break: Minutes(15),
        unpaid_break: Minutes(0),
        unpaid_break_without_punch: UnpaidBreakWithoutPunch::NotDeducted,
        overtime_rate_lower: Percent(50),
        overtime_rate_higher: Percent(100),
        overtime_default: OvertimeDestination::Payout,
        bank_at_period_end: BankAtPeriodEnd::Payout,
        night_start: civil::time(22, 0, 0, 0),
        sunday_holiday_start: civil::time(6, 0, 0, 0),
        unreturned_day_off: UnreturnedDayOff::HigherSupplement,
        managerial: false,
    }
}

#[derive(Clone)]
pub struct Scenario {
    tz: TimeZone,
    base: civil::Date,
    employments: Vec<char>,
    plans: Vec<(char, DayPlan)>,
    /// Punches with their labels, e.g. `"IN 06:00"` or `"+1 IN 09:00"`.
    punches: Vec<(String, Punch)>,
    corrections: Vec<Correction>,
    policy: PolicyVersion,
}

impl Scenario {
    /// Plan on the base day; an end before the start ends the next day.
    pub fn plan(self, start: &str, end: &str) -> Self {
        self.plan_on(0, start, end)
    }

    /// Plan of employment A `day` days after the base day.
    pub fn plan_on(self, day: i64, start: &str, end: &str) -> Self {
        self.plan_for('A', day, start, end)
    }

    /// Adds employment B (started the same day as A, so A wins ties by order).
    pub fn with_b(mut self) -> Self {
        self.employments.push('B');
        self
    }

    /// Plan of `employment` `day` days after the base day.
    pub fn plan_for(mut self, employment: char, day: i64, start: &str, end: &str) -> Self {
        let date = self.day_after(day);
        let end_text = end;
        let start = self.at_on(day, start);
        let mut end = self.at_on(day, end_text);
        if end <= start {
            end = self.at_on(day + 1, end_text);
        }
        self.plans.push((
            employment,
            DayPlan {
                date,
                day_type: DayType::Work,
                shifts: vec![Shift {
                    start,
                    end,
                    break_minutes: None,
                }],
            },
        ));
        self
    }

    pub fn break_limit(mut self, minutes: i64) -> Self {
        self.policy.paid_break = Minutes(minutes);
        self.policy.unpaid_break = Minutes(0);
        self
    }

    /// Punches like `"IN 06:00"`, `"BREAK_START 10:00"`; prefix `"+1 "` for the next day.
    pub fn punches<const N: usize>(mut self, labels: [&str; N]) -> Self {
        for label in labels {
            let punch = self.parse_punch(label, self.punches.len());
            self.punches.push((label.to_owned(), punch));
        }
        self
    }

    pub fn correction(mut self, op: CorrectionOp) -> Self {
        let id = CorrectionId(Uuid::from_u128(1_000 + self.corrections.len() as u128));
        self.corrections.push(Correction { id, op });
        self
    }

    /// Moves the base day (e.g. to a DST weekend).
    pub fn on(mut self, base: civil::Date) -> Self {
        self.base = base;
        self
    }

    pub fn punch(&self, label: &str) -> Punch {
        self.punches
            .iter()
            .find(|(l, _)| l == label)
            .map(|(_, p)| *p)
            .unwrap()
    }

    pub fn id(&self, label: &str) -> PunchId {
        self.punch(label).id
    }

    /// Instant on the base day.
    pub fn at(&self, time: &str) -> Timestamp {
        self.at_on(0, time)
    }

    pub fn at_on(&self, day: i64, time: &str) -> Timestamp {
        let t: civil::Time = time.parse().unwrap();
        self.day_after(day)
            .to_datetime(t)
            .to_zoned(self.tz.clone())
            .unwrap()
            .timestamp()
    }

    pub fn date(&self, day: i64) -> civil::Date {
        self.day_after(day)
    }

    pub fn input(&self) -> PersonInput {
        PersonInput {
            time_zone: self.tz.clone(),
            punches: self.punches.iter().map(|(_, p)| *p).collect(),
            corrections: self.corrections.clone(),
            employments: self
                .employments
                .iter()
                .map(|&e| Employment {
                    id: employment(e),
                    fte: Temporal::from(self.day_after(-30), Fte::FULL),
                    full_time_norm: Temporal::from(self.day_after(-30), FullTimeNorm::default()),
                    additional_hours_threshold: Temporal::from(self.day_after(-30), Minutes(0)),
                    policy: Temporal::from(self.day_after(-30), self.policy.clone()),
                    plans: self
                        .plans
                        .iter()
                        .filter(|(p, _)| *p == e)
                        .map(|(_, plan)| plan.clone())
                        .collect(),
                    absences: Vec::new(),
                    time_bank_opening: Minutes(0),
                })
                .collect(),
            holidays: Vec::new(),
        }
    }

    /// Calculates the base week.
    pub fn run(&self) -> Calculation {
        self.run_input(&self.input())
    }

    /// Calculates the base week for a hand-built input.
    pub fn run_input(&self, input: &PersonInput) -> Calculation {
        engine::calculate(
            input,
            DateRange {
                start: self.day_after(-1),
                end: self.day_after(7),
            },
        )
    }

    fn day_after(&self, days: i64) -> civil::Date {
        self.base.checked_add(jiff::Span::new().days(days)).unwrap()
    }

    fn parse_punch(&self, label: &str, index: usize) -> Punch {
        let (day, rest) = match label.strip_prefix('+') {
            Some(r) => {
                let (d, rest) = r.split_once(' ').unwrap();
                (d.parse().unwrap(), rest)
            }
            None => (0, label),
        };
        let (kind, time) = rest.split_once(' ').unwrap();
        Punch {
            id: PunchId(Uuid::from_u128(index as u128 + 1)),
            at: self.at_on(day, time),
            kind: kind_from(kind),
            uncertain: false,
            remote: false,
        }
    }
}

pub fn employment(name: char) -> EmploymentId {
    EmploymentId(Uuid::from_u128(9_000 + name as u128))
}

fn kind_from(text: &str) -> PunchKind {
    match text {
        "IN" => PunchKind::In,
        "OUT" => PunchKind::Out,
        "BREAK_START" => PunchKind::BreakStart,
        "BREAK_END" => PunchKind::BreakEnd,
        "PRIVATE_OUT" => PunchKind::PrivateOut,
        "PRIVATE_RETURN" => PunchKind::PrivateReturn,
        "BUSINESS_OUT" => PunchKind::BusinessOut,
        "BUSINESS_RETURN" => PunchKind::BusinessReturn,
        other => panic!("unknown punch kind {other}"),
    }
}
