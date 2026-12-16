import { TreeNode } from '../../shared/tree';
import { lastDayOfPreviousMonth, rejectionText, withTotals } from './periods';

const counts = (closed: number, open: number) => ({
  open,
  accepted: 0,
  awaitingHr: 0,
  closed,
  changedAfterClose: 0,
  reopened: 0,
  blocked: 0,
  overdue: 0,
});

describe('periods', () => {
  it('sums the counts of the subtree into each department', () => {
    const nodes: TreeNode[] = [
      { id: 'root', name: 'Firma', depth: 0 },
      { id: 'a', name: 'A', depth: 1 },
      { id: 'a1', name: 'A1', depth: 2 },
      { id: 'b', name: 'B', depth: 1 },
    ];
    const totals = withTotals(
      nodes,
      new Map([
        ['root', counts(1, 0)],
        ['a', counts(2, 1)],
        ['a1', counts(0, 3)],
        ['b', counts(4, 0)],
      ]),
    );
    expect(totals.get('a')).toMatchObject({ closed: 2, open: 4 });
    expect(totals.get('root')).toMatchObject({ closed: 7, open: 4 });
    expect(totals.get('a1')).toMatchObject({ closed: 0, open: 3 });
  });

  it('starts on the last closed month', () => {
    expect(lastDayOfPreviousMonth('2026-12-16')).toBe('2026-11-30');
    expect(lastDayOfPreviousMonth('2026-03-05')).toBe('2026-02-28');
  });

  it('explains refusals', () => {
    expect(rejectionText('period_not_ended')).toBe('the period has not ended');
  });
});
