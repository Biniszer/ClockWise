use std::collections::{BTreeMap, HashMap, HashSet};

use jiff::{SignedDuration, Timestamp, civil};

use crate::ctx::Ctx;
use crate::model::{
    Absence, AbsenceBehaviour, AbsenceSpan, BankAtPeriodEnd, CorrectionOp, DateRange, DayType,
    Employment, EmploymentId, Fte, Minutes, OffPlanCategory, OvertimeDestination, PersonInput,
    PolicyVersion, UnpaidBreakWithoutAttendanceEvent, WorkingTimeSystem,
};
use crate::output::{
    AbsenceKind, DayResult, InterruptionKind, Issue, IssueKind, Measure, Measures, PeriodResult,
    Segment,
};
use crate::spans::{self, Span};
use crate::workday::{self, Piece};

const NIGHT: SignedDuration = SignedDuration::from_hours(8);
const DAY: SignedDuration = SignedDuration::from_hours(24);

pub(crate) struct Output {
    pub days: Vec<DayResult>,
    pub periods: Vec<PeriodResult>,
    pub issues: Vec<Issue>,
}

#[derive(Default)]
struct AbsenceEffect {
    any: bool,
    lowered: Minutes,
    work_equivalent: Vec<Span>,
}

#[derive(Default)]
struct DayExtras {
    countable: Vec<Span>,
    deducted: Minutes,
    day_norm: Minutes,
    bank_out: Minutes,
    compensation_days: i64,
}

pub(crate) fn measure(
    ctx: &Ctx<'_>,
    input: &PersonInput,
    segments: &[Segment],
    range: DateRange,
) -> Output {
    let mut attendance_event_dates = HashSet::new();
    let mut remote_dates = HashSet::new();
    for p in crate::segments::apply_corrections(input, &[]) {
        let date = ctx.local_date(p.at);
        attendance_event_dates.insert(date);
        if p.remote {
            remote_dates.insert(date);
        }
    }
    let mut parts_by: HashMap<(EmploymentId, civil::Date), Vec<&Segment>> = HashMap::new();
    for s in segments {
        if let Some(e) = s.employment {
            parts_by.entry((e, s.work_date)).or_default().push(s);
        }
    }
    let mut shifts_by: HashMap<(usize, civil::Date), Vec<Span>> = HashMap::new();
    for s in &ctx.shifts {
        shifts_by
            .entry((s.employment, s.date))
            .or_default()
            .push((s.start, s.end));
    }

    let mut issues = Vec::new();
    let mut days: BTreeMap<(EmploymentId, civil::Date), Measures> = BTreeMap::new();
    let mut extras: BTreeMap<(EmploymentId, civil::Date), DayExtras> = BTreeMap::new();

    for (index, e) in ctx.employments.iter().enumerate() {
        let plan_types: HashMap<civil::Date, DayType> =
            e.plans.iter().map(|p| (p.date, p.day_type)).collect();
        let mut absences_by: HashMap<civil::Date, Vec<&Absence>> = HashMap::new();
        for a in &e.absences {
            for date in absence_dates(ctx, a, range) {
                absences_by.entry(date).or_default().push(a);
            }
        }
        let mut makeup_available = Minutes::ZERO;
        for date in dates(range) {
            let parts = parts_by.get(&(e.id, date)).map_or(&[][..], Vec::as_slice);
            let plan_type = plan_types.get(&date).copied();
            let mut absences = absences_by.get(&date).cloned().unwrap_or_default();
            absences.sort_by_key(|a| a.id);
            let present = attendance_event_dates.contains(&date);
            if plan_type.is_none() && parts.is_empty() && absences.is_empty() && !present {
                continue;
            }
            let Some(policy) = e.policy.at(date) else {
                issues.push(issue(IssueKind::NoPolicy, date, e.id));
                continue;
            };
            let day = Day {
                ctx,
                e,
                date,
                policy,
                plan_type,
                parts,
                absences: &absences,
                shifts: shifts_by.get(&(index, date)).cloned().unwrap_or_default(),
                remote: remote_dates.contains(&date),
            };
            let (measures, extra) = if policy.system == WorkingTimeSystem::Task {
                day.task(present, &mut issues)
            } else {
                day.hours(&mut makeup_available, &mut issues)
            };
            days.insert((e.id, date), measures);
            extras.insert((e.id, date), extra);
        }
    }

    let bank_in = overtime(ctx, input, &mut days, &extras);
    let periods = periods(ctx, range, &days, &extras, &bank_in);
    let days = days
        .into_iter()
        .map(|((employment, date), measures)| DayResult {
            employment,
            date,
            measures,
        })
        .collect();
    Output {
        days,
        periods,
        issues,
    }
}

