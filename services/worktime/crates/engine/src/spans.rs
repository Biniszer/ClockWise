//! Time spans as sorted, disjoint `[start, end)` lists.

use jiff::Timestamp;

use crate::model::Minutes;

pub(crate) type Span = (Timestamp, Timestamp);

/// Sorts and merges overlapping or touching spans; drops empty ones.
pub(crate) fn normalize(mut spans: Vec<Span>) -> Vec<Span> {
    spans.retain(|(s, e)| s < e);
    spans.sort();
    let mut out: Vec<Span> = Vec::with_capacity(spans.len());
    for (s, e) in spans {
        match out.last_mut() {
            Some(last) if s <= last.1 => last.1 = last.1.max(e),
            _ => out.push((s, e)),
        }
    }
    out
}

/// `a ∩ b`.
pub(crate) fn intersect(a: &[Span], b: &[Span]) -> Vec<Span> {
    let mut out = Vec::new();
    for &(s1, e1) in a {
        for &(s2, e2) in b {
            let (s, e) = (s1.max(s2), e1.min(e2));
            if s < e {
                out.push((s, e));
            }
        }
    }
    normalize(out)
}

/// `a − b`.
pub(crate) fn subtract(a: &[Span], b: &[Span]) -> Vec<Span> {
    let mut out = Vec::new();
    for &(start, end) in a {
        let mut cursor = start;
        for &(s, e) in b.iter().filter(|(s, e)| *s < end && start < *e) {
            if s > cursor {
                out.push((cursor, s));
            }
            cursor = cursor.max(e);
        }
        if cursor < end {
            out.push((cursor, end));
        }
    }
    normalize(out)
}

/// Total length.
pub(crate) fn total(spans: &[Span]) -> Minutes {
    Minutes(spans.iter().map(|(s, e)| Minutes::between(*s, *e).0).sum())
}

/// The last `minutes` of the spans (chronologically).
pub(crate) fn last(spans: &[Span], minutes: Minutes) -> Vec<Span> {
    let mut left = minutes.0;
    let mut out = Vec::new();
    for &(s, e) in spans.iter().rev() {
        if left <= 0 {
            break;
        }
        let len = Minutes::between(s, e).0;
        if len <= left {
            out.push((s, e));
            left -= len;
        } else {
            out.push((e - Minutes(left).duration(), e));
            left = 0;
        }
    }
    normalize(out)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn t(m: i64) -> Timestamp {
        Timestamp::UNIX_EPOCH + Minutes(m).duration()
    }

    #[test]
    fn operations() {
        let a = normalize(vec![(t(0), t(10)), (t(5), t(20)), (t(30), t(40))]);
        assert_eq!(a, [(t(0), t(20)), (t(30), t(40))]);
        assert_eq!(
            intersect(&a, &[(t(15), t(35))]),
            [(t(15), t(20)), (t(30), t(35))]
        );
        assert_eq!(
            subtract(&a, &[(t(15), t(35))]),
            [(t(0), t(15)), (t(35), t(40))]
        );
        assert_eq!(total(&a), Minutes(30));
        assert_eq!(last(&a, Minutes(15)), [(t(15), t(20)), (t(30), t(40))]);
    }
}
