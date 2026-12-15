use engine::{
    Absence, AbsenceBehaviour, AbsenceId, AbsenceSpan, AttendanceEvent, AttendanceEventId,
    AttendanceEventKind, BankAtPeriodEnd, Calculation, Correction, CorrectionId, CorrectionOp,
    DateRange, DayPlan, DayType, Employment, EmploymentId, Fte, FullTimeNorm, Minutes,
    OffPlanCategory, OvertimeDestination, Percent, PeriodDefinition, PersonInput, PolicyVersion,
    Shift, Temporal, UnpaidBreakWithoutAttendanceEvent, UnreturnedDayOff, WorkingTimeSystem,
};
use jiff::tz::TimeZone;
use jiff::{Timestamp, civil};
use uuid::Uuid;

const BASE: civil::Date = civil::date(2026, 3, 2);

pub fn scenario() -> Scenario {
    Scenario {
        tz: TimeZone::get("Europe/Warsaw").unwrap(),
        base: BASE,
        employments: vec!['A'],
        plans: Vec::new(),
        attendance_events: Vec::new(),
        corrections: Vec::new(),
        policy: policy(),
        fte: Fte::FULL,
        absences: Vec::new(),
        bank_opening: Minutes(0),
        now: None,
    }
}

fn policy() -> PolicyVersion {
    PolicyVersion {
        system: WorkingTimeSystem::Basic,
        period: PeriodDefinition {
            months: 1,
            anchor_month: 1,
        },
        flexible_time: false,
        off_plan_threshold: Minutes(15),
        lateness_tolerance: Minutes(5),
        duplicate_merge_threshold: Minutes(2),
        private_exit_counted: false,
        paid_break: Minutes(15),
        unpaid_break: Minutes(0),
        unpaid_break_without_attendance_event: UnpaidBreakWithoutAttendanceEvent::NotDeducted,
        overtime_rate_lower: Percent(50),
        overtime_rate_higher: Percent(100),
        overtime_default: OvertimeDestination::Payout,
        bank_at_period_end: BankAtPeriodEnd::Payout,
        night_start: civil::time(22, 0, 0, 0),
        sunday_holiday_start: civil::time(6, 0, 0, 0),
        unreturned_day_off: UnreturnedDayOff::HigherSupplement,
        managerial: false,
        closing_requires_hr: false,
    }
}

#[derive(Clone)]
pub struct Scenario {
    tz: TimeZone,
    base: civil::Date,
    employments: Vec<char>,
    plans: Vec<(char, DayPlan)>,
    attendance_events: Vec<(String, AttendanceEvent)>,
    corrections: Vec<Correction>,
    policy: PolicyVersion,
    fte: Fte,
    absences: Vec<Absence>,
    bank_opening: Minutes,
    now: Option<Timestamp>,
}

impl Scenario {
    pub fn plan(self, start: &str, end: &str) -> Self {
        self.plan_on(0, start, end)
    }

    pub fn plan_on(self, day: i64, start: &str, end: &str) -> Self {
        self.plan_for('A', day, start, end)
    }

    pub fn with_b(mut self) -> Self {
        self.employments.push('B');
        self
    }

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

    pub fn attendance_events<const N: usize>(mut self, labels: [&str; N]) -> Self {
        for label in labels {
            let attendance_event = self.parse_attendance_event(label, self.attendance_events.len());
            self.attendance_events
                .push((label.to_owned(), attendance_event));
        }
        self
    }

    pub fn uncertain(mut self, label: &str) -> Self {
        for (l, p) in &mut self.attendance_events {
            if l == label {
                p.uncertain = true;
            }
        }
        self
    }

    pub fn correction(mut self, op: CorrectionOp) -> Self {
        let id = CorrectionId(Uuid::from_u128(1_000 + self.corrections.len() as u128));
        self.corrections.push(Correction { id, op });
        self
    }

    pub fn on(mut self, base: civil::Date) -> Self {
        self.base = base;
        self
    }

    pub fn attendance_event(&self, label: &str) -> AttendanceEvent {
        self.attendance_events
            .iter()
            .find(|(l, _)| l == label)
            .map(|(_, p)| *p)
            .unwrap()
    }

    pub fn id(&self, label: &str) -> AttendanceEventId {
        self.attendance_event(label).id
    }

    pub fn at(&self, time: &str) -> Timestamp {
        self.at_on(0, time)
    }

    pub fn at_on(&self, day: i64, time: &str) -> Timestamp {
        let t: civil::Time = time.parse().unwrap();
        self.day_after(day)
            .to_datetime(t)
            .to_zoned_datetime(self.tz.clone())
            .unwrap()
            .timestamp()
    }

    pub fn date(&self, day: i64) -> civil::Date {
        self.day_after(day)
    }

