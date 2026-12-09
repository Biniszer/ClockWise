use std::collections::{BTreeMap, BTreeSet, HashMap};

use jiff::{SignedDuration, Timestamp, civil};

use crate::ctx::Ctx;
use crate::model::{CorrectionOp, EmploymentId, Minutes, PersonInput};
use crate::output::{Issue, IssueKind, Measure, Segment};

const WORKING_DAY: SignedDuration = SignedDuration::from_hours(24);
const DAILY_REST: SignedDuration = SignedDuration::from_hours(11);
const WEEKLY_REST: SignedDuration = SignedDuration::from_hours(35);

#[derive(Debug, Clone, PartialEq, Eq)]
pub(crate) struct WorkingDay {
    pub employment: EmploymentId,
    pub work_date: civil::Date,
    pub start: Timestamp,
    pub end: Timestamp,
    pub flexible: bool,
    pub pieces: Vec<(Timestamp, Timestamp)>,
}

impl WorkingDay {
    #[cfg(test)]
    pub fn worked(&self) -> Minutes {
        Minutes(
            self.pieces
                .iter()
                .map(|(s, e)| Minutes::between(*s, *e).0)
                .sum(),
        )
    }
}

#[derive(Debug, Clone, Copy)]
pub(crate) struct Piece {
    pub employment: EmploymentId,
    pub work_date: civil::Date,
    pub start: Timestamp,
    pub end: Timestamp,
}

pub(crate) fn pieces(segments: &[Segment]) -> Vec<Piece> {
    segments
        .iter()
        .filter_map(|s| {
            s.employment.map(|employment| Piece {
                employment,
                work_date: s.work_date,
                start: s.start,
                end: s.end,
            })
        })
        .collect()
}

pub(crate) fn working_days(ctx: &Ctx<'_>, pieces: &[Piece]) -> Vec<WorkingDay> {
    let mut starts: BTreeMap<(EmploymentId, civil::Date), Timestamp> = BTreeMap::new();
    for shift in &ctx.shifts {
        let key = (ctx.employments[shift.employment].id, shift.date);
        starts
            .entry(key)
            .and_modify(|t| *t = (*t).min(shift.start))
            .or_insert(shift.start);
    }
    let planned: BTreeSet<_> = starts.keys().copied().collect();
    for s in pieces {
        let e = s.employment;
        if !planned.contains(&(e, s.work_date)) {
            starts
                .entry((e, s.work_date))
                .and_modify(|t| *t = (*t).min(s.start))
                .or_insert(s.start);
        }
    }

    let mut days: Vec<WorkingDay> = starts
        .into_iter()
        .map(|((employment, work_date), start)| WorkingDay {
            employment,
            work_date,
            start,
            end: start + WORKING_DAY,
            flexible: ctx
                .employments
                .iter()
                .find(|e| e.id == employment)
                .and_then(|e| e.policy.at(work_date))
                .is_some_and(|p| p.flexible_time),
            pieces: Vec::new(),
        })
        .collect();
    days.sort_by_key(|d| (d.employment, d.start));

    let own_index: HashMap<(EmploymentId, civil::Date), usize> = days
        .iter()
        .enumerate()
        .map(|(i, d)| ((d.employment, d.work_date), i))
        .collect();
    for s in pieces {
        let employment = s.employment;
        let own = own_index.get(&(employment, s.work_date)).copied();
        let lo = days.partition_point(|d| d.employment < employment);
        let hi = days.partition_point(|d| d.employment <= employment);
        let mut t = s.start;
        while t < s.end {
            let (index, until) = if own.is_some_and(|i| days[i].flexible) {
                (own, s.end)
            } else {
                elapsed_in(days.get(lo..hi).unwrap_or_default(), lo, t, own)
            };
            let end = until.min(s.end);
            if let Some(i) = index {
                days[i].pieces.push((t, end));
            }
            t = end;
        }
    }
    days.retain(|d| !d.pieces.is_empty());
    days
}

fn elapsed_in(
    mine: &[WorkingDay],
    offset: usize,
    t: Timestamp,
    own: Option<usize>,
) -> (Option<usize>, Timestamp) {
    let i = mine.partition_point(|d| d.end <= t);
    if let Some(d) = mine.get(i)
        && d.start <= t
    {
        return (Some(offset + i), d.end);
    }
    let next = mine
        .get(mine.partition_point(|d| d.start <= t))
        .map_or(Timestamp::MAX, |d| d.start);
    (own, next)
}

