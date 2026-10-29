//! Pipeline step 2: segments → employments and work dates (D-005, D-031).
//!
//! Ordered rules; the first decisive one wins: plan the segment lies in → extension of exactly one
//! shift → nearest plan → tie (employment started earlier). Plan or single extension = certain.

use std::collections::HashMap;

use jiff::{Timestamp, civil};

use crate::ctx::{Ctx, PlannedShift};
use crate::model::{CorrectionOp, EmploymentId, PersonInput, SegmentKey};
use crate::output::{Interruption, Issue, IssueKind, Segment};

/// One piece of a segment going to one employment.
#[derive(Debug, Clone, Copy)]
struct Part {
    start: Timestamp,
    end: Timestamp,
    employment: usize,
    date: civil::Date,
    certain: bool,
}

/// Splits segments into parts per employment and work date; uncertain parts block closing until an
/// `AssignSegment` correction.
pub(crate) fn assign(
    ctx: &Ctx<'_>,
    input: &PersonInput,
    segments: Vec<Segment>,
) -> (Vec<Segment>, Vec<Issue>) {
    let mut issues = overlapping_plans(ctx);
    if ctx.employments.is_empty() {
        return (segments, issues);
    }
    let corrected: HashMap<SegmentKey, usize> = input
        .corrections
        .iter()
        .filter_map(|c| match c.op {
            CorrectionOp::AssignSegment {
                segment,
                employment,
            } => ctx
                .employments
                .iter()
                .position(|e| e.id == employment)
                .map(|i| (segment, i)),
            _ => None,
        })
        .collect();

    let mut out = Vec::with_capacity(segments.len());
    for segment in segments {
        let mut parts = parts(ctx, &segment);
        if let Some(&employment) = corrected.get(&segment.key) {
            for part in parts.iter_mut().filter(|p| !p.certain) {
                part.employment = employment;
                part.certain = true;
            }
        }
        let parts = merge_adjacent(parts);
        if let Some(uncertain) = parts.iter().find(|p| !p.certain) {
            issues.push(Issue {
                kind: IssueKind::UncertainSegment {
                    segment: segment.key,
                },
                date: uncertain.date,
                employment: Some(ctx.employments[uncertain.employment].id),
                blocks_closing: true,
            });
        }
        for part in parts {
            out.push(Segment {
                key: segment.key,
                employment: Some(ctx.employments[part.employment].id),
                work_date: part.date,
                start: part.start,
                end: part.end,
                certain: segment.certain && part.certain,
                interruptions: clip(&segment.interruptions, part.start, part.end),
            });
        }
    }
    (out, issues)
}

fn parts(ctx: &Ctx<'_>, segment: &Segment) -> Vec<Part> {
    let overlapping: Vec<&PlannedShift> = ctx
        .near(segment.start, segment.end)
        .iter()
        .filter(|s| s.start < segment.end && segment.start < s.end)
        .collect();
    if overlapping.is_empty() {
        return vec![detached(ctx, segment)];
    }

    // A cursor over the segment keeps parts disjoint even if plans overlap (invalid, but no panic).
    let mut parts = Vec::new();
    let mut cursor = segment.start;
    let mut previous: Option<&PlannedShift> = None;
    for shift in overlapping {
        let start = shift.start.clamp(cursor, segment.end);
        if start > cursor {
            parts.push(match previous {
                // Before the first shift: its extension.
                None => part(cursor, start, shift, true),
                // Between two shifts of one employment: still that employment.
                Some(p) if p.employment == shift.employment => part(cursor, start, p, true),
                // Bridge between two employments: uncertain, proposal by the tie rule.
                Some(p) => {
                    let proposed = if earlier(ctx, p.employment, shift.employment) {
                        p
                    } else {
                        shift
                    };
                    part(cursor, start, proposed, false)
                }
            });
        }
        let end = shift.end.clamp(start, segment.end);
        if end > start {
            parts.push(part(start, end, shift, true));
        }
        cursor = cursor.max(end);
        previous = Some(shift);
    }
    if let Some(last) = previous
        && cursor < segment.end
    {
        // After the last shift: its extension.
        parts.push(part(cursor, segment.end, last, true));
    }
    parts
}