struct Day<'a> {
    ctx: &'a Ctx<'a>,
    e: &'a Employment,
    date: civil::Date,
    policy: &'a PolicyVersion,
    plan_type: Option<DayType>,
    parts: &'a [&'a Segment],
    absences: &'a [&'a Absence],
    shifts: Vec<Span>,
    remote: bool,
}

impl Day<'_> {
    fn fte(&self) -> Fte {
        self.e.fte.at(self.date).copied().unwrap_or(Fte::FULL)
    }

    fn full_daily(&self) -> Minutes {
        self.e
            .full_time_norm
            .at(self.date)
            .map_or(Minutes(8 * 60), |n| n.daily)
    }

    fn task(&self, present: bool, issues: &mut Vec<Issue>) -> (Measures, DayExtras) {
        let mut m = Measures::default();
        let mut extra = DayExtras::default();
        if present {
            add(&mut m, Measure::PresenceDays, Minutes(1));
        }
        let absence = self.absence_measures(&self.shifts, &[], &mut m, &mut extra, issues);
        if !present && !absence.any && self.plan_type == Some(DayType::Work) {
            issues.push(issue(IssueKind::NoPresenceOrAbsence, self.date, self.e.id));
        }
        (m, extra)
    }

    fn hours(
        &self,
        makeup_available: &mut Minutes,
        issues: &mut Vec<Issue>,
    ) -> (Measures, DayExtras) {
        let p = self.policy;
        let mut m = Measures::default();
        let mut extra = DayExtras::default();
        let shifts = &self.shifts;

        let presence = spans::normalize(self.parts.iter().map(|s| (s.start, s.end)).collect());
        let of_kind = |kind| -> Vec<Span> {
            spans::normalize(
                self.parts
                    .iter()
                    .flat_map(|s| &s.interruptions)
                    .filter(|i| i.kind == kind)
                    .map(|i| (i.start, i.end))
                    .collect(),
            )
        };
        let private = of_kind(InterruptionKind::PrivateExit);
        let break_spans = of_kind(InterruptionKind::Break);
        add(&mut m, Measure::PresenceGross, spans::total(&presence));
        add(&mut m, Measure::PrivateExits, spans::total(&private));
        add(
            &mut m,
            Measure::BusinessExits,
            spans::total(&of_kind(InterruptionKind::BusinessExit)),
        );
        add(
            &mut m,
            Measure::PresenceNet,
            Minutes(spans::total(&presence).0 - spans::total(&private).0),
        );

        let work = if p.private_exit_counted {
            presence.clone()
        } else {
            spans::subtract(&presence, &private)
        };
        if !p.private_exit_counted {
            *makeup_available = Minutes(makeup_available.0 + spans::total(&private).0);
        }

        let in_plan = spans::intersect(&work, shifts);
        let off_plan = spans::subtract(&work, shifts);
        let approved = |category| -> Vec<Span> {
            let approvals = self.approvals(category);
            spans::intersect(&off_plan, &approvals)
        };
        let overtime = approved(OffPlanCategory::Overtime);
        let makeup_spans = approved(OffPlanCategory::MakeUp);
        let makeup = Minutes(spans::total(&makeup_spans).0.min(makeup_available.0));
        *makeup_available = Minutes(makeup_available.0 - makeup.0);
        let makeup_spans = spans::last(&makeup_spans, makeup);
        let counted_off: Vec<Span> = off_plan
            .iter()
            .copied()
            .filter(|&(s, e)| Minutes::between(s, e) >= p.off_plan_threshold)
            .collect();
        let all_approved = spans::normalize([overtime.clone(), makeup_spans.clone()].concat());
        let unapproved = spans::total(&spans::subtract(&counted_off, &all_approved));
        add(&mut m, Measure::OffPlanUnapproved, unapproved);
        add(&mut m, Measure::MakeUp, makeup);

        let countable = spans::normalize([in_plan.clone(), overtime, makeup_spans].concat());

        let breaks = spans::total(&spans::intersect(&break_spans, &countable));
        let paid = Minutes(breaks.0.min(p.paid_break.0));
        let unpaid = Minutes((breaks.0 - paid.0).min(p.unpaid_break.0));
        let overrun = Minutes(breaks.0 - paid.0 - unpaid.0);
        let mut deducted = Minutes(unpaid.0 + overrun.0);
        if breaks == Minutes::ZERO
            && p.unpaid_break_without_attendance_event
                == UnpaidBreakWithoutAttendanceEvent::DeductPerPlan
            && !in_plan.is_empty()
        {
            deducted = Minutes(p.unpaid_break.0.min(spans::total(&in_plan).0));
        }
        add(&mut m, Measure::PaidBreaks, paid);
        add(&mut m, Measure::BreakOverrun, overrun);

        let absence = self.absence_measures(shifts, &work, &mut m, &mut extra, issues);
        let worked = Minutes(
            spans::total(&countable).0 - deducted.0 + spans::total(&absence.work_equivalent).0,
        );
        add(&mut m, Measure::Worked, worked);
        extra.day_norm = Minutes(
            self.base_norm(shifts)
                .0
                .saturating_sub(absence.lowered.0)
                .max(0),
        );
        add(&mut m, Measure::DayNorm, extra.day_norm);

        let ongoing = self.parts.iter().find(|s| s.in_progress).map(|s| s.end);
        let (late, early) = self.lateness(shifts, &presence, ongoing);
        add(&mut m, Measure::Lateness, late);
        add(&mut m, Measure::EarlyLeave, early);
        if p.system == WorkingTimeSystem::Interrupted {
            add(
                &mut m,
                Measure::InterruptedGap,
                spans::total(&spans::subtract(&gaps(shifts), &presence)),
            );
        }
        add(
            &mut m,
            Measure::Night,
            spans::total(&spans::intersect(&countable, &self.night_windows())),
        );
        add(
            &mut m,
            Measure::SundayHolidayWork,
            spans::total(&spans::intersect(&countable, &self.sunday_windows())),
        );
        if self.plan_type == Some(DayType::DayOff) && !countable.is_empty() {
            add(&mut m, Measure::DayOffWork, spans::total(&countable));
            extra.compensation_days += 1;
        }
        if self.remote && !presence.is_empty() {
            add(&mut m, Measure::RemoteDays, Minutes(1));
        }

        extra.countable = countable;
        extra.deducted = deducted;
        (m, extra)
    }

    fn base_norm(&self, shifts: &[Span]) -> Minutes {
        if self.plan_type != Some(DayType::Work) || shifts.is_empty() {
            return Minutes::ZERO;
        }
        match self.policy.system {
            WorkingTimeSystem::Equivalent { .. } => spans::total(shifts),
            WorkingTimeSystem::Basic | WorkingTimeSystem::Interrupted | WorkingTimeSystem::Task => {
                let fte = self.fte();
                Minutes(
                    self.full_daily().0 * i64::from(fte.numerator()) / i64::from(fte.denominator()),
                )
            }
        }
    }

    fn approvals(&self, category: OffPlanCategory) -> Vec<Span> {
        let id = self.e.id;
        spans::normalize(
            self.ctx_corrections()
                .filter_map(|op| match *op {
                    CorrectionOp::ApproveOffPlan {
                        employment,
                        start,
                        end,
                        category: c,
                    } if employment == id && c == category => Some((start, end)),
                    _ => None,
                })
                .collect(),
        )
    }

    fn ctx_corrections(&self) -> impl Iterator<Item = &CorrectionOp> {
        self.ctx.corrections.iter().map(|c| &c.op)
    }

    fn absence_measures(
        &self,
        shifts: &[Span],
        work: &[Span],
        m: &mut Measures,
        extra: &mut DayExtras,
        issues: &mut Vec<Issue>,
    ) -> AbsenceEffect {
        let mut effect = AbsenceEffect::default();
        let mut work_equivalent = Vec::new();
        for a in self.absences {
            let (minutes, covered) = self.absence_on_day(a, shifts);
            if minutes > Minutes::ZERO {
                effect.any = true;
                add(m, Measure::Absence(kind(a.behaviour)), minutes);
            }
            let whole_day = matches!(a.span, AbsenceSpan::Days(_));
            match a.behaviour {
                AbsenceBehaviour::WorkEquivalent => match covered {
                    Some(c) => work_equivalent.extend(spans::subtract(&c, work)),
                    None if work.is_empty() => {
                        let start = midnight(self.ctx, self.date).unwrap_or(Timestamp::UNIX_EPOCH);
                        work_equivalent.push((start, start + minutes.duration()));
                    }
                    None => {}
                },
                AbsenceBehaviour::Unexcused => {}
                AbsenceBehaviour::DayOffCompensation { .. } => {
                    effect.lowered = Minutes::MAX;
                    extra.compensation_days -= 1;
                }
                AbsenceBehaviour::AnnualLeave
                | AbsenceBehaviour::PaidAbsence
                | AbsenceBehaviour::Sick
                | AbsenceBehaviour::UnpaidAbsence
                | AbsenceBehaviour::TimeOffOvertime1To1
                | AbsenceBehaviour::TimeOffOvertime1To1_5 => {
                    let lowered = if whole_day { Minutes::MAX } else { minutes };
                    effect.lowered = Minutes(effect.lowered.0.saturating_add(lowered.0));
                    extra.bank_out.0 += match a.behaviour {
                        AbsenceBehaviour::TimeOffOvertime1To1 => minutes.0,
                        AbsenceBehaviour::TimeOffOvertime1To1_5 => minutes.0 * 2 / 3,
                        _ => 0,
                    };
                }
            }
            if !a.behaviour.is_work() {
                for part in self.parts {
                    let overlaps = match a.span {
                        AbsenceSpan::Days(_) => true,
                        AbsenceSpan::Hours { start, end } => part.start < end && start < part.end,
                    };
                    if overlaps {
                        let kind = IssueKind::AbsenceOverlap {
                            segment: part.key,
                            absence: a.id,
                        };
                        issues.push(issue(kind, self.date, self.e.id));
                    }
                }
            }
        }
        effect.work_equivalent = spans::normalize(work_equivalent);
        effect
    }

    fn absence_on_day(&self, a: &Absence, shifts: &[Span]) -> (Minutes, Option<Vec<Span>>) {
        let covered: Vec<Span> = match a.span {
            AbsenceSpan::Days(_) if !shifts.is_empty() => shifts.to_vec(),
            AbsenceSpan::Days(_) => {
                if a.behaviour.is_work() {
                    let fte = self.fte();
                    let norm = self.full_daily().0 * i64::from(fte.numerator())
                        / i64::from(fte.denominator());
                    return (Minutes(norm), None);
                }
                return (Minutes::ZERO, Some(Vec::new()));
            }
            AbsenceSpan::Hours { start, end } => {
                let day = match (
                    midnight(self.ctx, self.date),
                    next_midnight(self.ctx, self.date),
                ) {
                    (Some(s), Some(e)) => vec![(s, e)],
                    _ => Vec::new(),
                };
                let window = if shifts.is_empty() {
                    day
                } else {
                    shifts.to_vec()
                };
                spans::intersect(&[(start, end)], &window)
            }
        };
        (spans::total(&covered), Some(covered))
    }

    fn lateness(
        &self,
        shifts: &[Span],
        presence: &[Span],
        ongoing: Option<Timestamp>,
    ) -> (Minutes, Minutes) {
        let away: Vec<Span> = self
            .absences
            .iter()
            .filter_map(|a| match a.span {
                AbsenceSpan::Hours { start, end } => Some((start, end)),
                AbsenceSpan::Days(_) => None,
            })
            .collect();
        let away = spans::normalize(away);
        let (mut late, mut early) = (0, 0);
        for &shift in shifts {
            let expected = spans::subtract(&[shift], &away);
            let (Some(&(from, _)), Some(&(_, until))) = (expected.first(), expected.last()) else {
                continue;
            };
            let worked = spans::intersect(presence, &[shift]);
            let (Some(&(first, _)), Some(&(_, last))) = (worked.first(), worked.last()) else {
                continue;
            };
            let l = Minutes::between(from, first);
            if l > self.policy.lateness_tolerance {
                late += l.0;
            }
            if ongoing != Some(last) {
                early += Minutes::between(last, until).0.max(0);
            }
        }
        (Minutes(late), Minutes(early))
    }

    fn night_windows(&self) -> Vec<Span> {
        self.windows(self.policy.night_start, NIGHT, |_| true)
    }

    fn sunday_windows(&self) -> Vec<Span> {
        let holidays = &self.ctx.holidays;
        self.windows(self.policy.sunday_holiday_start, DAY, |d| {
            d.weekday() == jiff::civil::Weekday::Sunday || holidays.contains(&d)
        })
    }

    fn windows(
        &self,
        start: civil::Time,
        length: SignedDuration,
        on: impl Fn(civil::Date) -> bool,
    ) -> Vec<Span> {
        (-1..=1)
            .filter_map(|offset| self.date.checked_add(jiff::Span::new().days(offset)).ok())
            .filter(|d| on(*d))
            .filter_map(|d| self.ctx.tz.to_timestamp(d.to_datetime(start)).ok())
            .map(|t| (t, t + length))
            .collect()
    }
}