pub(crate) fn dst_issues(ctx: &Ctx<'_>, input: &PersonInput, days: &[WorkingDay]) -> Vec<Issue> {
    days.iter()
        .filter(|d| ctx.tz.to_offset(d.start) != ctx.tz.to_offset(d.end))
        .filter(|d| {
            !input.corrections.iter().any(|c| {
                c.op == CorrectionOp::AcceptDstWarning {
                    employment: d.employment,
                    working_day_start: d.start,
                }
            })
        })
        .map(|d| Issue {
            kind: IssueKind::DstWorkingDay {
                working_day_start: d.start,
            },
            date: d.work_date,
            employment: Some(d.employment),
            blocks_closing: true,
        })
        .collect()
}

pub(crate) fn rest_measures(
    ctx: &Ctx<'_>,
    segments: &[Segment],
) -> BTreeMap<(EmploymentId, civil::Date), Vec<(Measure, Minutes)>> {
    let mut work: Vec<&Segment> = segments.iter().filter(|s| s.employment.is_some()).collect();
    work.sort_by_key(|s| s.start);
    let mut out: BTreeMap<(EmploymentId, civil::Date), Vec<(Measure, Minutes)>> = BTreeMap::new();
    let mut add = |s: &Segment, measure: Measure, short: SignedDuration| {
        if let Some(e) = s.employment {
            let value = Minutes(short.as_mins());
            let entry = out.entry((e, s.work_date)).or_default();
            match entry.iter_mut().find(|(m, _)| *m == measure) {
                Some((_, v)) => *v = (*v).max(value),
                None => entry.push((measure, value)),
            }
        }
    };

    for pair in work.windows(2) {
        let (before, after) = (pair[0], pair[1]);
        let rest = after.start.duration_since(before.end);
        if before.work_date != after.work_date && !rest.is_negative() && rest < DAILY_REST {
            add(before, Measure::DailyRestViolation, DAILY_REST - rest);
        }
    }

    let mut weeks: Vec<civil::Date> = work
        .iter()
        .map(|s| week_start(ctx.local_date(s.start)))
        .collect();
    weeks.dedup();
    for week in weeks {
        let (Some(from), Some(to)) = (
            midnight(ctx, week),
            midnight(ctx, week.saturating_add(jiff::Span::new().days(7))),
        ) else {
            continue;
        };
        let inside: Vec<&&Segment> = work
            .iter()
            .filter(|s| s.start < to && from < s.end)
            .collect();
        let Some(last) = inside.last() else { continue };
        let mut longest = SignedDuration::ZERO;
        let mut free_from = from;
        for s in &inside {
            longest = longest.max(s.start.max(from).duration_since(free_from));
            free_from = free_from.max(s.end);
        }
        longest = longest.max(to.duration_since(free_from.min(to)));
        if longest < WEEKLY_REST {
            add(last, Measure::WeeklyRestViolation, WEEKLY_REST - longest);
        }
    }
    out
}

fn week_start(date: civil::Date) -> civil::Date {
    let back = i64::from(date.weekday().to_monday_zero_offset());
    date.saturating_sub(jiff::Span::new().days(back))
}

