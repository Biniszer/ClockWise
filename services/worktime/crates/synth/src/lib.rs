//! Deterministic synthetic facts for benchmarks and loading test databases (D-030, D-036).
//!
//! `generate(seed, person_index, year)` always returns the same person, whatever the order of calls or
//! the number of threads: every person has its own random stream derived from the seed and the index.
//! Synthetic data only — never personal or production data (D-030).

use engine::{
    Absence, AbsenceBehaviour, AbsenceId, AbsenceSpan, AttendanceEvent, AttendanceEventId,
    AttendanceEventKind, BankAtPeriodEnd, DateRange, DayPlan, DayType, Employment, EmploymentId,
    Fte, FullTimeNorm, Minutes, OvertimeDestination, Percent, PeriodDefinition, PersonInput,
    PolicyVersion, Shift, Temporal, UnpaidBreakWithoutAttendanceEvent, UnreturnedDayOff,
    WorkingTimeSystem,
};
use jiff::civil::{self, Weekday};
use jiff::tz::TimeZone;
use jiff::{Timestamp, ToSpan};
use uuid::Uuid;

/// Default seed of the benchmark, printed in its report.
pub const DEFAULT_SEED: u64 = 0x000C_10C4_715E;

/// Distribution parameters (core §5, D-030), in one place.
mod params {
    /// Share of people with two employments, in per mille.
    pub const TWO_EMPLOYMENTS: u64 = 50;
    /// Policy mix in per mille: basic, then equivalent, the rest interrupted.
    pub const BASIC: u64 = 700;
    pub const EQUIVALENT: u64 = 200;
    /// Share of people on night shifts (basic system), in per mille.
    pub const NIGHT_SHIFT: u64 = 100;
    /// Share of quarterly settlement periods, in per mille (the rest monthly).
    pub const QUARTERLY: u64 = 300;
    /// Per working day, in per mille: break recorded, private exit, business exit.
    pub const BREAK: u64 = 600;
    pub const PRIVATE_EXIT: u64 = 50;
    pub const BUSINESS_EXIT: u64 = 30;
    /// Record errors per working day, in per mille: forgotten Out, accidental double In.
    pub const MISSING_OUT: u64 = 10;
    pub const DOUBLE_IN: u64 = 10;
    /// Share of people recording remotely sometimes, and how often they do, in per mille.
    pub const REMOTE_PEOPLE: u64 = 100;
    pub const REMOTE_DAY: u64 = 200;
    /// Annual leave days and blocks.
    pub const LEAVE_DAYS: (u64, u64) = (20, 26);
    pub const LEAVE_BLOCKS: (u64, u64) = (2, 3);
    /// Share of people with sick leave and its blocks (days each).
    pub const SICK_PEOPLE: u64 = 300;
    pub const SICK_DAYS: (u64, u64) = (2, 7);
    /// Hourly absences per year.
    pub const HOURLY_ABSENCES: (u64, u64) = (0, 3);
    /// Attendance event jitter around the plan, minutes.
    pub const IN_JITTER: i64 = 10;
    pub const OUT_JITTER: i64 = 15;
}

/// SplitMix64: a tiny, well-mixed generator; enough for synthetic data, no new dependency (D-036).
struct Rng(u64);

impl Rng {
    fn new(seed: u64, person: u64) -> Self {
        Self(seed ^ person.wrapping_mul(0x9E37_79B9_7F4A_7C15))
    }

    fn next(&mut self) -> u64 {
        self.0 = self.0.wrapping_add(0x9E37_79B9_7F4A_7C15);
        let mut z = self.0;
        z = (z ^ (z >> 30)).wrapping_mul(0xBF58_476D_1CE4_E5B9);
        z = (z ^ (z >> 27)).wrapping_mul(0x94D0_49BB_1331_11EB);
        z ^ (z >> 31)
    }

