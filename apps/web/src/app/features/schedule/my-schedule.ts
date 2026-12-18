import { ChangeDetectionStrategy, Component, DestroyRef, computed, effect, inject, signal } from '@angular/core';
import { rxResource, takeUntilDestroyed, toSignal } from '@angular/core/rxjs-interop';
import { ActivatedRoute } from '@angular/router';
import { ButtonModule } from 'primeng/button';
import { MessageModule } from 'primeng/message';
import { firstValueFrom, map, filter } from 'rxjs';

import { Absence, DefaultService as AbsencesApi } from '../../../api/absences';
import {
  Candidate,
  PersonSchedule,
  DefaultService as SchedulesApi,
  Swap,
  SwapRequestKindEnum,
} from '../../../api/schedules';
import { ChangesService } from '../../core/changes';
import { ApiProblem } from '../../core/problems';
import { SessionStore } from '../../core/session.store';
import { monthWeeks } from '../../shared/ui/year-calendar';
import { addDays } from '../my-period/period';

export interface CalendarDay {
  date: string;
  entries: { employment: number; employmentId: string; dayType: string; shifts: string[]; changed: boolean }[];
  absences: Absence[];
  availability: { startTime?: string; endTime?: string; note?: string } | null;
  published: boolean;
}

export function calendarDays(dates: readonly string[], schedule: PersonSchedule | null, absences: readonly Absence[]) {
  const out = new Map<string, CalendarDay>();
  for (const date of dates) {
    const entries = (schedule?.employments ?? []).flatMap((e, i) =>
      e.days
        .filter((d) => d.date === date)
        .map((d) => ({
          employment: i,
          employmentId: e.employmentId,
          dayType: d.dayType,
          shifts: d.shifts.map((s) => `${s.start}–${s.end}${s.breakMinutes ? ` (${s.breakMinutes}′)` : ''}`),
          changed: d.changed,
        })),
    );
    out.set(date, {
      date,
      entries,
      absences: absences.filter(
        (a) => (a.state === 'approved' || a.state === 'submitted') && a.from <= date && date <= a.to,
      ),
      availability: schedule?.availability.find((a) => a.date === date) ?? null,
      published: entries.length > 0,
    });
  }
  return out;
}

export function swapStep(s: Swap, me: string): 'answer' | 'withdraw' | 'none' {
  if (s.state === 'requested' && s.partnerPersonId === me && !s.stale) {
    return 'answer';
  }
  if ((s.state === 'requested' || s.state === 'accepted') && s.requesterPersonId === me) {
    return 'withdraw';
  }
  return 'none';
}

export function weekOf(date: string): string[] {
  const day = (new Date(`${date}T00:00:00Z`).getUTCDay() + 6) % 7;
  const monday = addDays(date, -day);
  return Array.from({ length: 7 }, (_, i) => addDays(monday, i));
}

const swapStateTexts: Record<string, () => string> = {
  requested: () => $localize`:@@schedule.swapRequested:waits for the colleague`,
  accepted: () => $localize`:@@schedule.swapAccepted:waits for the manager`,
  rejected_by_partner: () => $localize`:@@schedule.swapRejectedByPartner:declined by the colleague`,
  approved: () => $localize`:@@schedule.swapApproved:approved`,
  rejected: () => $localize`:@@schedule.swapRejected:rejected by the manager`,
  withdrawn: () => $localize`:@@schedule.swapWithdrawn:withdrawn`,
};

