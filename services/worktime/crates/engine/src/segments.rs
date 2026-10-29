//! Pipeline step 1 (D-031): corrections → duplicate merge → pairing → record errors and suggestions.

use std::collections::HashMap;

use jiff::tz::TimeZone;
use jiff::{SignedDuration, Timestamp, civil};

use crate::model::{
    AbsenceSpan, CorrectionOp, DayPlan, DayType, Employment, Minutes, PersonInput, PolicyVersion,
    Punch, PunchId, PunchKind, SegmentKey, SuggestionKey,
};
use crate::output::{Interruption, InterruptionKind, Issue, IssueKind, PunchSuggestion, Segment};

/// A pair longer than this is a record error (D-031).
const MAX_PAIR: SignedDuration = SignedDuration::from_hours(24);

/// Segments and step-1 issues for the whole input; `accepted` are suggestions turned into punches.
pub(crate) fn build(input: &PersonInput, accepted: &[Punch]) -> (Vec<Segment>, Vec<Issue>) {
    // ponytail: first employment only; assignment across employments is brief 07.
    let ctx = Ctx {
        tz: &input.time_zone,
        employment: input.employments.first(),
    };
    let punches = merge_duplicates(&ctx, apply_corrections(input, accepted));
    let mut parser = Parser::new(ctx);
    for p in punches {
        parser.punch(p);
    }
    parser.finish()
}

/// Accepted suggestions from `AcceptSuggestion` corrections whose key is still suggested; a fact that
/// arrived meanwhile wins (D-023).
pub(crate) fn accepted_suggestions(input: &PersonInput, issues: &[Issue]) -> Vec<Punch> {
    input
        .corrections
        .iter()
        .filter_map(|c| match c.op {
            CorrectionOp::AcceptSuggestion(key) => suggestion(issues, key).map(|s| Punch {
                id: PunchId(c.id.0),
                at: s.at,
                kind: s.kind,
                uncertain: false,
                remote: false,
            }),
            _ => None,
        })
        .collect()
}

fn suggestion(issues: &[Issue], key: SuggestionKey) -> Option<PunchSuggestion> {
    issues.iter().find_map(|i| match i.kind {
        IssueKind::MissingOut {
            suggestion: Some(s),
            ..
        }
        | IssueKind::MissingIn {
            suggestion: Some(s),
            ..
        }
        | IssueKind::OpenBreak { suggestion: s, .. }
            if s.key == key =>
        {
            Some(s)
        }
        _ => None,
    })
}

fn apply_corrections(input: &PersonInput, accepted: &[Punch]) -> Vec<Punch> {
    let mut punches = input.punches.clone();
    for c in &input.corrections {
        match c.op {
            CorrectionOp::AddPunch(p) => punches.push(p),
            CorrectionOp::CancelPunch(id) => punches.retain(|p| p.id != id),
            CorrectionOp::ReplacePunch { cancel, add } => {
                punches.retain(|p| p.id != cancel);
                punches.push(add);
            }
            // Later pipeline steps or suggestions (`accepted`).
            CorrectionOp::AssignSegment { .. }
            | CorrectionOp::AcceptSuggestion(_)
            | CorrectionOp::ApproveOffPlan { .. }
            | CorrectionOp::SetOvertimeDestination { .. }
            | CorrectionOp::AcceptDstWarning { .. } => {}
        }
    }
    punches.extend_from_slice(accepted);
    // Input order must not matter.
    punches.sort_by_key(|p| (p.at, p.kind, p.id));
    punches
}

/// Drops a punch repeating the previous kind within the merge threshold; the first one stays (D-023).
fn merge_duplicates(ctx: &Ctx<'_>, punches: Vec<Punch>) -> Vec<Punch> {
    let mut kept: Vec<Punch> = Vec::with_capacity(punches.len());
    for p in punches {
        let threshold = ctx
            .policy(ctx.local_date(p.at))
            .map_or(Minutes::ZERO, |pol| pol.duplicate_merge_threshold);
        let duplicate = kept
            .last()
            .is_some_and(|last| last.kind == p.kind && Minutes::between(last.at, p.at) < threshold);
        if !duplicate {
            kept.push(p);
        }
    }
    kept
}