fn overtime(
    ctx: &Ctx<'_>,
    input: &PersonInput,
    days: &mut BTreeMap<(EmploymentId, civil::Date), Measures>,
    extras: &BTreeMap<(EmploymentId, civil::Date), DayExtras>,
) -> BTreeMap<(EmploymentId, civil::Date), Minutes> {
    let pieces: Vec<Piece> = extras
        .iter()
        .flat_map(|(&(employment, work_date), x)| {
            x.countable.iter().map(move |&(start, end)| Piece {
                employment,
                work_date,
                start,
                end,
            })
        })
        .collect();
    let mut bank_in = BTreeMap::new();
    for wd in workday::working_days(ctx, &pieces) {
        let key = (wd.employment, wd.work_date);
        let Some(e) = ctx.employments.iter().find(|e| e.id == wd.employment) else {
            continue;
        };
        let Some(policy) = e.policy.at(wd.work_date) else {
            continue;
        };
        if policy.system == WorkingTimeSystem::Task {
            continue;
        }
        let extra = extras.get(&key);
        let worked = Minutes(spans::total(&wd.pieces).0 - extra.map_or(0, |x| x.deducted.0));
        let norm = extra.map_or(Minutes::ZERO, |x| x.day_norm);
        let fte = e.fte.at(wd.work_date).copied().unwrap_or(Fte::FULL);
        let full = e
            .full_time_norm
            .at(wd.work_date)
            .map_or(Minutes(8 * 60), |n| n.daily);
        let limit = if fte == Fte::FULL || fte.numerator() == fte.denominator() {
            norm
        } else {
            norm.max(full)
        };
        let additional = Minutes((worked.0.min(limit.0) - norm.0).max(0));
        let overtime = Minutes((worked.0 - limit.0).max(0));
        if overtime == Minutes::ZERO && additional == Minutes::ZERO {
            continue;
        }

        let last = spans::last(&spans::normalize(wd.pieces.clone()), overtime);
        let higher_windows = higher_supplement_windows(ctx, e, policy, &last);
        let higher = spans::total(&spans::intersect(&last, &higher_windows));
        let measures = days.entry(key).or_default();
        add(measures, Measure::AdditionalHours, additional);
        add(measures, Measure::OvertimeDailyHigher, higher);
        add(
            measures,
            Measure::OvertimeDailyLower,
            Minutes(overtime.0 - higher.0),
        );

        let destination = input
            .corrections
            .iter()
            .find_map(|c| match c.op {
                CorrectionOp::SetOvertimeDestination {
                    employment,
                    date,
                    destination,
                } if employment == wd.employment && date == wd.work_date => Some(destination),
                _ => None,
            })
            .unwrap_or(policy.overtime_default);
        if destination == OvertimeDestination::Bank {
            bank_in.insert(key, overtime);
        }
    }
    bank_in
}

