import { Calculation, PeriodResult } from '../../../api/worktime';

export type DayKind = 'work' | 'off' | 'absence';

export interface CalendarDay {
  date: string;
  kind: DayKind;
  worked: number;
  norm: number;
  problem: boolean;
  inPeriod: boolean;
}

export const SUMMARY = [
  'period_norm',
  'worked',
  'overtime_daily_lower',
  'overtime_daily_higher',
  'overtime_weekly_avg',
  'night',
  'sunday_holiday_work',
  'make_up',
  'time_bank_balance',
  'compensatory_days_due',
] as const;

export function periodsOn(calculation: Calculation | undefined): PeriodResult[] {
  return calculation?.periods ?? [];
}

export function addDays(day: string, days: number): string {
  const d = new Date(`${day}T00:00:00Z`);
  d.setUTCDate(d.getUTCDate() + days);
  return d.toISOString().slice(0, 10);
}

export function dayKind(measures: Record<string, number>): DayKind {
  if (Object.entries(measures).some(([code, value]) => code.startsWith('absence.') && value > 0)) {
    return 'absence';
  }
  return (measures['day_norm'] ?? 0) > 0 ? 'work' : 'off';
}

export function calendar(calculation: Calculation, period: PeriodResult): CalendarDay[][] {
  const days = new Map(
    calculation.days.filter((d) => d.employmentId === period.employmentId).map((d) => [d.date, d.measures]),
  );
  const problems = new Set(
    calculation.issues
      .filter((i) => i.blocksClosing && (i.employmentId == null || i.employmentId === period.employmentId))
      .map((i) => i.date),
  );
  const weekday = (day: string) => (new Date(`${day}T00:00:00Z`).getUTCDay() + 6) % 7;
  const first = addDays(period.start, -weekday(period.start));
  const last = addDays(period.end, 6 - weekday(period.end));
  const weeks: CalendarDay[][] = [];
  for (let day = first; day <= last; day = addDays(day, 1)) {
    if (weekday(day) === 0) {
      weeks.push([]);
    }
    const measures = days.get(day) ?? {};
    weeks[weeks.length - 1].push({
      date: day,
      kind: dayKind(measures),
      worked: measures['worked'] ?? 0,
      norm: measures['day_norm'] ?? 0,
      problem: problems.has(day),
      inPeriod: day >= period.start && day <= period.end,
    });
  }
  return weeks;
}

export function details(measures: Record<string, number>): [string, number][] {
  const summary = new Set<string>(SUMMARY);
  return Object.entries(measures)
    .filter(([code, value]) => !summary.has(code) && value !== 0)
    .sort(([a], [b]) => a.localeCompare(b));
}

export function blocking(calculation: Calculation, period: PeriodResult): number {
  return calculation.issues.filter(
    (i) =>
      i.blocksClosing &&
      (i.employmentId == null || i.employmentId === period.employmentId) &&
      i.date >= period.start &&
      i.date <= period.end,
  ).length;
}