    /// Uniform in `[low, high]`.
    fn range(&mut self, (low, high): (u64, u64)) -> u64 {
        low + self.next() % (high - low + 1)
    }

    /// `true` with probability `per_mille / 1000`.
    fn chance(&mut self, per_mille: u64) -> bool {
        self.next() % 1000 < per_mille
    }

    /// Uniform in `[-max, max]`.
    fn jitter(&mut self, max: i64) -> i64 {
        (self.next() % (2 * max as u64 + 1)) as i64 - max
    }
}

/// Stable id of the person with `person_index`, consistent with the ids [`generate`] gives its facts.
pub fn person_id(person_index: u64) -> engine::PersonId {
    engine::PersonId(Uuid::from_u128(u128::from(person_index) << 64))
}

/// One synthetic person with all facts of `year` (and one day on each side for night shifts).
pub fn generate(seed: u64, person_index: u64, year: i16) -> PersonInput {
    let mut rng = Rng::new(seed, person_index);
    let tz = TimeZone::get("Europe/Warsaw").unwrap_or(TimeZone::UTC);
    let holidays = polish_holidays(year);
    let mut ids = Ids {
        person: person_index,
        next: 0,
    };

    let pattern = pattern(&mut rng);
    let mut employments = vec![employment(
        &mut rng, &mut ids, &tz, year, &holidays, pattern,
    )];
    if rng.chance(params::TWO_EMPLOYMENTS) && pattern.allows_second() {
        employments.push(employment(
            &mut rng,
            &mut ids,
            &tz,
            year,
            &holidays,
            Pattern::Evening,
        ));
    }

    let remote = rng.chance(params::REMOTE_PEOPLE);
    let mut attendance_events = Vec::new();
    for e in &employments {
        for plan in &e.plans {
            let absent = e
                .absences
                .iter()
                .any(|a| matches!(a.span, AbsenceSpan::Days(r) if r.contains(plan.date)));
            if plan.day_type != DayType::Work || absent {
                continue;
            }
            let remote_day = remote && rng.chance(params::REMOTE_DAY);
            for shift in &plan.shifts {
                day_attendance_events(
                    &mut rng,
                    &mut ids,
                    shift,
                    remote_day,
                    &mut attendance_events,
                );
            }
        }
    }

    PersonInput {
        time_zone: tz,
        attendance_events,
        corrections: Vec::new(),
        employments,
        holidays,
    }
}

struct Ids {
    person: u64,
    next: u64,
}