fn higher_supplement_windows(
    ctx: &Ctx<'_>,
    e: &Employment,
    policy: &PolicyVersion,
    overtime: &[Span],
) -> Vec<Span> {
    let (Some(first), Some(last)) = (overtime.first(), overtime.last()) else {
        return Vec::new();
    };
    let from = ctx
        .local_date(first.0)
        .saturating_sub(jiff::Span::new().days(1));
    let to = ctx.local_date(last.1);
    let mut windows = Vec::new();
    let mut d = from;
    while d <= to {
        let plan = e.plans.iter().find(|p| p.date == d).map(|p| p.day_type);
        if let Ok(t) = ctx.tz.to_timestamp(d.to_datetime(policy.night_start)) {
            windows.push((t, t + NIGHT));
        }
        let sunday = d.weekday() == jiff::civil::Weekday::Sunday || ctx.holidays.contains(&d);
        let compensation = e.absences.iter().any(|a| {
            matches!(a.behaviour, AbsenceBehaviour::DayOffCompensation { .. })
                && matches!(a.span, AbsenceSpan::Days(r) if r.contains(d))
        });
        if ((sunday && plan != Some(DayType::Work)) || compensation)
            && let Ok(t) = ctx
                .tz
                .to_timestamp(d.to_datetime(policy.sunday_holiday_start))
        {
            windows.push((t, t + DAY));
        }
        d = d.saturating_add(jiff::Span::new().days(1));
    }
    spans::normalize(windows)
}

