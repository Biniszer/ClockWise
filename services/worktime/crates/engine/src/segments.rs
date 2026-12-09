use std::collections::HashMap;

use jiff::{SignedDuration, Timestamp, civil};

use crate::ctx::Ctx;
use crate::model::{
    AttendanceEvent, AttendanceEventId, AttendanceEventKind, CorrectionOp, Minutes, PersonInput,
    PolicyVersion, SegmentKey, SuggestionKey,
};
use crate::output::{
    AttendanceEventSuggestion, Interruption, InterruptionKind, Issue, IssueKind, Segment,
};

const MAX_PAIR: SignedDuration = SignedDuration::from_hours(24);

pub(crate) fn build(
    ctx: &Ctx<'_>,
    input: &PersonInput,
    accepted: &[AttendanceEvent],
    now: Option<Timestamp>,
) -> (Vec<Segment>, Vec<Issue>) {
    let attendance_events = merge_duplicates(ctx, apply_corrections(input, accepted));
    let mut parser = Parser::new(ctx, now);
    for p in attendance_events {
        parser.attendance_event(p);
    }
    parser.finish()
}

pub(crate) fn accepted_suggestions(input: &PersonInput, issues: &[Issue]) -> Vec<AttendanceEvent> {
    input
        .corrections
        .iter()
        .filter_map(|c| match c.op {
            CorrectionOp::AcceptSuggestion(key) => {
                suggestion(issues, key).map(|s| AttendanceEvent {
                    id: AttendanceEventId(c.id.0),
                    at: s.at,
                    kind: s.kind,
                    uncertain: false,
                    remote: false,
                })
            }
            _ => None,
        })
        .collect()
}

