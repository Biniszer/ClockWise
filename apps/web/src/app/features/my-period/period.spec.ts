import { Calculation, PeriodResult } from '../../../api/worktime';
import { addDays, blocking, calendar, dayKind, details } from './period';

const period: PeriodResult = {
  employmentId: 'e1',
  start: '2026-03-01',
  end: '2026-03-31',
  partial: false,
  measures: {},
};

function calc(): Calculation {
  return {
    segments: [],
    periods: [period],
    days: [
      { employmentId: 'e1', date: '2026-03-02', measures: { day_norm: 480, worked: 500 } },
      { employmentId: 'e1', date: '2026-03-03', measures: { day_norm: 480, 'absence.sick': 480 } },
      { employmentId: 'e2', date: '2026-03-02', measures: { day_norm: 240, worked: 1 } },
    ],
    issues: [
      { code: 'missing_out', date: '2026-03-02', blocksClosing: true, employmentId: 'e1' } as never,
      { code: 'missing_out', date: '2026-04-02', blocksClosing: true, employmentId: 'e1' } as never,
      { code: 'break_overrun', date: '2026-03-04', blocksClosing: false, employmentId: 'e1' } as never,
    ],
  };
}

describe('period', () => {
  it('lays the period out in weeks from Monday', () => {
    const weeks = calendar(calc(), period);
    expect(weeks[0][0].date).toBe('2026-02-23');
    expect(weeks[0][6].date).toBe('2026-03-01');
    expect(weeks.at(-1)?.at(-1)?.date).toBe('2026-04-05');
    expect(weeks.flat().filter((d) => d.inPeriod)).toHaveLength(31);
  });

  it('marks work, absence, worked time and problems of the employment', () => {
    const days = calendar(calc(), period).flat();
    const second = days.find((d) => d.date === '2026-03-02');
    const third = days.find((d) => d.date === '2026-03-03');
    expect(second).toMatchObject({ kind: 'work', worked: 500, norm: 480, problem: true });
    expect(third?.kind).toBe('absence');
    expect(days.find((d) => d.date === '2026-03-04')?.problem).toBe(false);
  });

  it('counts blocking issues inside the period only', () => {
    expect(blocking(calc(), period)).toBe(1);
  });

  it('keeps the rest of the measures for the details', () => {
    expect(details({ worked: 10, night: 0, paid_breaks: 30, 'absence.sick': 480 })).toEqual([
      ['absence.sick', 480],
      ['paid_breaks', 30],
    ]);
  });

  it('knows day kinds and moves days', () => {
    expect([dayKind({}), dayKind({ day_norm: 480 })]).toEqual(['off', 'work']);
    expect([addDays('2026-02-28', 1), addDays('2026-03-01', -1)]).toEqual(['2026-03-01', '2026-02-28']);
  });
});
