export const issueTexts: Record<string, () => string> = {
  missing_out: () => $localize`:@@issue.missingOut:Missing exit`,
  missing_in: () => $localize`:@@issue.missingIn:Missing entry`,
  extra_in: () => $localize`:@@issue.extraIn:Extra entry`,
  extra_out: () => $localize`:@@issue.extraOut:Extra exit`,
  open_break: () => $localize`:@@issue.openBreak:Break without return`,
  exit_without_return: () => $localize`:@@issue.exitWithoutReturn:Exit without return`,
  unmatched_attendance_event: () => $localize`:@@issue.unmatched:Punch without a pair`,
  uncertain_attendance_event: () => $localize`:@@issue.uncertainEvent:Punch with an uncertain time`,
  uncertain_segment: () => $localize`:@@issue.uncertainSegment:Uncertain work period`,
  multi_day_pair: () => $localize`:@@issue.multiDayPair:Work period spanning several days`,
  no_presence_or_absence: () => $localize`:@@issue.noPresence:No presence or absence`,
  absence_overlap: () => $localize`:@@issue.absenceOverlap:Presence during an absence`,
  no_policy: () => $localize`:@@issue.noPolicy:No working time policy`,
};

export function hoursAndMinutes(minutes: number): string {
  const sign = minutes < 0 ? '−' : '';
  const total = Math.abs(Math.round(minutes));
  return `${sign}${Math.floor(total / 60)}:${String(total % 60).padStart(2, '0')}`;
}

export function issueText(code: string): string {
  return issueTexts[code]?.() ?? code;
}

export const measureTexts: Record<string, () => string> = {
  period_norm: () => $localize`:@@measure.periodNorm:Period norm`,
  worked: () => $localize`:@@measure.worked:Worked`,
  overtime_daily_lower: () => $localize`:@@measure.overtime50:Daily overtime 50%`,
  overtime_daily_higher: () => $localize`:@@measure.overtime100:Daily overtime 100%`,
  overtime_weekly_avg: () => $localize`:@@measure.overtimeWeekly:Average weekly overtime`,
  night: () => $localize`:@@measure.night:Night work`,
  sunday_holiday_work: () => $localize`:@@measure.sundayHoliday:Sundays and holidays`,
  make_up: () => $localize`:@@measure.makeUp:Make-up time`,
  time_bank_balance: () => $localize`:@@measure.timeBank:Time bank balance`,
  compensatory_days_due: () => $localize`:@@measure.compensatory:Days off due`,
};

export function measureText(code: string): string {
  return measureTexts[code]?.() ?? code;
}

export const stateTexts: Record<string, () => string> = {
  open: () => $localize`:@@period.open:Open`,
  accepted: () => $localize`:@@period.accepted:Accepted`,
  awaiting_hr: () => $localize`:@@period.awaitingHr:Waiting for HR`,
  closed: () => $localize`:@@period.closed:Closed`,
  changed_after_close: () => $localize`:@@period.changedAfterClose:Changed after closing`,
  reopened: () => $localize`:@@period.reopened:Reopened`,
};

export function stateText(state: string): string {
  return stateTexts[state]?.() ?? state;
}