fn periods(
    ctx: &Ctx<'_>,
    range: DateRange,
    days: &BTreeMap<(EmploymentId, civil::Date), Measures>,
    extras: &BTreeMap<(EmploymentId, civil::Date), DayExtras>,
    bank_in: &BTreeMap<(EmploymentId, civil::Date), Minutes>,
) -> Vec<PeriodResult> {
    let mut out = Vec::new();
    for e in ctx.employments {
        let mut balance = e.time_bank_opening;
        for period in settlement_periods(e, range) {
            let mut m = Measures::default();
            let mut compensation = 0;
            for ((id, date), day) in days.range((e.id, period.start)..=(e.id, period.end)) {
                debug_assert_eq!(*id, e.id);
                for (&measure, &value) in &day.0 {
                    add(&mut m, measure, value);
                }
                if let Some(x) = extras.get(&(e.id, *date)) {
                    balance = Minutes(balance.0 - x.bank_out.0);
                    compensation += x.compensation_days;
                }
                if let Some(v) = bank_in.get(&(e.id, *date)) {
                    balance = Minutes(balance.0 + v.0);
                }
            }
            for c in ctx.corrections {
                if let CorrectionOp::AdjustPeriod {
                    employment,
                    date,
                    measure,
                    minutes,
                } = c.op
                    && employment == e.id
                    && period.start <= date
                    && date <= period.end
                {
                    if measure == Measure::TimeBankBalance {
                        balance = Minutes(balance.0 + minutes.0);
                    } else {
                        add(&mut m, measure, minutes);
                    }
                }
            }
            let lowered = absences_lowering_norm(e, period, days);
            let norm = Minutes((period_norm(e, period, ctx.holidays).0 - lowered).max(0));
            add(&mut m, Measure::PeriodNorm, norm);
            let daily =
                m.get(Measure::OvertimeDailyLower).0 + m.get(Measure::OvertimeDailyHigher).0;
            let weekly = Minutes((m.get(Measure::Worked).0 - norm.0 - daily).max(0));
            add(&mut m, Measure::OvertimeWeeklyAvg, weekly);
            add(
                &mut m,
                Measure::CompensatoryDaysDue,
                Minutes(compensation.max(0)),
            );
            m.0.insert(Measure::TimeBankBalance, balance);
            if balance.0 > 0
                && e.policy
                    .at(period.end)
                    .is_some_and(|p| p.bank_at_period_end == BankAtPeriodEnd::Payout)
            {
                m.0.insert(Measure::TimeBankPayout, balance);
                balance = Minutes::ZERO;
            }
            out.push(PeriodResult {
                employment: e.id,
                period,
                partial: !(range.start <= period.start && period.end <= range.end),
                measures: m,
            });
        }
    }
    out
}

