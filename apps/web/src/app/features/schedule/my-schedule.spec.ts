import { Absence } from '../../../api/absences';
import { PersonSchedule, Swap } from '../../../api/schedules';
import { calendarDays, swapStep, weekOf } from './my-schedule';

describe('my schedule', () => {
  const schedule = {
    availability: [{ date: '2026-12-22', startTime: '08:00' }],
    swaps: [],
    employments: [
      {
        employmentId: 'e1',
        days: [
          {
            date: '2026-12-21',
            dayType: 'work',
            shifts: [{ start: '06:00', end: '14:00', breakMinutes: 15 }],
            changed: true,
          },
        ],
      },
    ],
  } as unknown as PersonSchedule;
  const absences = [
    { id: 'a', typeId: 't', state: 'approved', from: '2026-12-21', to: '2026-12-23' },
    { id: 'b', typeId: 't', state: 'withdrawn', from: '2026-12-21', to: '2026-12-21' },
  ] as unknown as Absence[];

  it('puts shifts, absences and availability on the days', () => {
    const days = calendarDays(['2026-12-21', '2026-12-22'], schedule, absences);
    expect(days.get('2026-12-21')).toMatchObject({
      published: true,
      entries: [{ shifts: ['06:00–14:00 (15′)'], changed: true }],
    });
    expect(days.get('2026-12-21')?.absences.map((a) => a.id)).toEqual(['a']);
    expect(days.get('2026-12-22')).toMatchObject({ published: false, availability: { startTime: '08:00' } });
  });

  it('lets the partner answer and the requester withdraw; an outdated request only withdraws', () => {
    const swap = (state: string, stale = false) =>
      ({ state, stale, requesterPersonId: 'a', partnerPersonId: 'b' }) as unknown as Swap;
    expect(swapStep(swap('requested'), 'b')).toBe('answer');
    expect(swapStep(swap('requested', true), 'b')).toBe('none');
    expect(swapStep(swap('requested', true), 'a')).toBe('withdraw');
    expect(swapStep(swap('accepted'), 'a')).toBe('withdraw');
    expect(swapStep(swap('approved'), 'a')).toBe('none');
  });

  it('starts weeks on Monday', () => {
    expect(weekOf('2026-12-17')).toEqual([
      '2026-12-14',
      '2026-12-15',
      '2026-12-16',
      '2026-12-17',
      '2026-12-18',
      '2026-12-19',
      '2026-12-20',
    ]);
  });
});