@Component({
  selector: 'cw-my-schedule',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [ButtonModule, MessageModule],
  styles: `
    :host {
      display: block;
      padding: 1rem;
    }
    .row {
      display: flex;
      flex-wrap: wrap;
      gap: 0.5rem;
      align-items: center;
      margin: 0.5rem 0;
    }
    .grid {
      display: grid;
      grid-template-columns: repeat(7, 1fr);
      gap: 2px;
    }
    .cell {
      min-height: 5rem;
      border: 1px solid var(--cw-track);
      padding: 0.25rem;
      font-size: 0.85rem;
      text-align: left;
      background: none;
      cursor: pointer;
    }
    .cell.selected {
      outline: 2px solid var(--p-primary-color, #4f46e5);
    }
    .head {
      font-weight: 600;
      text-align: center;
    }
    .emp0 {
      color: #1d4ed8;
    }
    .emp1 {
      color: #047857;
    }
    .emp2 {
      color: #b45309;
    }
    .absence {
      background: var(--p-yellow-100, #fef9c3);
      display: block;
    }
    .changed {
      color: var(--p-orange-700, #c2410c);
    }
    .muted {
      color: var(--p-text-muted-color, #6b7280);
    }
    table {
      border-collapse: collapse;
      width: 100%;
    }
    th,
    td {
      text-align: left;
      padding: 0.25rem 0.5rem;
      border-bottom: 1px solid var(--cw-track);
    }
  `,
  template: `
    <h1 i18n="@@schedule.title">Schedule</h1>
    <div class="row">
      <p-button icon="pi pi-chevron-left" [text]="true" (onClick)="move(-1)" data-test="prev" />
      <strong data-test="shown">{{ mode() === 'month' ? month() : weekDays()[0] + ' – ' + weekDays()[6] }}</strong>
      <p-button icon="pi pi-chevron-right" [text]="true" (onClick)="move(1)" data-test="next" />
      <select [value]="mode()" (change)="mode.set($any($event.target).value)" data-test="mode">
        <option value="month" i18n="@@schedule.month">month</option>
        <option value="week" i18n="@@schedule.week">week</option>
      </select>
    </div>
    @if (error(); as e) {
      <p-message severity="error" data-test="error">{{ e }}</p-message>
    }

    <div class="grid" data-test="calendar">
      @for (h of weekdayNames; track h) {
        <div class="head">{{ h }}</div>
      }
      @for (date of shownDates(); track $index) {
        @if (date) {
          @let d = days().get(date);
          <button
            type="button"
            class="cell"
            [class.selected]="date === picked()"
            (click)="pick(date)"
            [attr.data-date]="date"
          >
            <strong>{{ +date.slice(8) }}</strong>
            @for (e of d?.entries ?? []; track e.employmentId) {
              <span class="emp{{ e.employment % 3 }}" [class.changed]="e.changed" style="display: block">
                {{ e.shifts.length ? e.shifts.join(', ') : dayTypeText(e.dayType) }}{{ e.changed ? ' *' : '' }}
              </span>
            }
            @for (a of d?.absences ?? []; track a.id) {
              <span class="absence">{{ a.state === 'submitted' ? '?' : '' }}{{ absenceName(a.typeId) }}</span>
            }
            @if (d?.availability; as av) {
              <span class="muted" style="display: block"
                >✓ {{ av.startTime ?? '' }}{{ av.endTime ? '–' + av.endTime : '' }}</span
              >
            }
          </button>
        } @else {
          <div></div>
        }
      }
    </div>

    @if (picked(); as date) {
      @let d = days().get(date);
      <section data-test="day">
        <h2>{{ date }}</h2>
        @if (!d?.published) {
          @if (own()) {
            <form class="row" (submit)="saveAvailability($event, date)" data-test="availability">
              <span i18n="@@schedule.availability">Available</span>
              <input type="time" name="start" [value]="d?.availability?.startTime ?? ''" />
              <input type="time" name="end" [value]="d?.availability?.endTime ?? ''" />
              <input
                name="note"
                placeholder="Note"
                i18n-placeholder="@@schedule.note"
                [value]="d?.availability?.note ?? ''"
              />
              <p-button type="submit" label="Save" data-test="save-availability" i18n-label="@@schedule.save" />
              @if (d?.availability) {
                <p-button
                  label="Remove"
                  [text]="true"
                  (onClick)="clearAvailability(date)"
                  i18n-label="@@schedule.remove"
                />
              }
            </form>
          }
        } @else {
          <p class="muted" data-test="published" i18n="@@schedule.published">
            The day is published — availability is closed.
          </p>
          @for (e of d?.entries ?? []; track e.employmentId) {
            @if (own() && e.shifts.length) {
              <form class="row" (submit)="requestSwap($event, e.employmentId, date)" data-test="swap">
                <select
                  name="kind"
                  [value]="swapKind()"
                  (change)="swapKind.set($any($event.target).value)"
                  data-test="swap-kind"
                >
                  <option value="swap" i18n="@@schedule.kindSwap">swap with</option>
                  <option value="give" i18n="@@schedule.kindGive">give away to</option>
                </select>
                <select name="partner" required data-test="swap-partner">
                  @for (c of candidates(); track c.employmentId) {
                    <option [value]="c.employmentId">{{ c.lastName }} {{ c.firstName }}</option>
                  }
                </select>
                @if (swapKind() === 'swap') {
                  <input type="date" name="partnerDate" data-test="swap-date" />
                }
                <p-button type="submit" label="Ask" data-test="swap-submit" i18n-label="@@schedule.ask" />
              </form>
            }
          }
        }
      </section>
    }

    <h2 i18n="@@schedule.swaps">Swaps and handovers</h2>
    <table data-test="swaps">
      <tbody>
        @for (s of swaps(); track s.id) {
          <tr [attr.data-test]="'swap-' + s.state">
            <td>{{ s.kind === 'give' ? giveText : swapText }}</td>
            <td>{{ s.requesterDate }}{{ s.partnerDate ? ' ↔ ' + s.partnerDate : '' }}</td>
            <td>
              {{ swapStateText(s.state) }}
              @if (s.stale) {
                <strong class="changed" i18n="@@schedule.stale">outdated</strong>
              }
            </td>
            <td>
              @switch (step(s)) {
                @case ('answer') {
                  <p-button
                    label="Accept"
                    [text]="true"
                    (onClick)="answer(s, true)"
                    data-test="accept"
                    i18n-label="@@schedule.accept"
                  />
                  <p-button
                    label="Decline"
                    [text]="true"
                    severity="danger"
                    (onClick)="answer(s, false)"
                    i18n-label="@@schedule.decline"
                  />
                }
                @case ('withdraw') {
                  <p-button
                    label="Withdraw"
                    [text]="true"
                    (onClick)="withdraw(s)"
                    data-test="withdraw-swap"
                    i18n-label="@@schedule.withdraw"
                  />
                }
              }
            </td>
          </tr>
        } @empty {
          <tr>
            <td class="muted" i18n="@@schedule.noSwaps">No swaps.</td>
          </tr>
        }
      </tbody>
    </table>
  `,
})
export class MySchedule {
  private readonly schedules = inject(SchedulesApi);
  private readonly absencesApi = inject(AbsencesApi);
  private readonly session = inject(SessionStore);
  private readonly params = toSignal(inject(ActivatedRoute).paramMap);
  private readonly today = new Date().toISOString().slice(0, 10);
  readonly weekdayNames = [
    $localize`:@@weekday.mon:Mon`,
    $localize`:@@weekday.tue:Tue`,
    $localize`:@@weekday.wed:Wed`,
    $localize`:@@weekday.thu:Thu`,
    $localize`:@@weekday.fri:Fri`,
    $localize`:@@weekday.sat:Sat`,
    $localize`:@@weekday.sun:Sun`,
  ];
  readonly swapText = $localize`:@@schedule.swap:Swap`;
  readonly giveText = $localize`:@@schedule.give:Handover`;
  readonly mode = signal<'month' | 'week'>('month');
  readonly focus = signal(this.today);
  readonly picked = signal<string | null>(null);
  readonly candidates = signal<Candidate[]>([]);
  readonly swapKind = signal<SwapRequestKindEnum>(SwapRequestKindEnum.Swap);
  readonly error = signal<string | null>(null);
  private readonly version = signal(0);