pub fn settlement_periods(e: &Employment, range: DateRange) -> Vec<DateRange> {
    let mut windows: Vec<(civil::Date, Option<civil::Date>, (u8, u8))> = Vec::new();
    let mut versions: Vec<_> = e.policy.0.iter().collect();
    versions.sort_by_key(|v| v.from);
    for v in versions {
        let def = (
            v.value.period.months.max(1),
            v.value.period.anchor_month.clamp(1, 12),
        );
        match windows.last_mut() {
            Some(last) if last.2 == def => last.1 = v.until,
            _ => windows.push((v.from, v.until, def)),
        }
    }
    let mut out = Vec::new();
    for (from, until, (months, anchor)) in windows {
        let mut cursor = from;
        loop {
            if cursor > range.end || until.is_some_and(|u| cursor > u) {
                break;
            }
            let start = aligned_start(cursor, months, anchor);
            let next = start.saturating_add(jiff::Span::new().months(i64::from(months)));
            let end = next.saturating_sub(jiff::Span::new().days(1));
            let end = until.map_or(end, |u| end.min(u));
            let period = DateRange { start: cursor, end };
            if period.end >= range.start {
                out.push(period);
            }
            cursor = next;
        }
    }
    out
}

fn aligned_start(date: civil::Date, months: u8, anchor: u8) -> civil::Date {
    let index = i32::from(date.year()) * 12 + i32::from(date.month()) - 1;
    let offset = (index - (i32::from(anchor) - 1)).rem_euclid(i32::from(months));
    let start = index - offset;
    civil::date(
        (start.div_euclid(12)) as i16,
        (start.rem_euclid(12) + 1) as i8,
        1,
    )
}