impl Ids {
    /// Unique per person and stable: person index in the high bits, a counter in the low.
    fn next(&mut self) -> Uuid {
        self.next += 1;
        Uuid::from_u128((u128::from(self.person) << 64) | u128::from(self.next))
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum Pattern {
    /// Basic, Mon–Fri, day shift starting at the hour.
    Day(i8),
    /// Basic, Mon–Fri, 22:00–6:00.
    Night,
    /// Equivalent, 12 h, two on two off, day or night.
    Twelve { night: bool },
    /// Interrupted, 6–10 and 14–18 Mon–Fri.
    Split,
    /// Second employment: 17–21 Mon, Wed, Fri.
    Evening,
}

impl Pattern {
    fn allows_second(self) -> bool {
        matches!(self, Self::Day(h) if h <= 8)
    }

    fn system(self) -> WorkingTimeSystem {
        match self {
            Self::Day(_) | Self::Night | Self::Evening => WorkingTimeSystem::Basic,
            Self::Twelve { .. } => WorkingTimeSystem::Equivalent {
                max_daily: Minutes(12 * 60),
            },
            Self::Split => WorkingTimeSystem::Interrupted,
        }
    }

    /// Shifts as (start hour, length in hours) on `date`, or `None` for a day off.
    fn shifts(self, date: civil::Date, index: i64, holiday: bool) -> Option<Vec<(i8, i64)>> {
        let weekday = !matches!(date.weekday(), Weekday::Saturday | Weekday::Sunday) && !holiday;
        match self {
            Self::Day(h) => weekday.then(|| vec![(h, 8)]),
            Self::Night => weekday.then(|| vec![(22, 8)]),
            Self::Twelve { night } => {
                (index % 4 < 2).then(|| vec![(if night { 19 } else { 7 }, 12)])
            }
            Self::Split => weekday.then(|| vec![(6, 4), (14, 4)]),
            Self::Evening => matches!(
                date.weekday(),
                Weekday::Monday | Weekday::Wednesday | Weekday::Friday
            )
            .then(|| vec![(17, 4)])
            .filter(|_| !holiday),
        }
    }
}

fn pattern(rng: &mut Rng) -> Pattern {
    let roll = rng.next() % 1000;
    if roll < params::BASIC {
        if rng.chance(params::NIGHT_SHIFT) {
            Pattern::Night
        } else {
            Pattern::Day([6, 7, 8, 14][(rng.next() % 4) as usize])
        }
    } else if roll < params::BASIC + params::EQUIVALENT {
        Pattern::Twelve {
            night: rng.chance(500),
        }
    } else {
        Pattern::Split
    }
}

fn employment(
    rng: &mut Rng,
    ids: &mut Ids,
    tz: &TimeZone,
    year: i16,
    holidays: &[civil::Date],
    pattern: Pattern,
) -> Employment {
    let start = civil::date(year - 1, 12, 1);
    let first = civil::date(year, 1, 1).saturating_sub(1.day());
    let last = civil::date(year, 12, 31).saturating_add(1.day());
    let days: Vec<civil::Date> =
        std::iter::successors(Some(first), |d| d.checked_add(1.day()).ok())
            .take_while(|d| *d <= last)
            .collect();

    let plans = days
        .iter()
        .enumerate()
        .map(
            |(i, &date)| match pattern.shifts(date, i as i64, holidays.contains(&date)) {
                Some(shifts) => DayPlan {
                    date,
                    day_type: DayType::Work,
                    shifts: shifts
                        .into_iter()
                        .filter_map(|(hour, length)| {
                            let start = at(tz, date, hour, 0)?;
                            Some(Shift {
                                start,
                                end: start + jiff::SignedDuration::from_hours(length),
                                break_minutes: None,
                            })
                        })
                        .collect(),
                },
                None => DayPlan {
                    date,
                    day_type: DayType::DayOff,
                    shifts: Vec::new(),
                },
            },
        )
        .collect::<Vec<_>>();

    let absences = absences(rng, ids, &plans, year);
    let quarterly = rng.chance(params::QUARTERLY);
    Employment {
        id: EmploymentId(ids.next()),
        fte: Temporal::from(
            start,
            if pattern == Pattern::Evening {
                Fte::new(1, 2).unwrap_or(Fte::FULL)
            } else {
                Fte::FULL
            },
        ),
        full_time_norm: Temporal::from(start, FullTimeNorm::default()),
        additional_hours_threshold: Temporal::from(start, Minutes(0)),
        policy: Temporal::from(
            start,
            policy(pattern.system(), if quarterly { 3 } else { 1 }),
        ),
        plans,
        absences,
        time_bank_opening: Minutes(0),
    }
}

fn absences(rng: &mut Rng, ids: &mut Ids, plans: &[DayPlan], year: i16) -> Vec<Absence> {
    let mut out = Vec::new();
    let mut block = |rng: &mut Rng, behaviour, days: u64| {
        let start = civil::date(year, 1, 1).saturating_add((rng.next() % 350) as i64 * 1.day());
        let end = start.saturating_add((days as i64 - 1) * 1.day());
        out.push(Absence {
            id: AbsenceId(Uuid::nil()),
            behaviour,
            span: AbsenceSpan::Days(DateRange { start, end }),
        });
    };
    let leave = rng.range(params::LEAVE_DAYS);
    let blocks = rng.range(params::LEAVE_BLOCKS);
    for _ in 0..blocks {
        block(rng, AbsenceBehaviour::AnnualLeave, leave / blocks);
    }
    if rng.chance(params::SICK_PEOPLE) {
        let days = rng.range(params::SICK_DAYS);
        block(rng, AbsenceBehaviour::Sick, days);
    }
    // Hourly absences cut a planned working day short (D-031).
    for _ in 0..rng.range(params::HOURLY_ABSENCES) {
        let working: Vec<&Shift> = plans.iter().flat_map(|p| &p.shifts).collect();
        if let Some(shift) = working.get((rng.next() % working.len().max(1) as u64) as usize) {
            let start = shift.end - jiff::SignedDuration::from_hours(2);
            out.push(Absence {
                id: AbsenceId(Uuid::nil()),
                behaviour: AbsenceBehaviour::PaidAbsence,
                span: AbsenceSpan::Hours {
                    start,
                    end: shift.end,
                },
            });
        }
    }
    for a in &mut out {
        a.id = AbsenceId(ids.next());
    }
    out
}

fn day_attendance_events(
    rng: &mut Rng,
    ids: &mut Ids,
    shift: &Shift,
    remote: bool,
    out: &mut Vec<AttendanceEvent>,
) {
    let mut attendance_event = |kind, at: Timestamp| {
        out.push(AttendanceEvent {
            id: AttendanceEventId(ids.next()),
            at,
            kind,
            uncertain: false,
            remote,
        });
    };
    let minutes = |m: i64| jiff::SignedDuration::from_mins(m);
    let start = shift.start + minutes(rng.jitter(params::IN_JITTER));
    let end = shift.end + minutes(rng.jitter(params::OUT_JITTER));
    let length = end.duration_since(start).as_mins();

    attendance_event(AttendanceEventKind::In, start);
    if rng.chance(params::DOUBLE_IN) {
        attendance_event(
            AttendanceEventKind::In,
            start + minutes(rng.range((1, 45)) as i64),
        );
    }
    if length >= 6 * 60 && rng.chance(params::BREAK) {
        let at = start + minutes(length / 2);
        attendance_event(AttendanceEventKind::BreakStart, at);
        attendance_event(
            AttendanceEventKind::BreakEnd,
            at + minutes(rng.range((10, 25)) as i64),
        );
    }
    if rng.chance(params::PRIVATE_EXIT) {
        let at = start + minutes(length / 4);
        attendance_event(AttendanceEventKind::PrivateOut, at);
        attendance_event(
            AttendanceEventKind::PrivateReturn,
            at + minutes(rng.range((15, 60)) as i64),
        );
    }
    if rng.chance(params::BUSINESS_EXIT) {
        let at = start + minutes(length * 3 / 4);
        attendance_event(AttendanceEventKind::BusinessOut, at);
        attendance_event(
            AttendanceEventKind::BusinessReturn,
            at + minutes(rng.range((15, 45)) as i64),
        );
    }
    if !rng.chance(params::MISSING_OUT) {
        attendance_event(AttendanceEventKind::Out, end);
    }
}

fn policy(system: WorkingTimeSystem, months: u8) -> PolicyVersion {
    PolicyVersion {
        system,
        period: PeriodDefinition {
            months,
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
    }
}

fn at(tz: &TimeZone, date: civil::Date, hour: i8, minute: i8) -> Option<Timestamp> {
    date.at(hour, minute, 0, 0)
        .to_zoned(tz.clone())
        .ok()
        .map(|z| z.timestamp())
}

/// Public holidays in Poland: fixed dates and the movable ones from Easter.
pub fn polish_holidays(year: i16) -> Vec<civil::Date> {
    let easter = easter(year);
    let mut days: Vec<civil::Date> = [
        (1, 1),
        (1, 6),
        (5, 1),
        (5, 3),
        (8, 15),
        (11, 1),
        (11, 11),
        (12, 24),
        (12, 25),
        (12, 26),
    ]
    .into_iter()
    .map(|(m, d)| civil::date(year, m, d))
    .chain(
        [0, 1, 49, 60]
            .into_iter()
            .map(|offset| easter.saturating_add(offset * 1.day())),
    )
    .collect();
    days.sort();
    days
}

/// Easter Sunday (Gregorian, anonymous algorithm).
fn easter(year: i16) -> civil::Date {
    let y = i32::from(year);
    let (a, b, c) = (y % 19, y / 100, y % 100);
    let (d, e) = (b / 4, b % 4);
    let f = (b + 8) / 25;
    let g = (b - f + 1) / 3;
    let h = (19 * a + b - d - g + 15) % 30;
    let (i, k) = (c / 4, c % 4);
    let l = (32 + 2 * e + 2 * i - h - k) % 7;
    let m = (a + 11 * h + 22 * l) / 451;
    let month = (h + l - 7 * m + 114) / 31;
    let day = (h + l - 7 * m + 114) % 31 + 1;
    civil::date(year, month as i8, day as i8)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn easter_dates() {
        assert_eq!(easter(2026), civil::date(2026, 4, 5));
        assert_eq!(easter(2027), civil::date(2027, 3, 28));
        assert!(polish_holidays(2026).contains(&civil::date(2026, 6, 4))); // Corpus Christi
    }

    #[test]
    fn same_seed_and_index_same_person() {
        assert_eq!(
            generate(DEFAULT_SEED, 7, 2026),
            generate(DEFAULT_SEED, 7, 2026)
        );
        assert_ne!(
            generate(DEFAULT_SEED, 7, 2026),
            generate(DEFAULT_SEED, 8, 2026)
        );
    }

    #[test]
    fn order_and_threads_do_not_matter() {
        let forward: Vec<_> = (0..20).map(|i| generate(DEFAULT_SEED, i, 2026)).collect();
        let backward: Vec<_> = (0..20)
            .rev()
            .map(|i| generate(DEFAULT_SEED, i, 2026))
            .collect();
        let threaded: Vec<_> = (0..20)
            .map(|i| std::thread::spawn(move || generate(DEFAULT_SEED, i, 2026)))
            .map(|h| h.join().unwrap())
            .collect();
        assert!(forward.iter().eq(backward.iter().rev()));
        assert_eq!(forward, threaded);
    }

    #[test]
    fn sample_matches_distributions() {
        let people: Vec<_> = (0..1_000)
            .map(|i| generate(DEFAULT_SEED, i, 2026))
            .collect();
        let two = people.iter().filter(|p| p.employments.len() == 2).count();
        // ~5% of people (only day shifts up to 8:00 can take a second job, so a bit less).
        assert!((15..=70).contains(&two), "two employments: {two}");

        let (mut attendance_events, mut days) = (0usize, 0usize);
        for p in &people {
            attendance_events += p.attendance_events.len();
            let mut dates: Vec<_> = p
                .attendance_events
                .iter()
                .map(|x| p.time_zone.to_datetime(x.at).date())
                .collect();
            dates.dedup();
            days += dates.len();
        }
        let per_day = attendance_events as f64 / days as f64;
        assert!(
            (2.0..=8.0).contains(&per_day),
            "attendance_events per day: {per_day}"
        );
    }

    #[test]
    fn engine_runs_on_generated_people() {
        let range = DateRange {
            start: civil::date(2026, 1, 1),
            end: civil::date(2026, 12, 31),
        };
        for i in 0..1_000 {
            let r = engine::calculate(&generate(DEFAULT_SEED, i, 2026), range);
            assert!(
                !r.issues
                    .iter()
                    .any(|x| x.kind == engine::IssueKind::NoPolicy),
                "person {i}"
            );
        }
    }
}