    pub fn input(&self) -> PersonInput {
        PersonInput {
            time_zone: self.tz.clone(),
            attendance_events: self.attendance_events.iter().map(|(_, p)| *p).collect(),
            corrections: self.corrections.clone(),
            employments: self
                .employments
                .iter()
                .map(|&e| Employment {
                    id: employment(e),
                    fte: Temporal::from(self.day_after(-30), self.fte),
                    full_time_norm: Temporal::from(self.day_after(-30), FullTimeNorm::default()),
                    additional_hours_threshold: Temporal::from(self.day_after(-30), None),
                    policy: Temporal::from(self.day_after(-30), self.policy.clone()),
                    plans: self
                        .plans
                        .iter()
                        .filter(|(p, _)| *p == e)
                        .map(|(_, plan)| plan.clone())
                        .collect(),
                    absences: if e == 'A' {
                        self.absences.clone()
                    } else {
                        Vec::new()
                    },
                    time_bank_opening: self.bank_opening,
                })
                .collect(),
            holidays: Vec::new(),
        }
    }

    pub fn run(&self) -> Calculation {
        self.run_input(&self.input())
    }

    pub fn run_input(&self, input: &PersonInput) -> Calculation {
        engine::calculate(
            input,
            DateRange {
                start: self.day_after(-1),
                end: self.day_after(7),
            },
            self.now,
        )
    }

    pub fn now(mut self, day: i64, time: &str) -> Self {
        self.now = Some(self.at_on(day, time));
        self
    }

    fn day_after(&self, days: i64) -> civil::Date {
        self.base.checked_add(jiff::Span::new().days(days)).unwrap()
    }

    fn parse_attendance_event(&self, label: &str, index: usize) -> AttendanceEvent {
        let (day, rest) = match label.strip_prefix('+') {
            Some(r) => {
                let (d, rest) = r.split_once(' ').unwrap();
                (d.parse().unwrap(), rest)
            }
            None => (0, label),
        };
        let (kind, time) = rest.split_once(' ').unwrap();
        AttendanceEvent {
            id: AttendanceEventId(Uuid::from_u128(index as u128 + 1)),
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

fn kind_from(text: &str) -> AttendanceEventKind {
    match text {
        "IN" => AttendanceEventKind::In,
        "OUT" => AttendanceEventKind::Out,
        "BREAK_START" => AttendanceEventKind::BreakStart,
        "BREAK_END" => AttendanceEventKind::BreakEnd,
        "PRIVATE_OUT" => AttendanceEventKind::PrivateOut,
        "PRIVATE_RETURN" => AttendanceEventKind::PrivateReturn,
        "BUSINESS_OUT" => AttendanceEventKind::BusinessOut,
        "BUSINESS_RETURN" => AttendanceEventKind::BusinessReturn,
        other => panic!("unknown attendance_event kind {other}"),
    }
}

impl Scenario {
    pub fn policy(mut self, change: impl FnOnce(&mut PolicyVersion)) -> Self {
        change(&mut self.policy);
        self
    }

    pub fn fte(mut self, numerator: u32, denominator: u32) -> Self {
        self.fte = Fte::new(numerator, denominator).unwrap();
        self
    }

    pub fn bank_opening(mut self, minutes: i64) -> Self {
        self.bank_opening = Minutes(minutes);
        self
    }

    pub fn plan_shifts<const N: usize>(mut self, day: i64, shifts: [(&str, &str); N]) -> Self {
        let date = self.day_after(day);
        let shifts = shifts
            .iter()
            .map(|(s, e)| Shift {
                start: self.at_on(day, s),
                end: self.at_on(day, e),
                break_minutes: None,
            })
            .collect();
        self.plans.push((
            'A',
            DayPlan {
                date,
                day_type: DayType::Work,
                shifts,
            },
        ));
        self
    }

    pub fn absence_hours(
        mut self,
        behaviour: AbsenceBehaviour,
        day: i64,
        start: &str,
        end_day: i64,
        end: &str,
    ) -> Self {
        let span = AbsenceSpan::Hours {
            start: self.at_on(day, start),
            end: self.at_on(end_day, end),
        };
        let id = AbsenceId(Uuid::from_u128(2_000 + self.absences.len() as u128));
        self.absences.push(Absence {
            id,
            behaviour,
            span,
        });
        self
    }

    pub fn absence_days(mut self, behaviour: AbsenceBehaviour, from: i64, to: i64) -> Self {
        let span = AbsenceSpan::Days(DateRange {
            start: self.day_after(from),
            end: self.day_after(to),
        });
        let id = AbsenceId(Uuid::from_u128(2_000 + self.absences.len() as u128));
        self.absences.push(Absence {
            id,
            behaviour,
            span,
        });
        self
    }

    pub fn approve(self, start: &str, end: &str, category: OffPlanCategory) -> Self {
        let (start, end) = (self.at(start), self.at(end));
        self.correction(CorrectionOp::ApproveOffPlan {
            employment: employment('A'),
            start,
            end,
            category,
        })
    }

    pub fn day(r: &Calculation, date: civil::Date) -> engine::Measures {
        r.days
            .iter()
            .find(|d| d.employment == employment('A') && d.date == date)
            .map(|d| d.measures.clone())
            .unwrap_or_default()
    }
}