struct Ctx<'a> {
    tz: &'a TimeZone,
    employment: Option<&'a Employment>,
}

impl Ctx<'_> {
    fn local_date(&self, at: Timestamp) -> civil::Date {
        self.tz.to_datetime(at).date()
    }

    fn policy(&self, date: civil::Date) -> Option<&PolicyVersion> {
        self.employment?.policy.at(date)
    }

    fn work_plan(&self, date: civil::Date) -> Option<&DayPlan> {
        self.employment?
            .plans
            .iter()
            .find(|p| p.date == date && p.day_type == DayType::Work && !p.shifts.is_empty())
    }

    /// Work date per plan: the planned day whose shifts overlap the span most; without a plan the
    /// calendar day of the start (D-031). An instant counts as one minute.
    fn work_date(&self, start: Timestamp, end: Timestamp) -> civil::Date {
        let end = end.max(start + SignedDuration::from_mins(1));
        let mut best: Option<(SignedDuration, civil::Date)> = None;
        for plan in self.employment.map_or(&[][..], |e| &e.plans[..]) {
            for shift in &plan.shifts {
                let overlap = end.min(shift.end).duration_since(start.max(shift.start));
                if overlap.is_positive() && best.is_none_or(|(b, _)| overlap > b) {
                    best = Some((overlap, plan.date));
                }
            }
        }
        best.map_or_else(|| self.local_date(start), |(_, date)| date)
    }

    fn hour_absences(&self) -> impl Iterator<Item = (Timestamp, Timestamp)> + '_ {
        self.employment
            .into_iter()
            .flat_map(|e| &e.absences)
            .filter_map(|a| match a.span {
                AbsenceSpan::Hours { start, end } => Some((start, end)),
                AbsenceSpan::Days(_) => None,
            })
    }

    /// A work-equivalent absence starting at or covering `at` closes an open business exit (D-031).
    fn work_absence_covers(&self, at: Timestamp) -> bool {
        let date = self.local_date(at);
        self.employment
            .into_iter()
            .flat_map(|e| &e.absences)
            .any(|a| {
                a.behaviour.is_work()
                    && match a.span {
                        AbsenceSpan::Hours { start, end } => start <= at && at < end,
                        AbsenceSpan::Days(range) => range.contains(date),
                    }
            })
    }

    /// Missing `Out` = end of the plan, or the start of an absence if earlier (D-023, D-031).
    fn suggest_out(&self, opening: &Punch, date: civil::Date) -> Option<PunchSuggestion> {
        let shift = self
            .work_plan(date)?
            .shifts
            .iter()
            .find(|s| s.end > opening.at)?;
        let at = self
            .hour_absences()
            .map(|(start, _)| start)
            .filter(|&start| start > opening.at)
            .fold(shift.end, Timestamp::min);
        (at > opening.at).then_some(PunchSuggestion {
            key: SuggestionKey {
                anchor: opening.id,
                missing: PunchKind::Out,
            },
            kind: PunchKind::Out,
            at,
        })
    }

    /// Missing `In` = start of the plan, or the end of an absence if later (D-023, D-031).
    fn suggest_in(&self, closing: &Punch, date: civil::Date) -> Option<PunchSuggestion> {
        let shift = self
            .work_plan(date)?
            .shifts
            .iter()
            .rev()
            .find(|s| s.start < closing.at)?;
        let at = self
            .hour_absences()
            .map(|(_, end)| end)
            .filter(|&end| end < closing.at)
            .fold(shift.start, Timestamp::max);
        (at < closing.at).then_some(PunchSuggestion {
            key: SuggestionKey {
                anchor: closing.id,
                missing: PunchKind::In,
            },
            kind: PunchKind::In,
            at,
        })
    }
}

/// A segment between its `In` and the punch (or suggestion) that ends it.
struct OpenSegment {
    first: Punch,
    work_date: civil::Date,
    certain: bool,
    interruptions: Vec<Interruption>,
    sub: Option<(InterruptionKind, Punch)>,
    issues: Vec<IssueKind>,
}

