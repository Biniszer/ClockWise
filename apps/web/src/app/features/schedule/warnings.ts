import { Warning } from '../../../api/schedules';

const texts: Record<string, () => string> = {
  collision: () => $localize`:@@scheduleWarning.collision:collides with another shift`,
  rest_daily: () => $localize`:@@scheduleWarning.restDaily:daily rest under 11 h`,
  rest_weekly: () => $localize`:@@scheduleWarning.restWeekly:weekly rest under 35 h`,
  outside_employment: () => $localize`:@@scheduleWarning.outsideEmployment:outside the employment`,
  unavailable: () => $localize`:@@scheduleWarning.unavailable:the person is not available`,
  absence: () => $localize`:@@scheduleWarning.absence:the person is absent`,
  period_norm: () => $localize`:@@scheduleWarning.periodNorm:hours differ from the period norm`,
  late_publication: () => $localize`:@@scheduleWarning.latePublication:published less than 7 days ahead`,
  holiday_work: () => $localize`:@@scheduleWarning.holidayWork:work on a Sunday or holiday`,
};

export function scheduleWarningText(w: Pick<Warning, 'kind' | 'date'>): string {
  return `${w.date}: ${texts[w.kind]?.() ?? w.kind}`;
}