#[must_use]
pub fn period_norm(e: &Employment, period: DateRange, holidays: &[civil::Date]) -> Minutes {
    let norm = e
        .full_time_norm
        .at(period.start)
        .copied()
        .unwrap_or_default();
    let fte = e.fte.at(period.start).copied().unwrap_or(Fte::FULL);
    let all: Vec<civil::Date> = dates(period).collect();
    let weeks = (all.len() / 7) as i64;
    let rest = all[(weeks as usize * 7)..]
        .iter()
        .filter(|d| {
            !matches!(
                d.weekday(),
                jiff::civil::Weekday::Saturday | jiff::civil::Weekday::Sunday
            )
        })
        .count() as i64;
    let holidays = all
        .iter()
        .filter(|d| holidays.contains(d) && d.weekday() != jiff::civil::Weekday::Sunday)
        .count() as i64;
    let full = norm.weekly.0 * weeks + norm.daily.0 * (rest - holidays);
    Minutes((full * i64::from(fte.numerator()) / i64::from(fte.denominator())).max(0))
}

fn absences_lowering_norm(
    e: &Employment,
    period: DateRange,
    days: &BTreeMap<(EmploymentId, civil::Date), Measures>,
) -> i64 {
    days.range((e.id, period.start)..=(e.id, period.end))
        .map(|(_, m)| {
            m.0.iter()
                .filter(|(k, _)| matches!(k, Measure::Absence(kind) if lowers_norm(*kind)))
                .map(|(_, v)| v.0)
                .sum::<i64>()
        })
        .sum()
}

