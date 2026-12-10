import { Issue } from '../../../api/worktime';
import { atOn, describe as text, opForIssue } from './requests';

describe('requests', () => {
  it('describes operations in words', () => {
    expect(
      text(
        {
          kind: 'add_attendance_event',
          attendanceEvent: { kind: 'out', at: '2026-02-10T13:00:00Z', remote: false },
        } as never,
        'Europe/Warsaw',
      ),
    ).toBe('Add exit at 10.02, 14:00');
    expect(text({ kind: 'cancel_attendance_event', attendanceEvent: 'e' } as never)).toBe('Remove a punch');
  });

  it('turns an issue into a ready request when it can', () => {
    const suggestion = {
      code: 'missing_out',
      suggestion: { key: { anchor: 'a1', missing: 'out' }, at: 'x', kind: 'out' },
    } as unknown as Issue;
    expect(opForIssue(suggestion)).toEqual({ kind: 'accept_suggestion', anchor: 'a1', missing: 'out' });
    expect(opForIssue({ code: 'uncertain_attendance_event', attendanceEvent: 'e1' } as unknown as Issue)).toEqual({
      kind: 'confirm_attendance_event',
      attendanceEvent: 'e1',
    });
    expect(opForIssue({ code: 'extra_in', attendanceEvent: 'e2' } as unknown as Issue)?.kind).toBe(
      'cancel_attendance_event',
    );
    expect(opForIssue({ code: 'no_policy' } as unknown as Issue)).toBeNull();
  });

  it('places a local time of a day in the zone', () => {
    expect(atOn('2026-02-10', '14:00', 'Europe/Warsaw')).toBe('2026-02-10T13:00:00.000Z');
    expect(atOn('2026-07-10', '14:00', 'Europe/Warsaw')).toBe('2026-07-10T12:00:00.000Z');
  });
});

describe('manager operations', () => {
  it('accepts a clock change and describes the overtime destination', () => {
    const op = opForIssue({
      code: 'dst_working_day',
      date: '2026-10-25',
      employmentId: 'e1',
      workingDayStart: '2026-10-25T05:00:00Z',
    } as unknown as Issue);
    expect(op).toEqual({ kind: 'accept_dst_warning', employmentId: 'e1', workingDayStart: '2026-10-25T05:00:00Z' });
    expect(
      text({ kind: 'set_overtime_destination', date: '2026-03-02', destination: 'bank', employmentId: 'e1' } as never),
    ).toBe('Overtime of 2026-03-02 to the time bank');
  });
});
