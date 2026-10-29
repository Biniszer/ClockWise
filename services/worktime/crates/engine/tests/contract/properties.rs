//! Properties of step 1 (brief 06).

use engine::{Correction, CorrectionId, CorrectionOp, Punch, PunchId, PunchKind};
use proptest::prelude::*;
use uuid::Uuid;

use crate::scenario::{Scenario, scenario};

const KINDS: [PunchKind; 8] = [
    PunchKind::In,
    PunchKind::Out,
    PunchKind::PrivateOut,
    PunchKind::PrivateReturn,
    PunchKind::BusinessOut,
    PunchKind::BusinessReturn,
    PunchKind::BreakStart,
    PunchKind::BreakEnd,
];

/// Up to 12 punches a day (core §5) over two days, any kinds.
fn punches() -> impl Strategy<Value = Vec<Punch>> {
    prop::collection::vec((0i64..2 * 24 * 60, 0usize..KINDS.len()), 0..24).prop_map(|raw| {
        let s = scenario();
        raw.into_iter()
            .enumerate()
            .map(|(i, (minute, kind))| Punch {
                id: PunchId(Uuid::from_u128(i as u128 + 1)),
                at: s.at("00:00") + jiff::SignedDuration::from_mins(minute),
                kind: KINDS[kind],
                uncertain: false,
                remote: false,
            })
            .collect()
    })
}

fn with_plan() -> Scenario {
    scenario()
        .plan("06:00", "14:00")
        .plan_on(1, "06:00", "14:00")
}

proptest! {
    #[test]
    fn input_order_does_not_matter(punches in punches(), seed in any::<u64>()) {
        let s = with_plan();
        let mut input = s.input();
        input.punches = punches.clone();
        let expected = s.run_input(&input);

        let mut shuffled = punches;
        let len = shuffled.len().max(1);
        shuffled.rotate_left((seed as usize) % len);
        shuffled.reverse();
        input.punches = shuffled;
        prop_assert_eq!(s.run_input(&input), expected);
    }

    #[test]
    fn cancelling_an_added_punch_restores_the_result(
        punches in punches(),
        minute in 0i64..2 * 24 * 60,
        kind in 0usize..KINDS.len(),
    ) {
        let s = with_plan();
        let mut input = s.input();
        input.punches = punches;
        let before = s.run_input(&input);

        let added = Punch {
            id: PunchId(Uuid::from_u128(10_000)),
            at: scenario().at("00:00") + jiff::SignedDuration::from_mins(minute),
            kind: KINDS[kind],
            uncertain: false,
            remote: false,
        };
        input.corrections = vec![
            Correction { id: CorrectionId(Uuid::from_u128(20_000)), op: CorrectionOp::AddPunch(added) },
            Correction { id: CorrectionId(Uuid::from_u128(20_001)), op: CorrectionOp::CancelPunch(added.id) },
        ];
        prop_assert_eq!(s.run_input(&input), before);
    }
}
