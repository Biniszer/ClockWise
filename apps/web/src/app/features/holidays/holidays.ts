import { ChangeDetectionStrategy, Component, computed, effect, inject, signal } from '@angular/core';
import { rxResource } from '@angular/core/rxjs-interop';
import { ButtonModule } from 'primeng/button';
import { MessageModule } from 'primeng/message';
import { firstValueFrom } from 'rxjs';

import { Holiday, DefaultService as OrganizationApi } from '../../../api/organization';
import { PolicyImpact, DefaultService as WorktimeApi } from '../../../api/worktime';
import { hasAny } from '../../core/permissions';
import { ApiProblem } from '../../core/problems';
import { SessionStore } from '../../core/session.store';
import { DayMark, YearCalendar, weekday } from '../../shared/ui/year-calendar';

export function changedDates(saved: readonly Holiday[], draft: readonly Holiday[]): string[] {
  const before = new Map(saved.map((d) => [d.date, d.name]));
  const after = new Map(draft.map((d) => [d.date, d.name]));
  return [...new Set([...before.keys(), ...after.keys()])].filter((d) => before.get(d) !== after.get(d)).sort();
}

export function withDay(draft: readonly Holiday[], date: string, name: string | null): Holiday[] {
  const rest = draft.filter((d) => d.date !== date);
  return name ? [...rest, { date, name }].sort((a, b) => a.date.localeCompare(b.date)) : rest;
}

@Component({
  selector: 'cw-holidays',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [ButtonModule, MessageModule, YearCalendar],
  styles: `
    .holidays {
      padding: 1rem;
      display: grid;
      gap: 0.75rem;
    }
    .controls,
    .day {
      display: flex;
      gap: 0.75rem;
      align-items: center;
    }
  `,
  template: `
    <section class="holidays">
      <h1 i18n="@@holidays.title">Holidays</h1>
      <div class="controls">
        <p-button icon="pi pi-chevron-left" [text]="true" (onClick)="year.set(year() - 1)" data-test="prev" />
        <strong data-test="shown-year">{{ year() }}</strong>
        <p-button icon="pi pi-chevron-right" [text]="true" (onClick)="year.set(year() + 1)" data-test="next" />
      </div>
      @if (error(); as e) {
        <p-message severity="error">{{ e }}</p-message>
      }
      @for (d of saturdays(); track d.date) {
        <p-message severity="warn" data-test="saturday" i18n="@@holidays.saturday"
          >{{ d.name }} ({{ d.date }}) falls on a Saturday: give another day off in the schedules (art. 130 § 2 of the
          Labour Code).</p-message
        >
      }
      <cw-year-calendar [year]="year()" [marks]="marks()" [selected]="picked()" (picked)="pick($event)" />
      @if (picked(); as date) {
        <form class="day" (submit)="apply($event, date)" data-test="day">
          <strong>{{ date }}</strong>
          @if (locked(date)) {
            <span i18n="@@holidays.locked">Past days need the holiday.edit_past permission.</span>
          } @else {
            <input name="name" [value]="nameOf(date)" placeholder="Holiday name" i18n-placeholder="@@holidays.name" />
            <p-button type="submit" label="Set" i18n-label="@@holidays.set" />
            @if (nameOf(date)) {
              <p-button label="Remove" severity="danger" (onClick)="remove(date)" i18n-label="@@holidays.remove" />
            }
          }
        </form>
      }
      @if (impact(); as i) {
        <p-message severity="warn" data-test="impact" i18n="@@holidays.impact"
          >Past changes touch {{ i.affectedEmployments }} employments and {{ i.closedPeriods }} closed periods (they
          will be marked changed after closing).</p-message
        >
      }
      <p-button
        label="Save"
        [disabled]="changes().length === 0 || busy()"
        data-test="save"
        (onClick)="save()"
        i18n-label="@@holidays.save"
      />
      @if (impact()) {
        <p-button
          label="Save anyway"
          severity="warn"
          data-test="confirm"
          (onClick)="save(true)"
          i18n-label="@@holidays.confirm"
        />
      }
    </section>
  `,
})
export class Holidays {
  private readonly organization = inject(OrganizationApi);
  private readonly worktime = inject(WorktimeApi);
  private readonly session = inject(SessionStore);
  readonly today = new Date().toISOString().slice(0, 10);
  readonly year = signal(Number(this.today.slice(0, 4)));
  readonly picked = signal<string | null>(null);
  readonly draft = signal<Holiday[]>([]);
  readonly impact = signal<PolicyImpact | null>(null);
  readonly error = signal<string | null>(null);
  readonly busy = signal(false);
  private readonly canEditPast = computed(() =>
    hasAny(this.session.person()?.permissions ?? [], ['holiday.edit_past']),
  );

  readonly holidays = rxResource({
    params: () => this.year(),
    stream: ({ params }) => this.organization.getHolidays({ year: params }),
  });
  readonly changes = computed(() =>
    changedDates((this.holidays.hasValue() ? this.holidays.value() : undefined)?.days ?? [], this.draft()),
  );
  readonly saturdays = computed(() => this.draft().filter((d) => weekday(d.date) === 5));
  readonly marks = computed(() => {
    const saved = new Map(
      ((this.holidays.hasValue() ? this.holidays.value() : undefined)?.days ?? []).map((d) => [d.date, d]),
    );
    const out = new Map<string, DayMark>();
    for (const d of this.draft()) {
      const kind = this.changes().includes(d.date) ? 'changed' : (saved.get(d.date)?.source ?? 'generated');
      out.set(d.date, { label: d.name, kind });
    }
    for (const date of this.changes()) {
      if (!out.has(date)) {
        out.set(date, { label: '', kind: 'removed' });
      }
    }
    return out;
  });

  constructor() {
    effect(() => {
      this.draft.set([...((this.holidays.hasValue() ? this.holidays.value() : undefined)?.days ?? [])]);
      this.impact.set(null);
    });
  }

  locked(date: string): boolean {
    return date < this.today && !this.canEditPast();
  }

  nameOf(date: string): string {
    return this.draft().find((d) => d.date === date)?.name ?? '';
  }

  pick(date: string): void {
    this.picked.set(date);
  }

  apply(event: Event, date: string): void {
    event.preventDefault();
    const name = String(new FormData(event.target as HTMLFormElement).get('name') ?? '').trim();
    this.draft.set(withDay(this.draft(), date, name || null));
    this.impact.set(null);
  }

  remove(date: string): void {
    this.draft.set(withDay(this.draft(), date, null));
    this.impact.set(null);
  }

  async save(confirmed = false): Promise<void> {
    const saved = this.holidays.hasValue() ? this.holidays.value() : undefined;
    if (!saved) {
      return;
    }
    this.busy.set(true);
    this.error.set(null);
    try {
      const past = this.changes().filter((d) => d < this.today);
      if (past.length > 0 && !confirmed) {
        const impact = await firstValueFrom(this.worktime.holidayImpact({ date: past }));
        if (impact.affectedEmployments > 0 || impact.closedPeriods > 0) {
          this.impact.set(impact);
          return;
        }
      }
      await firstValueFrom(
        this.organization.setHolidays({
          year: saved.year,
          ifMatch: `"${saved.version}"`,
          holidaysInput: { days: this.draft().map((d) => ({ date: d.date, name: d.name })) },
        }),
      );
      this.impact.set(null);
      this.holidays.reload();
    } catch (e) {
      this.error.set(e instanceof ApiProblem ? e.message : String(e));
    } finally {
      this.busy.set(false);
    }
  }
}
