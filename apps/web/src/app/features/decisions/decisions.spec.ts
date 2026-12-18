import { PendingItem } from '../../../api/absences';
import { SwapResult } from '../../../api/schedules';
import { CorrectionRequest } from '../../../api/worktime';
import { bulkable, merge, opDay } from './decisions';

const correction = {
  id: 'c1',
  createdAt: '2026-12-03T08:00:00Z',
  state: 'submitted',
  personId: 'p1',
  reason: 'zapomniałem',
  version: 1,
  op: { kind: 'add_attendance_event', attendanceEvent: { kind: 'in', at: '2026-12-02T07:00:00Z' } },
} as unknown as CorrectionRequest;
const absence = {
  kind: 'request',
  firstName: 'Anna',
  lastName: 'Nowak',
  warnings: [{ code: 'over_pool' }],
  absence: { id: 'a1', personId: 'p2', from: '2026-12-20', to: '2026-12-21', submittedAt: '2026-12-01T10:00:00Z' },
} as unknown as PendingItem;
const swap = {
  warnings: [],
  swap: {
    id: 's1',
    requesterPersonId: 'me',
    partnerPersonId: 'p3',
    requesterDate: '2026-12-22',
    stale: false,
    createdAt: '2026-12-05T10:00:00Z',
  },
} as unknown as SwapResult;

describe('decisions', () => {
  it('merges three kinds oldest first and marks own requests', () => {
    const items = merge([correction], [absence], [swap], new Map([['p1', 'Kowal Jan']]), 'me');
    expect(items.map((i) => i.kind)).toEqual(['absence', 'correction', 'swap']);
    expect(items[1]).toMatchObject({ names: 'Kowal Jan', day: '2026-12-02', own: false });
    expect(items[2].own).toBe(true);
  });

  it('allows bulk approval only without warnings, staleness and own requests', () => {
    const [a, c, s] = merge([correction], [absence], [swap], new Map(), 'me');
    expect([bulkable(a), bulkable(c), bulkable(s)]).toEqual([false, true, false]);
  });

  it('finds the day of a correction', () => {
    expect(opDay({ kind: 'set_overtime_destination', date: '2026-11-30' } as never, '2026-12-01T00:00:00Z')).toBe(
      '2026-11-30',
    );
    expect(opDay({ kind: 'confirm_attendance_event' } as never, '2026-12-01T08:00:00Z')).toBe('2026-12-01');
  });
});