fn suggestion(issues: &[Issue], key: SuggestionKey) -> Option<AttendanceEventSuggestion> {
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

pub(crate) fn apply_corrections(
    input: &PersonInput,
    accepted: &[AttendanceEvent],
) -> Vec<AttendanceEvent> {
    let mut attendance_events = input.attendance_events.clone();
    for c in &input.corrections {
        match c.op {
            CorrectionOp::AddAttendanceEvent(p) => attendance_events.push(p),
            CorrectionOp::CancelAttendanceEvent(id) => attendance_events.retain(|p| p.id != id),
            CorrectionOp::ReplaceAttendanceEvent { cancel, add } => {
                attendance_events.retain(|p| p.id != cancel);
                attendance_events.push(add);
            }
            CorrectionOp::ConfirmAttendanceEvent(id) => {
                if let Some(p) = attendance_events.iter_mut().find(|p| p.id == id) {
                    p.uncertain = false;
                }
            }
            CorrectionOp::AssignSegment { .. }
            | CorrectionOp::AcceptSuggestion(_)
            | CorrectionOp::ApproveOffPlan { .. }
            | CorrectionOp::SetOvertimeDestination { .. }
            | CorrectionOp::AcceptDstWarning { .. }
            | CorrectionOp::AdjustPeriod { .. } => {}
        }
    }
    attendance_events.extend_from_slice(accepted);
    attendance_events.sort_by_key(|p| (p.at, p.kind, p.id));
    attendance_events
}

fn merge_duplicates(
    ctx: &Ctx<'_>,
    attendance_events: Vec<AttendanceEvent>,
) -> Vec<AttendanceEvent> {
    let mut kept: Vec<AttendanceEvent> = Vec::with_capacity(attendance_events.len());
    for p in attendance_events {
        let threshold = ctx
            .person_policy(ctx.local_date(p.at))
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

struct OpenSegment {
    first: AttendanceEvent,
    work_date: civil::Date,
    certain: bool,
    interruptions: Vec<Interruption>,
    sub: Option<(InterruptionKind, AttendanceEvent)>,
    issues: Vec<IssueKind>,
}

struct Parser<'a> {
    ctx: &'a Ctx<'a>,
    now: Option<Timestamp>,
    open: Option<OpenSegment>,
    last_closed: Option<(usize, AttendanceEventId)>,
    segments: Vec<Segment>,
    issues: Vec<Issue>,
    used_breaks: HashMap<civil::Date, Minutes>,
}

impl<'a> Parser<'a> {
    fn new(ctx: &'a Ctx<'a>, now: Option<Timestamp>) -> Self {
        Self {
            ctx,
            now,
            open: None,
            last_closed: None,
            segments: Vec::new(),
            issues: Vec::new(),
            used_breaks: HashMap::new(),
        }
    }

    fn attendance_event(&mut self, p: AttendanceEvent) {
        self.dispatch(p);
        if p.uncertain {
            self.mark_uncertain(p);
        }
    }

    fn mark_uncertain(&mut self, p: AttendanceEvent) {
        let kind = IssueKind::UncertainAttendanceEvent {
            attendance_event: p.id,
        };
        if p.kind == AttendanceEventKind::Out {
            if let Some((index, id)) = self.last_closed
                && id == p.id
                && let Some(segment) = self.segments.get_mut(index)
            {
                segment.certain = false;
                let date = segment.work_date;
                self.issue(date, kind);
                return;
            }
        } else if let Some(open) = &mut self.open {
            open.certain = false;
            open.issues.push(kind);
            return;
        }
        let date = self.ctx.work_date(p.at, p.at);
        self.issue(date, kind);
    }

    fn dispatch(&mut self, p: AttendanceEvent) {
        match p.kind {
            AttendanceEventKind::In => self.on_in(p),
            AttendanceEventKind::Out => self.on_out(p),
            AttendanceEventKind::BreakStart => self.on_exit_start(InterruptionKind::Break, p),
            AttendanceEventKind::PrivateOut => self.on_exit_start(InterruptionKind::PrivateExit, p),
            AttendanceEventKind::BusinessOut => {
                self.on_exit_start(InterruptionKind::BusinessExit, p)
            }
            AttendanceEventKind::BreakEnd => self.on_exit_end(InterruptionKind::Break, p),
            AttendanceEventKind::PrivateReturn => {
                self.on_exit_end(InterruptionKind::PrivateExit, p)
            }
            AttendanceEventKind::BusinessReturn => {
                self.on_exit_end(InterruptionKind::BusinessExit, p)
            }
        }
    }

    fn on_in(&mut self, p: AttendanceEvent) {
        let date = self.ctx.work_date(p.at, p.at);
        match &mut self.open {
            Some(open) if open.work_date == date => {
                open.certain = false;
                open.issues.push(IssueKind::ExtraIn {
                    attendance_event: p.id,
                });
                return;
            }
            Some(_) => self.close_without_out(Some(p.at)),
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

    fn on_out(&mut self, p: AttendanceEvent) {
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
            segment.end = p.at;
            segment.certain = false;
            self.last_closed = Some((index, p.id));
            self.issue(
                date,
                IssueKind::ExtraOut {
                    attendance_event: earlier,
                },
            );
            return;
        }
        let previous_end = self.segments.last().map(|s| s.end);
        let suggestion = self.ctx.suggest_in(&p, date, previous_end);
        self.issue(
            date,
            IssueKind::MissingIn {
                attendance_event: p.id,
                suggestion,
            },
        );
        if let Some(s) = suggestion {
            self.segments.push(Segment {
                key: SegmentKey(p.id),
                employment: self.ctx.single_employment(),
                work_date: date,
                start: s.at,
                end: p.at,
                certain: false,
                interruptions: Vec::new(),
                in_progress: false,
            });
            self.last_closed = Some((self.segments.len() - 1, p.id));
        }
    }

    fn on_exit_start(&mut self, kind: InterruptionKind, p: AttendanceEvent) {
        let Some(mut open) = self.open.take() else {
            let date = self.ctx.work_date(p.at, p.at);
            self.issue(
                date,
                IssueKind::UnmatchedAttendanceEvent {
                    attendance_event: p.id,
                },
            );
            return;
        };
        if let Some(previous) = open.sub.take() {
            self.resolve_open_exit(&mut open, previous, p.at);
        }
        open.sub = Some((kind, p));
        self.open = Some(open);
    }

    fn on_exit_end(&mut self, kind: InterruptionKind, p: AttendanceEvent) {
        let Some(open) = &mut self.open else {
            let date = self.ctx.work_date(p.at, p.at);
            self.issue(
                date,
                IssueKind::UnmatchedAttendanceEvent {
                    attendance_event: p.id,
                },
            );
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
                    in_progress: false,
                });
            }
            other => {
                open.sub = other;
                open.certain = false;
                open.issues.push(IssueKind::UnmatchedAttendanceEvent {
                    attendance_event: p.id,
                });
            }
        }
    }

    fn resolve_open_exit(
        &mut self,
        open: &mut OpenSegment,
        (kind, start): (InterruptionKind, AttendanceEvent),
        next: Timestamp,
    ) {
        open.certain = false;
        if kind != InterruptionKind::Break {
            open.issues.push(IssueKind::ExitWithoutReturn {
                attendance_event: start.id,
            });
            return;
        }
        let limit = self
            .ctx
            .person_policy(open.work_date)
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
            in_progress: false,
        });
        open.issues.push(IssueKind::OpenBreak {
            attendance_event: start.id,
            suggestion: AttendanceEventSuggestion {
                key: SuggestionKey {
                    anchor: start.id,
                    missing: AttendanceEventKind::BreakEnd,
                },
                kind: AttendanceEventKind::BreakEnd,
                at,
            },
        });
    }

    fn close_without_out(&mut self, next: Option<Timestamp>) {
        let Some(mut open) = self.open.take() else {
            return;
        };
        if let Some((InterruptionKind::BusinessExit, exit)) = open.sub
            && self.ctx.work_absence_covers(exit.at)
        {
            open.sub = None;
            self.close(open, exit.at, true);
            return;
        }
        let suggestion = self.ctx.suggest_out(&open.first, open.work_date, next);
        open.issues.push(IssueKind::MissingOut {
            attendance_event: open.first.id,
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
            employment: self.ctx.single_employment(),
            work_date: date,
            start,
            end,
            certain: open.certain && end_is_fact,
            interruptions: open.interruptions,
            in_progress: false,
        });
        self.segments.len() - 1
    }

    fn issue(&mut self, date: civil::Date, kind: IssueKind) {
        self.issues.push(Issue {
            kind,
            date,
            employment: self.ctx.single_employment(),
            blocks_closing: true,
        });
    }

    fn close_in_progress(&mut self, now: Timestamp) {
        let Some(mut open) = self.open.take() else {
            return;
        };
        if open.first.at > now || now.duration_since(open.first.at) > MAX_PAIR {
            self.open = Some(open);
            return;
        }
        if let Some((kind, start)) = open.sub.take() {
            if kind == InterruptionKind::Break {
                let used = self.used_breaks.entry(open.work_date).or_default();
                used.0 += Minutes::between(start.at, now).0;
            }
            open.interruptions.push(Interruption {
                kind,
                start: start.at,
                end: now,
                certain: true,
                in_progress: true,
            });
        }
        let index = self.close(open, now, true);
        if let Some(segment) = self.segments.get_mut(index) {
            segment.in_progress = true;
        }
    }

    fn finish(mut self) -> (Vec<Segment>, Vec<Issue>) {
        if let Some(now) = self.now {
            self.close_in_progress(now);
        }
        self.close_without_out(None);
        self.segments.sort_by_key(|s| s.start);
        (self.segments, self.issues)
    }
}
