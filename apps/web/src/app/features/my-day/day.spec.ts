import { InterruptionKind, Segment } from '../../../api/worktime';
import { elapsed, presence, shiftDay } from './day';

const segment = (over: Partial<Segment>): Segment => ({
  certain: true,
  end: '2026-12-02T10:00:00Z',
  inProgress: false,
  interruptions: [],
  key: 'k',
  start: '2026-12-02T06:02:00Z',
  workDate: '2026-12-02',
  ...over,
});

describe('WB-04 in-progress counter', () => {
  it('counts from the start of the open segment and ticks every second', () => {
    const since = new Date(2026, 11, 2, 6, 2, 0).toISOString();
    expect(elapsed(since, new Date(2026, 11, 2, 8, 15, 30))).toBe('2:13:30');
    expect(elapsed(since, new Date(2026, 11, 2, 8, 15, 31))).toBe('2:13:31');
  });

  it('does not tick for a closed segment', () => {
    expect(presence([segment({ inProgress: false })])).toEqual({ kind: 'off' });
  });
});

describe('presence', () => {
  it('is at work since the earliest open segment', () => {
    expect(
      presence([segment({ inProgress: true, start: '2026-12-02T07:00:00Z' }), segment({ inProgress: true })]),
    ).toEqual({ kind: 'working', since: '2026-12-02T06:02:00Z' });
  });

  it('is on a break when the open segment has an open break', () => {
    const open = {
      kind: InterruptionKind.Break,
      start: '2026-12-02T11:00:00Z',
      end: '2026-12-02T11:10:00Z',
      inProgress: true,
      certain: true,
    };
    expect(presence([segment({ inProgress: true, interruptions: [open] })])).toEqual({
      kind: 'break',
      since: '2026-12-02T11:00:00Z',
    });
  });

  it('stays at work during a business exit and is off during a private one', () => {
    const exit = (kind: InterruptionKind) => [
      { kind, start: '2026-12-02T11:00:00Z', end: '2026-12-02T11:10:00Z', inProgress: true, certain: true },
    ];
    expect(presence([segment({ inProgress: true, interruptions: exit(InterruptionKind.BusinessExit) })]).kind).toBe(
      'working',
    );
    expect(presence([segment({ inProgress: true, interruptions: exit(InterruptionKind.PrivateExit) })]).kind).toBe(
      'off',
    );
  });

  it('moves days across month ends', () => {
    expect(shiftDay('2026-12-31', 1)).toBe('2027-01-01');
    expect(shiftDay('2026-03-01', -1)).toBe('2026-02-28');
  });
});