struct Parser<'a> {
    ctx: Ctx<'a>,
    open: Option<OpenSegment>,
    /// Last segment closed by an `Out`, while no `In` followed: a second `Out` extends it.
    last_closed: Option<(usize, PunchId)>,
    segments: Vec<Segment>,
    issues: Vec<Issue>,
    used_breaks: HashMap<civil::Date, Minutes>,
}

impl<'a> Parser<'a> {
    fn new(ctx: Ctx<'a>) -> Self {
        Self {
            ctx,
            open: None,
            last_closed: None,
            segments: Vec::new(),
            issues: Vec::new(),
            used_breaks: HashMap::new(),
        }
    }

    fn punch(&mut self, p: Punch) {
        match p.kind {
            PunchKind::In => self.on_in(p),
            PunchKind::Out => self.on_out(p),
            PunchKind::BreakStart => self.on_exit_start(InterruptionKind::Break, p),
            PunchKind::PrivateOut => self.on_exit_start(InterruptionKind::PrivateExit, p),
            PunchKind::BusinessOut => self.on_exit_start(InterruptionKind::BusinessExit, p),
            PunchKind::BreakEnd => self.on_exit_end(InterruptionKind::Break, p),
            PunchKind::PrivateReturn => self.on_exit_end(InterruptionKind::PrivateExit, p),
            PunchKind::BusinessReturn => self.on_exit_end(InterruptionKind::BusinessExit, p),
        }
    }

    fn on_in(&mut self, p: Punch) {
        let date = self.ctx.work_date(p.at, p.at);
        match &mut self.open {
            // A second `In` the same work date (D-031): keep the first, flag, let the manager pick a fix.
            Some(open) if open.work_date == date => {
                open.certain = false;
                open.issues.push(IssueKind::ExtraIn { punch: p.id });
                return;
            }
            // Another work date: yesterday's `Out` is missing.
            Some(_) => self.close_without_out(),
            None => {}
        }
        self.last_closed = None;
        self.open = Some(OpenSegment {
            first: p,
            work_date: date,
            certain: true,
            interruptions: Vec::new(),
            sub: None,
            issues: Vec::new(),
        });
    }

    fn on_out(&mut self, p: Punch) {
        if let Some(open) = self.open.take() {
            let index = self.close(open, p.at, true);
            self.last_closed = Some((index, p.id));
            return;
        }
        let date = self.ctx.work_date(p.at, p.at);
        if let Some((index, earlier)) = self.last_closed
            && let Some(segment) = self.segments.get_mut(index)
            && segment.work_date == date
        {
            // A second `Out` the same work date (D-031): the segment runs to the last one.
            segment.end = p.at;
            segment.certain = false;
            self.last_closed = Some((index, p.id));
            self.issue(date, IssueKind::ExtraOut { punch: earlier });
            return;
        }
        let suggestion = self.ctx.suggest_in(&p, date);
        self.issue(
            date,
            IssueKind::MissingIn {
                punch: p.id,
                suggestion,
            },
        );
        if let Some(s) = suggestion {
            self.segments.push(Segment {
                key: SegmentKey(p.id),
                employment: self.ctx.employment.map(|e| e.id),
                work_date: date,
                start: s.at,
                end: p.at,
                certain: false,
                interruptions: Vec::new(),
            });
            self.last_closed = Some((self.segments.len() - 1, p.id));
        }
    }

    fn on_exit_start(&mut self, kind: InterruptionKind, p: Punch) {
        let Some(mut open) = self.open.take() else {
            let date = self.ctx.work_date(p.at, p.at);
            self.issue(date, IssueKind::UnmatchedPunch { punch: p.id });
            return;
        };
        if let Some(previous) = open.sub.take() {
            self.resolve_open_exit(&mut open, previous, p.at);
        }
        open.sub = Some((kind, p));
        self.open = Some(open);
    }