  readonly personId = computed(() => this.params()?.get('personId') ?? this.session.person()?.personId ?? null);
  readonly own = computed(() => this.personId() === this.session.person()?.personId);
  readonly month = computed(() => this.focus().slice(0, 7));
  readonly weekDays = computed(() => weekOf(this.focus()));
  readonly shownDates = computed<(string | null)[]>(() =>
    this.mode() === 'week'
      ? this.weekDays()
      : monthWeeks(Number(this.month().slice(0, 4)), Number(this.month().slice(5, 7))).flat(),
  );
  private readonly range = computed(() => {
    const dates = this.shownDates().filter((d): d is string => !!d);
    return { from: dates[0], to: dates[dates.length - 1] };
  });
  readonly schedule = rxResource({
    params: () => {
      const id = this.personId();
      return id ? { id, ...this.range(), v: this.version() } : undefined;
    },
    stream: ({ params }) => this.schedules.getPersonSchedule({ personId: params.id, from: params.from, to: params.to }),
  });
  readonly absences = rxResource({
    params: () => {
      const id = this.personId();
      return id ? { id, year: Number(this.range().from.slice(0, 4)), v: this.version() } : undefined;
    },
    stream: ({ params }) =>
      this.absencesApi.getPersonAbsences({ personId: params.id, year: params.year }).pipe(map((a) => a.absences)),
  });
  readonly types = rxResource({
    stream: () => this.absencesApi.listAbsenceTypes().pipe(map((t) => t.types)),
  });
  readonly days = computed(() =>
    calendarDays(
      this.shownDates().filter((d): d is string => !!d),
      this.schedule.hasValue() ? this.schedule.value() : null,
      this.absences.hasValue() ? this.absences.value() : [],
    ),
  );
  readonly swaps = computed(() => (this.schedule.hasValue() ? this.schedule.value().swaps : []));