fn part(start: Timestamp, end: Timestamp, shift: &PlannedShift, certain: bool) -> Part {
    Part {
        start,
        end,
        employment: shift.employment,
        date: shift.date,
        certain,
    }
}

/// A segment touching no plan: the nearest plan proposes the employment; the work date stays the
/// calendar day of the start (D-031 as clarified 2026-10-29).
fn detached(ctx: &Ctx<'_>, segment: &Segment) -> Part {
    let date = ctx.local_date(segment.start);
    if ctx.employments.len() == 1 {
        return Part {
            start: segment.start,
            end: segment.end,
            employment: 0,
            date,
            certain: true,
        };
    }
    let distance = |s: &PlannedShift| {
        if s.end <= segment.start {
            segment.start.duration_since(s.end)
        } else {
            s.start.duration_since(segment.end)
        }
    };
    let employment = ctx
        .shifts
        .iter()
        .min_by(|a, b| {
            distance(a)
                .cmp(&distance(b))
                .then_with(|| started(ctx, a.employment).cmp(&started(ctx, b.employment)))
        })
        .map_or_else(|| earliest_employment(ctx), |s| s.employment);
    Part {
        start: segment.start,
        end: segment.end,
        employment,
        date,
        certain: false,
    }
}

/// Tie rule: the employment started earlier, then input order (D-005).
fn earlier(ctx: &Ctx<'_>, a: usize, b: usize) -> bool {
    started(ctx, a) <= started(ctx, b)
}

fn started(ctx: &Ctx<'_>, employment: usize) -> (Option<civil::Date>, usize) {
    let from = ctx
        .employments
        .get(employment)
        .and_then(|e| e.fte.0.iter().map(|v| v.from).min());
    (from, employment)
}

fn earliest_employment(ctx: &Ctx<'_>) -> usize {
    (0..ctx.employments.len())
        .min_by_key(|&i| started(ctx, i))
        .unwrap_or_default()
}

fn merge_adjacent(parts: Vec<Part>) -> Vec<Part> {
    let mut merged: Vec<Part> = Vec::with_capacity(parts.len());
    for p in parts {
        match merged.last_mut() {
            Some(last)
                if last.end == p.start
                    && (last.employment, last.date, last.certain)
                        == (p.employment, p.date, p.certain) =>
            {
                last.end = p.end;
            }
            _ => merged.push(p),
        }
    }
    merged
}

fn clip(interruptions: &[Interruption], start: Timestamp, end: Timestamp) -> Vec<Interruption> {
    interruptions
        .iter()
        .filter(|i| i.start < end && start < i.end)
        .map(|i| Interruption {
            start: i.start.max(start),
            end: i.end.min(end),
            ..*i
        })
        .collect()
}

/// Plans of two employments overlapping in time: publication should have refused them (D-026).
fn overlapping_plans(ctx: &Ctx<'_>) -> Vec<Issue> {
    let mut issues = Vec::new();
    let mut latest: Option<&PlannedShift> = None;
    for shift in &ctx.shifts {
        if let Some(l) = latest
            && l.employment != shift.employment
            && shift.start < l.end
        {
            issues.push(Issue {
                kind: IssueKind::OverlappingPlans,
                date: shift.date,
                employment: Some(employment_id(ctx, shift.employment)),
                blocks_closing: true,
            });
        }
        if latest.is_none_or(|l| shift.end > l.end) {
            latest = Some(shift);
        }
    }
    issues
}

fn employment_id(ctx: &Ctx<'_>, index: usize) -> EmploymentId {
    ctx.employments[index].id
}