    fn on_exit_end(&mut self, kind: InterruptionKind, p: Punch) {
        let Some(open) = &mut self.open else {
            let date = self.ctx.work_date(p.at, p.at);
            self.issue(date, IssueKind::UnmatchedPunch { punch: p.id });
            return;
        };
        match open.sub.take() {
            Some((open_kind, start)) if open_kind == kind => {
                if kind == InterruptionKind::Break {
                    let used = self.used_breaks.entry(open.work_date).or_default();
                    used.0 += Minutes::between(start.at, p.at).0;
                }
                open.interruptions.push(Interruption {
                    kind,
                    start: start.at,
                    end: p.at,
                    certain: true,
                });
            }
            other => {
                open.sub = other;
                open.certain = false;
                open.issues.push(IssueKind::UnmatchedPunch { punch: p.id });
            }
        }
    }

    /// An exit still open when the next punch arrives at `next`.
    fn resolve_open_exit(
        &mut self,
        open: &mut OpenSegment,
        (kind, start): (InterruptionKind, Punch),
        next: Timestamp,
    ) {
        open.certain = false;
        if kind != InterruptionKind::Break {
            // No natural length, so no suggestion (D-031).
            open.issues
                .push(IssueKind::ExitWithoutReturn { punch: start.id });
            return;
        }
        // End = start + remaining daily break limit, clipped to the next punch (D-031).
        let limit = self
            .ctx
            .policy(open.work_date)
            .map_or(Minutes::ZERO, PolicyVersion::break_limit);
        let used = self.used_breaks.entry(open.work_date).or_default();
        let remaining = Minutes((limit.0 - used.0).max(0));
        let at = (start.at + remaining.duration()).min(next);
        used.0 += Minutes::between(start.at, at).0;
        open.interruptions.push(Interruption {
            kind,
            start: start.at,
            end: at,
            certain: false,
        });
        open.issues.push(IssueKind::OpenBreak {
            punch: start.id,
            suggestion: PunchSuggestion {
                key: SuggestionKey {
                    anchor: start.id,
                    missing: PunchKind::BreakEnd,
                },
                kind: PunchKind::BreakEnd,
                at,
            },
        });
    }

    /// The open segment has no `Out`: suggest one from the plan, or report the error alone.
    fn close_without_out(&mut self) {
        let Some(mut open) = self.open.take() else {
            return;
        };
        // A business exit closed by a work-equivalent absence ends the segment there (D-031).
        if let Some((InterruptionKind::BusinessExit, exit)) = open.sub
            && self.ctx.work_absence_covers(exit.at)
        {
            open.sub = None;
            self.close(open, exit.at, true);
            return;
        }
        let suggestion = self.ctx.suggest_out(&open.first, open.work_date);
        open.issues.push(IssueKind::MissingOut {
            punch: open.first.id,
            suggestion,
        });
        match suggestion {
            Some(s) => {
                self.close(open, s.at, false);
            }
            None => {
                let date = open.work_date;
                for kind in open.issues {
                    self.issue(date, kind);
                }
            }
        }
    }

    fn close(&mut self, mut open: OpenSegment, end: Timestamp, end_is_fact: bool) -> usize {
        if let Some(sub) = open.sub.take() {
            self.resolve_open_exit(&mut open, sub, end);
        }
        let start = open.first.at;
        let date = self.ctx.work_date(start, end);
        let key = SegmentKey(open.first.id);
        if end.duration_since(start) > MAX_PAIR {
            open.certain = false;
            open.issues.push(IssueKind::MultiDayPair { segment: key });
        }
        for kind in open.issues {
            self.issue(date, kind);
        }
        self.segments.push(Segment {
            key,
            employment: self.ctx.employment.map(|e| e.id),
            work_date: date,
            start,
            end,
            certain: open.certain && end_is_fact,
            interruptions: open.interruptions,
        });
        self.segments.len() - 1
    }

    fn issue(&mut self, date: civil::Date, kind: IssueKind) {
        self.issues.push(Issue {
            kind,
            date,
            employment: self.ctx.employment.map(|e| e.id),
            // Every step-1 record error and suggestion blocks closing (D-023, D-031).
            blocks_closing: true,
        });
    }

    fn finish(mut self) -> (Vec<Segment>, Vec<Issue>) {
        self.close_without_out();
        self.segments.sort_by_key(|s| s.start);
        (self.segments, self.issues)
    }
}