fn midnight(ctx: &Ctx<'_>, date: civil::Date) -> Option<Timestamp> {
    ctx.tz.to_timestamp(date.into()).ok()
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::model::{AttendanceEventId, PersonInput, SegmentKey};
    use crate::model::{DayPlan, DayType, Employment, Fte, FullTimeNorm, Shift, Temporal};
    use jiff::tz::TimeZone;
    use uuid::Uuid;

    fn tz() -> TimeZone {
        TimeZone::get("Europe/Warsaw").unwrap()
    }

    fn at(date: civil::Date, time: &str) -> Timestamp {
        date.to_datetime(time.parse().unwrap())
            .to_zoned_datetime(tz())
            .unwrap()
            .timestamp()
    }

    fn day(n: i8) -> civil::Date {
        civil::date(2026, 3, n)
    }

    fn input(plans: Vec<DayPlan>) -> PersonInput {
        PersonInput {
            time_zone: tz(),
            attendance_events: Vec::new(),
            corrections: Vec::new(),
            employments: vec![Employment {
                id: EmploymentId(Uuid::from_u128(1)),
                fte: Temporal::from(day(1), Fte::FULL),
                full_time_norm: Temporal::from(day(1), FullTimeNorm::default()),
                additional_hours_threshold: Temporal::from(day(1), None),
                policy: Temporal(Vec::new()),
                plans,
                absences: Vec::new(),
                time_bank_opening: Minutes(0),
            }],
            holidays: Vec::new(),
        }
    }

    fn plan(date: civil::Date, start: Timestamp, end: Timestamp) -> DayPlan {
        DayPlan {
            date,
            day_type: DayType::Work,
            shifts: vec![Shift {
                start,
                end,
                break_minutes: None,
            }],
        }
    }

    fn segment(date: civil::Date, start: Timestamp, end: Timestamp) -> Segment {
        Segment {
            key: SegmentKey(AttendanceEventId(
                Uuid::from_u128(start.as_second() as u128),
            )),
            employment: Some(EmploymentId(Uuid::from_u128(1))),
            work_date: date,
            start,
            end,
            certain: true,
            interruptions: Vec::new(),
            in_progress: false,
        }
    }

    #[test]
    fn t05_hours_count_in_the_working_day_they_elapsed_in() {
        let (mon, tue) = (day(2), day(3));
        let input = input(vec![
            plan(mon, at(mon, "06:00"), at(mon, "14:00")),
            plan(tue, at(tue, "04:00"), at(tue, "12:00")),
        ]);
        let ctx = Ctx::new(&input);
        let segments = [
            segment(mon, at(mon, "06:00"), at(mon, "14:00")),
            segment(tue, at(tue, "04:00"), at(tue, "12:00")),
        ];
        let days = working_days(&ctx, &pieces(&segments));

        assert_eq!(days[0].work_date, mon);
        assert_eq!(days[0].worked(), Minutes(10 * 60));
        assert_eq!(days[0].pieces[1], (at(tue, "04:00"), at(tue, "06:00")));
        assert_eq!(days[1].work_date, tue);
        assert_eq!(days[1].worked(), Minutes(6 * 60));
    }

    #[test]
    fn t07_night_shift_in_one_working_day() {
        let (mon, tue) = (day(2), day(3));
        let input = input(vec![plan(mon, at(mon, "22:00"), at(tue, "06:00"))]);
        let ctx = Ctx::new(&input);
        let days = working_days(
            &ctx,
            &pieces(&[segment(mon, at(mon, "22:00"), at(tue, "06:00"))]),
        );

        assert_eq!(days.len(), 1);
        assert_eq!(days[0].work_date, mon);
        assert_eq!(days[0].worked(), Minutes(8 * 60));
    }

    #[test]
    fn t42_working_day_is_24_real_hours_across_dst() {
        let (sat, sun) = (civil::date(2026, 3, 28), civil::date(2026, 3, 29));
        let input = input(vec![plan(sat, at(sat, "22:00"), at(sun, "06:00"))]);
        let ctx = Ctx::new(&input);
        let days = working_days(
            &ctx,
            &pieces(&[segment(sat, at(sat, "22:00"), at(sun, "06:00"))]),
        );

        assert_eq!(days[0].end, at(sun, "23:00"));
        assert_eq!(days[0].worked(), Minutes(7 * 60));
    }

    #[test]
    fn working_day_across_autumn_dst_is_25_clock_hours() {
        let (sat, sun) = (civil::date(2026, 10, 24), civil::date(2026, 10, 25));
        let input = input(vec![plan(sat, at(sat, "22:00"), at(sun, "06:00"))]);
        let ctx = Ctx::new(&input);
        let days = working_days(
            &ctx,
            &pieces(&[segment(sat, at(sat, "22:00"), at(sun, "06:00"))]),
        );

        assert_eq!(days[0].end, at(sun, "21:00"));
        assert_eq!(days[0].worked(), Minutes(9 * 60));
        assert_eq!(dst_issues(&ctx, &input, &days).len(), 1);
    }

    #[test]
    fn flexible_time_keeps_work_in_its_own_day() {
        let (mon, tue) = (day(2), day(3));
        let mut input = input(vec![
            plan(mon, at(mon, "06:00"), at(mon, "14:00")),
            plan(tue, at(tue, "04:00"), at(tue, "12:00")),
        ]);
        input.employments[0].policy = Temporal::from(day(1), flexible_policy());
        let ctx = Ctx::new(&input);
        let segments = [
            segment(mon, at(mon, "06:00"), at(mon, "14:00")),
            segment(tue, at(tue, "04:00"), at(tue, "12:00")),
        ];
        let days = working_days(&ctx, &pieces(&segments));

        assert_eq!(days[0].worked(), Minutes(8 * 60));
        assert_eq!(days[1].worked(), Minutes(8 * 60));
    }

    fn flexible_policy() -> crate::model::PolicyVersion {
        use crate::model::*;
        PolicyVersion {
            system: WorkingTimeSystem::Basic,
            period: PeriodDefinition {
                months: 1,
                anchor_month: 1,
            },
            flexible_time: true,
            off_plan_threshold: Minutes(0),
            lateness_tolerance: Minutes(0),
            duplicate_merge_threshold: Minutes(0),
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
}
