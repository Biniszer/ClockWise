use jiff::tz::TimeZone;
use jiff::{SignedDuration, Timestamp, civil};

use crate::model::{
    AbsenceSpan, AttendanceEvent, AttendanceEventKind, Correction, DayType, Employment,
    EmploymentId, PersonInput, PolicyVersion, SuggestionKey,
};
use crate::output::AttendanceEventSuggestion;

#[derive(Debug, Clone, Copy)]
pub(crate) struct PlannedShift {
    pub employment: usize,
    pub date: civil::Date,
    pub start: Timestamp,
    pub end: Timestamp,
}

pub(crate) struct Ctx<'a> {
    pub tz: &'a TimeZone,
    pub employments: &'a [Employment],
    pub corrections: &'a [Correction],
    pub holidays: &'a [civil::Date],
    pub shifts: Vec<PlannedShift>,
    longest: SignedDuration,
}

impl<'a> Ctx<'a> {
    pub fn new(input: &'a PersonInput) -> Self {
        let mut shifts: Vec<PlannedShift> = input
            .employments
            .iter()
            .enumerate()
            .flat_map(|(employment, e)| {
                e.plans
                    .iter()
                    .filter(|p| p.day_type == DayType::Work)
                    .flat_map(move |p| {
                        p.shifts.iter().map(move |s| PlannedShift {
                            employment,
                            date: p.date,
                            start: s.start,
                            end: s.end,
                        })
                    })
            })
            .collect();
        shifts.sort_by_key(|s| (s.start, s.employment));
        let longest = shifts
            .iter()
            .map(|s| s.end.duration_since(s.start))
            .max()
            .unwrap_or_default();
        Self {
            tz: &input.time_zone,
            employments: &input.employments,
            corrections: &input.corrections,
            holidays: &input.holidays,
            shifts,
            longest,
        }
    }

    pub fn local_date(&self, at: Timestamp) -> civil::Date {
        self.tz.to_datetime(at).date()
    }

    pub fn person_policy(&self, date: civil::Date) -> Option<&PolicyVersion> {
        self.employments.first()?.policy.at(date)
    }

    pub fn single_employment(&self) -> Option<EmploymentId> {
        match self.employments {
            [only] => Some(only.id),
            _ => None,
        }
    }

    pub fn near(&self, start: Timestamp, end: Timestamp) -> &[PlannedShift] {
        let from = self
            .shifts
            .partition_point(|s| s.start + self.longest <= start);
        let to = self.shifts.partition_point(|s| s.start < end);
        self.shifts.get(from..to).unwrap_or_default()
    }

    pub fn shifts_on(&self, date: civil::Date) -> impl DoubleEndedIterator<Item = &PlannedShift> {
        self.shifts.iter().filter(move |s| s.date == date)
    }

    pub fn work_date(&self, start: Timestamp, end: Timestamp) -> civil::Date {
        let end = end.max(start + SignedDuration::from_mins(1));
        let mut best: Option<(SignedDuration, civil::Date)> = None;
        for shift in self.near(start, end) {
            let overlap = end.min(shift.end).duration_since(start.max(shift.start));
            if overlap.is_positive() && best.is_none_or(|(b, _)| overlap > b) {
                best = Some((overlap, shift.date));
            }
        }
        best.map_or_else(|| self.local_date(start), |(_, date)| date)
    }

    fn hour_absences(&self) -> impl Iterator<Item = (Timestamp, Timestamp)> + '_ {
        self.employments
            .iter()
            .flat_map(|e| &e.absences)
            .filter_map(|a| match a.span {
                AbsenceSpan::Hours { start, end } => Some((start, end)),
                AbsenceSpan::Days(_) => None,
            })
    }

    pub fn work_absence_covers(&self, at: Timestamp) -> bool {
        let date = self.local_date(at);
        self.employments.iter().flat_map(|e| &e.absences).any(|a| {
            a.behaviour.is_work()
                && match a.span {
                    AbsenceSpan::Hours { start, end } => start <= at && at < end,
                    AbsenceSpan::Days(range) => range.contains(date),
                }
        })
    }

    pub fn suggest_out(
        &self,
        opening: &AttendanceEvent,
        date: civil::Date,
        before: Option<Timestamp>,
    ) -> Option<AttendanceEventSuggestion> {
        let shift = self.shifts_on(date).find(|s| s.end > opening.at)?;
        let at = self
            .hour_absences()
            .map(|(start, _)| start)
            .filter(|&start| start > opening.at)
            .fold(shift.end, Timestamp::min);
        let at = before.map_or(at, |b| at.min(b));
        (at > opening.at).then_some(AttendanceEventSuggestion {
            key: SuggestionKey {
                anchor: opening.id,
                missing: AttendanceEventKind::Out,
            },
            kind: AttendanceEventKind::Out,
            at,
        })
    }

    pub fn suggest_in(
        &self,
        closing: &AttendanceEvent,
        date: civil::Date,
        after: Option<Timestamp>,
    ) -> Option<AttendanceEventSuggestion> {
        let shift = self.shifts_on(date).rev().find(|s| s.start < closing.at)?;
        let at = self
            .hour_absences()
            .map(|(_, end)| end)
            .filter(|&end| end < closing.at)
            .fold(shift.start, Timestamp::max);
        let at = after.map_or(at, |a| at.max(a));
        (at < closing.at).then_some(AttendanceEventSuggestion {
            key: SuggestionKey {
                anchor: closing.id,
                missing: AttendanceEventKind::In,
            },
            kind: AttendanceEventKind::In,
            at,
        })
    }
}
