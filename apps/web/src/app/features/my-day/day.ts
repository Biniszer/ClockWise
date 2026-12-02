import { InjectionToken } from '@angular/core';

import { Calculation, InterruptionKind, Segment } from '../../../api/worktime';

export type Presence = { kind: 'working'; since: string } | { kind: 'break'; since: string } | { kind: 'off' };

export const CLOCK = new InjectionToken<() => Date>('CLOCK', { providedIn: 'root', factory: () => () => new Date() });

export function isoDay(date: Date): string {
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}`;
}

export function shiftDay(day: string, days: number): string {
  const [year, month, date] = day.split('-').map(Number);
  return isoDay(new Date(year, month - 1, date + days));
}

export function presence(segments: readonly Segment[]): Presence {
  const open = segments.filter((s) => s.inProgress);
  const earliest = (starts: string[]) => starts.reduce((a, b) => (Date.parse(a) <= Date.parse(b) ? a : b));
  const working = open.filter((s) =>
    s.interruptions.every((i) => !i.inProgress || i.kind === InterruptionKind.BusinessExit),
  );
  if (working.length > 0) {
    return { kind: 'working', since: earliest(working.map((s) => s.start)) };
  }
  const breaks = open.flatMap((s) => s.interruptions.filter((i) => i.inProgress && i.kind === InterruptionKind.Break));
  if (breaks.length > 0) {
    return { kind: 'break', since: earliest(breaks.map((i) => i.start)) };
  }
  return { kind: 'off' };
}

export function elapsed(since: string, now: Date): string {
  const seconds = Math.max(0, Math.floor((now.getTime() - Date.parse(since)) / 1000));
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${Math.floor(seconds / 3600)}:${pad(Math.floor(seconds / 60) % 60)}:${pad(seconds % 60)}`;
}

export interface DayMeasures {
  worked: number;
  offPlan: number;
  overtime: number;
  balance: number;
}

export function dayMeasures(calculation: Calculation, day: string): DayMeasures {
  const sum = (key: string) =>
    calculation.days.filter((d) => d.date === day).reduce((total, d) => total + (d.measures[key] ?? 0), 0);
  const worked = sum('worked');
  return {
    worked,
    offPlan: sum('off_plan_unapproved'),
    overtime: sum('overtime_daily_lower') + sum('overtime_daily_higher'),
    balance: worked - sum('day_norm'),
  };
}

export function issueCodes(calculation: Calculation, day: string): string[] {
  return calculation.issues.filter((i) => i.date === day).map((i) => i.code as string);
}
