import { ChangeDetectionStrategy, Component, OnDestroy, computed, effect, inject } from '@angular/core';
import { toSignal } from '@angular/core/rxjs-interop';
import { ButtonModule } from 'primeng/button';
import { MessageModule } from 'primeng/message';
import { interval, map } from 'rxjs';

import { SessionStore } from '../../core/session.store';
import { DayTimeline } from '../../shared/ui/day-timeline';
import { CLOCK, elapsed, isoDay, shiftDay } from './day';
import { MyDayStore } from './my-day.store';

const issueTexts: Record<string, () => string> = {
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

@Component({
  selector: 'cw-my-day',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [ButtonModule, MessageModule, DayTimeline],
  template: `
    <section class="day">
      <header>
        <h1 i18n="@@myDay.title">My day</h1>
        <nav class="switch">
          <p-button
            label="‹"
            [text]="true"
            (onClick)="move(-1)"
            ariaLabel="Previous day"
            i18n-ariaLabel="@@myDay.previous"
          />
          <input
            type="date"
            [value]="store.day()"
            (change)="pick($event)"
            aria-label="Day"
            i18n-aria-label="@@myDay.pick"
          />
          <p-button label="›" [text]="true" (onClick)="move(1)" ariaLabel="Next day" i18n-ariaLabel="@@myDay.next" />
          @if (!store.isToday()) {
            <p-button label="Today" [text]="true" (onClick)="today()" i18n-label="@@myDay.today" />
          }
        </nav>
      </header>

      @if (store.isToday()) {
        <p class="status" data-test="status">{{ status() }}</p>
      }

      @if (store.error()) {
        <p-message severity="error">{{ store.error() }}</p-message>
      } @else if (store.noPolicy()) {
        <p-message severity="warn" data-test="no-policy" i18n="@@myDay.noPolicy"
          >No working time policy is assigned. HR needs to assign one before measures can be calculated.</p-message
        >
      } @else if (store.noEmployment()) {
        <p-message severity="info" data-test="no-employment" i18n="@@myDay.noEmployment"
          >No employment on this day.</p-message
        >
      }

      <cw-day-timeline
        [day]="store.day()"
        [segments]="store.segments()"
        label="Day timeline"
        i18n-label="@@myDay.timeline"
      />

      @if (store.measures(); as m) {
        <dl class="measures">
          <dt i18n="@@measure.worked">Worked</dt>
          <dd>{{ duration(m.worked) }}</dd>
          <dt i18n="@@measure.offPlan">Off-plan</dt>
          <dd>{{ duration(m.offPlan) }}</dd>
          <dt i18n="@@measure.overtime">Overtime</dt>
          <dd>{{ duration(m.overtime) }}</dd>
          <dt i18n="@@measure.balance">Balance against the norm</dt>
          <dd>{{ duration(m.balance) }}</dd>
        </dl>
      }

      @if (store.issues().length > 0) {
        <h2 i18n="@@myDay.issues">Issues</h2>
        <ul class="issues">
          @for (code of store.issues(); track $index) {
            <li>{{ issueText(code) }}</li>
          }
        </ul>
      }
    </section>
  `,
  styles: `
    .day {
      display: grid;
      gap: 1rem;
      max-width: 48rem;
      margin: 0 auto;
      padding: 1rem;
    }
    header {
      display: flex;
      flex-wrap: wrap;
      align-items: center;
      justify-content: space-between;
      gap: 0.5rem;
    }
    h1 {
      margin: 0;
      font-size: 1.5rem;
    }
    .switch {
      display: flex;
      align-items: center;
      gap: 0.25rem;
    }
    .status {
      margin: 0;
      font-size: 1.25rem;
      font-variant-numeric: tabular-nums;
    }
    .measures {
      display: grid;
      grid-template-columns: 1fr auto;
      gap: 0.25rem 1rem;
      margin: 0;
    }
    dd {
      margin: 0;
      text-align: right;
      font-variant-numeric: tabular-nums;
    }
    .issues {
      margin: 0;
      padding-left: 1.25rem;
    }
  `,
})
export class MyDay implements OnDestroy {
  protected readonly store = inject(MyDayStore);
  private readonly session = inject(SessionStore);
  private readonly clock = inject(CLOCK);
  private readonly now = toSignal(interval(1000).pipe(map(() => this.clock())), { initialValue: this.clock() });

  protected readonly status = computed(() => {
    const p = this.store.presence();
    const time = (at: string) =>
      new Date(at).toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit', hour12: false });
    switch (p.kind) {
      case 'working':
        return $localize`:@@status.working:At work since ${time(p.since)}:since: (${elapsed(p.since, this.now())}:elapsed:)`;
      case 'break':
        return $localize`:@@status.break:On a break since ${time(p.since)}:since: (${elapsed(p.since, this.now())}:elapsed:)`;
      default:
        return $localize`:@@status.off:Off work`;
    }
  });

  constructor() {
    effect(() => {
      const person = this.session.person();
      if (person && person.personId !== this.store.personId()) {
        this.store.open(person.personId);
      }
    });
  }

  ngOnDestroy(): void {
    this.store.close();
  }

  protected duration(minutes: number): string {
    return hoursAndMinutes(minutes);
  }

  protected issueText(code: string): string {
    return issueTexts[code]?.() ?? code;
  }

  protected move(days: number): void {
    this.store.setDay(shiftDay(this.store.day(), days));
  }

  protected today(): void {
    this.store.setDay(isoDay(this.clock()));
  }

  protected pick(event: Event): void {
    const value = (event.target as HTMLInputElement).value;
    if (value) {
      this.store.setDay(value);
    }
  }
}