fn lowers_norm(kind: AbsenceKind) -> bool {
    !matches!(
        kind,
        AbsenceKind::Unexcused | AbsenceKind::WorkEquivalent | AbsenceKind::DayOffCompensation
    )
}

fn kind(b: AbsenceBehaviour) -> AbsenceKind {
    match b {
        AbsenceBehaviour::AnnualLeave => AbsenceKind::AnnualLeave,
        AbsenceBehaviour::PaidAbsence => AbsenceKind::PaidAbsence,
        AbsenceBehaviour::Sick => AbsenceKind::Sick,
        AbsenceBehaviour::UnpaidAbsence => AbsenceKind::UnpaidAbsence,
        AbsenceBehaviour::Unexcused => AbsenceKind::Unexcused,
        AbsenceBehaviour::TimeOffOvertime1To1 => AbsenceKind::TimeOffOvertime1To1,
        AbsenceBehaviour::TimeOffOvertime1To1_5 => AbsenceKind::TimeOffOvertime1To1_5,
        AbsenceBehaviour::DayOffCompensation { .. } => AbsenceKind::DayOffCompensation,
        AbsenceBehaviour::WorkEquivalent => AbsenceKind::WorkEquivalent,
    }
}

fn gaps(shifts: &[Span]) -> Vec<Span> {
    shifts
        .windows(2)
        .map(|w| (w[0].1, w[1].0))
        .filter(|(s, e)| s < e)
        .collect()
}

fn absence_dates(ctx: &Ctx<'_>, a: &Absence, range: DateRange) -> Vec<civil::Date> {
    let (from, to) = match a.span {
        AbsenceSpan::Days(r) => (r.start, r.end),
        AbsenceSpan::Hours { start, end } => (ctx.local_date(start), ctx.local_date(end)),
    };
    let window = DateRange {
        start: from.max(range.start),
        end: to.min(range.end),
    };
    if window.start > window.end {
        return Vec::new();
    }
    dates(window).filter(|&d| touches(ctx, a, d)).collect()
}

fn touches(ctx: &Ctx<'_>, a: &Absence, date: civil::Date) -> bool {
    match a.span {
        AbsenceSpan::Days(r) => r.contains(date),
        AbsenceSpan::Hours { start, end } => {
            match (midnight(ctx, date), next_midnight(ctx, date)) {
                (Some(s), Some(e)) => start < e && s < end,
                _ => false,
            }
        }
    }
}

fn midnight(ctx: &Ctx<'_>, date: civil::Date) -> Option<Timestamp> {
    ctx.tz.to_timestamp(date.into()).ok()
}

fn next_midnight(ctx: &Ctx<'_>, date: civil::Date) -> Option<Timestamp> {
    midnight(ctx, date.checked_add(jiff::Span::new().days(1)).ok()?)
}

fn dates(range: DateRange) -> impl Iterator<Item = civil::Date> {
    std::iter::successors(Some(range.start), |d| {
        d.checked_add(jiff::Span::new().days(1)).ok()
    })
    .take_while(move |d| *d <= range.end)
}

fn add(m: &mut Measures, measure: Measure, value: Minutes) {
    if value != Minutes::ZERO {
        let v = m.0.entry(measure).or_default();
        *v = Minutes(v.0 + value.0);
    }
}

fn issue(kind: IssueKind, date: civil::Date, employment: EmploymentId) -> Issue {
    Issue {
        kind,
        date,
        employment: Some(employment),
        blocks_closing: true,
    }
}
