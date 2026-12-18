import { Day, DayType, GridDay, Shift } from '../../../api/schedules';

export function parseShifts(text: string): Shift[] | null {
  const parts = text
    .split(',')
    .map((p) => p.trim())
    .filter(Boolean);
  const shifts: Shift[] = [];
  for (const p of parts) {
    const m = /^(\d{2}:\d{2})\s*-\s*(\d{2}:\d{2})(?:\s*\/\s*(\d+))?$/.exec(p);
    if (!m) {
      return null;
    }
    shifts.push({ start: m[1], end: m[2], ...(m[3] ? { breakMinutes: Number(m[3]) } : {}) });
  }
  return shifts;
}

export function shiftsText(shifts: readonly Shift[]): string {
  return shifts.map((s) => `${s.start}-${s.end}${s.breakMinutes ? `/${s.breakMinutes}` : ''}`).join(', ');
}

export function dayFrom(dayType: DayType, shiftsInput: string): Day | null {
  if (dayType !== DayType.Work) {
    return { dayType, shifts: [] };
  }
  const shifts = parseShifts(shiftsInput);
  return shifts && shifts.length > 0 ? { dayType, shifts } : null;
}

export interface CellView {
  text: string;
  draft: boolean;
  changed: boolean;
  absent: 'approved' | 'submitted' | null;
  unavailable: boolean;
  busy: boolean;
  warnings: number;
}

export function cellView(d: GridDay | undefined, dayOffText: string, holidayText: string): CellView {
  const day = d?.draft ?? d?.published;
  const text = !day
    ? ''
    : day.shifts.length > 0
      ? shiftsText(day.shifts)
      : day.dayType === DayType.DayOff
        ? dayOffText
        : day.dayType === DayType.SundayHoliday
          ? holidayText
          : '';
  const absences = d?.absences ?? [];
  return {
    text,
    draft: !!d?.draft,
    changed: !!d?.published?.changed,
    absent: absences.some((a) => a.state === 'approved') ? 'approved' : absences.length > 0 ? 'submitted' : null,
    unavailable: !!d?.unavailable,
    busy: (d?.warnings ?? []).some((w) => w.kind === 'collision' && !!w.detail.otherEmploymentId),
    warnings: d?.warnings.length ?? 0,
  };
}

export const cellKey = (employmentId: string, date: string) => `${employmentId}|${date}`;

export function splitKey(key: string): { employmentId: string; date: string } {
  const [employmentId, date] = key.split('|');
  return { employmentId, date };
}

export function monthRange(month: string): { from: string; to: string; dates: string[] } {
  const [y, m] = month.split('-').map(Number);
  const last = new Date(Date.UTC(y, m, 0)).getUTCDate();
  const dates = Array.from({ length: last }, (_, i) => `${month}-${String(i + 1).padStart(2, '0')}`);
  return { from: dates[0], to: dates[dates.length - 1], dates };
}

export function templateDays(text: string): Day[] | null {
  const days: Day[] = [];
  for (const line of text
    .split('\n')
    .map((l) => l.trim())
    .filter(Boolean)) {
    if (/^(off|wolne|-)$/i.test(line)) {
      days.push({ dayType: DayType.DayOff, shifts: [] });
      continue;
    }
    const shifts = parseShifts(line);
    if (!shifts || shifts.length === 0) {
      return null;
    }
    days.push({ dayType: DayType.Work, shifts });
  }
  return days.length > 0 ? days : null;
}