  constructor() {
    const changes = inject(ChangesService);
    const destroy = inject(DestroyRef);
    effect((cleanup) => {
      const id = this.personId();
      if (!id) {
        return;
      }
      const bump = () => this.version.update((v) => v + 1);
      const subs = [
        changes
          .watch('schedules', [id])
          .pipe(
            filter((e) => e.event === 'changed'),
            takeUntilDestroyed(destroy),
          )
          .subscribe(bump),
        changes
          .watch('absences', [id])
          .pipe(
            filter((e) => e.event === 'changed'),
            takeUntilDestroyed(destroy),
          )
          .subscribe(bump),
      ];
      cleanup(() => subs.forEach((s) => s.unsubscribe()));
    });
  }

  dayTypeText(t: string): string {
    return t === 'work'
      ? ''
      : t === 'day_off'
        ? $localize`:@@schedule.dayOff:day off`
        : $localize`:@@schedule.sundayHoliday:Sunday / holiday`;
  }

  absenceName(id: string): string {
    return (this.types.hasValue() ? this.types.value() : []).find((t) => t.id === id)?.name ?? '';
  }

  swapStateText(s: string): string {
    return swapStateTexts[s]?.() ?? s;
  }

  step(s: Swap): string {
    return swapStep(s, this.session.person()?.personId ?? '');
  }

  pick(date: string): void {
    this.picked.set(date);
    this.candidates.set([]);
    const own = this.days()
      .get(date)
      ?.entries.find((e) => e.shifts.length > 0);
    if (this.own() && own) {
      void this.loadCandidates(own.employmentId, date);
    }
  }

  move(step: number): void {
    const f = this.focus();
    if (this.mode() === 'week') {
      this.focus.set(addDays(f, 7 * step));
      return;
    }
    const d = new Date(`${f.slice(0, 7)}-01T00:00:00Z`);
    d.setUTCMonth(d.getUTCMonth() + step);
    this.focus.set(d.toISOString().slice(0, 10));
  }

  loadCandidates(employmentId: string, date: string): Promise<void> {
    return this.run(async () => {
      const c = await firstValueFrom(
        this.schedules.swapCandidates({ employmentId, date }).pipe(map((x) => x.candidates)),
      );
      this.candidates.set(c);
    });
  }

  saveAvailability(event: Event, date: string): Promise<void> {
    event.preventDefault();
    const data = new FormData(event.target as HTMLFormElement);
    const text = (k: string) => String(data.get(k) ?? '').trim() || undefined;
    return this.run(async () => {
      await firstValueFrom(
        this.schedules.setAvailability({
          date,
          availabilityInput: { startTime: text('start'), endTime: text('end'), note: text('note') },
        }),
      );
      this.version.update((v) => v + 1);
    });
  }

  clearAvailability(date: string): Promise<void> {
    return this.run(async () => {
      await firstValueFrom(this.schedules.clearAvailability({ date }));
      this.version.update((v) => v + 1);
    });
  }

  requestSwap(event: Event, employmentId: string, date: string): Promise<void> {
    event.preventDefault();
    const data = new FormData(event.target as HTMLFormElement);
    const kind = String(data.get('kind')) as SwapRequestKindEnum;
    return this.run(async () => {
      await firstValueFrom(
        this.schedules.requestSwap({
          swapRequest: {
            kind,
            requesterEmploymentId: employmentId,
            requesterDate: date,
            partnerEmploymentId: String(data.get('partner')),
            partnerDate: kind === SwapRequestKindEnum.Swap ? String(data.get('partnerDate')) || undefined : undefined,
          },
        }),
      );
      this.version.update((v) => v + 1);
    });
  }

  answer(s: Swap, accept: boolean): Promise<void> {
    return this.run(async () => {
      await firstValueFrom(this.schedules.answerSwap({ swapId: s.id, answer: { accept } }));
      this.version.update((v) => v + 1);
    });
  }

  withdraw(s: Swap): Promise<void> {
    return this.run(async () => {
      await firstValueFrom(this.schedules.withdrawSwap({ swapId: s.id }));
      this.version.update((v) => v + 1);
    });
  }

  private async run(action: () => Promise<void>): Promise<void> {
    this.error.set(null);
    try {
      await action();
    } catch (e) {
      this.error.set(e instanceof ApiProblem ? e.message : String(e));
    }
  }
}
