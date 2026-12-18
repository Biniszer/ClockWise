import {
  ChangeDetectionStrategy,
  Component,
  DestroyRef,
  ElementRef,
  computed,
  effect,
  inject,
  signal,
  viewChild,
} from '@angular/core';
import { rxResource, takeUntilDestroyed, toSignal } from '@angular/core/rxjs-interop';
import { ActivatedRoute } from '@angular/router';
import { ButtonModule } from 'primeng/button';
import { MessageModule } from 'primeng/message';
import { firstValueFrom, map, filter } from 'rxjs';

import {
  Absence,
  AbsenceRequest,
  DefaultService as AbsencesApi,
  Balance,
  Preview,
  Warning,
} from '../../../api/absences';
import { ChangesService } from '../../core/changes';
import { ApiProblem } from '../../core/problems';
import { SessionStore } from '../../core/session.store';
import { hoursAndMinutes } from '../../shared/format';

const warningTexts: Record<string, () => string> = {
  over_pool: () => $localize`:@@absences.overPool:More than the remaining leave pool.`,
  carry_over_overdue: () => $localize`:@@absences.carryOverdue:Leave carried over must be used by 30 September.`,
  entitlement_missing: () => $localize`:@@absences.entitlementMissing:The leave pool for this year is not set yet.`,
  usage_by_norm: () => $localize`:@@absences.usageByNorm:Counted by the norm — no schedule on some days.`,
  time_bank_exceeded: () => $localize`:@@absences.timeBankExceeded:More than the time bank balance.`,
};

const blockTexts: Record<string, () => string> = {
  overlapping_absence: () => $localize`:@@absences.overlap:Overlaps another absence.`,
  on_demand_exceeded: () => $localize`:@@absences.onDemand:Leave on demand is limited to 4 days a year.`,
  annual_limit_exceeded: () => $localize`:@@absences.annualLimit:The yearly limit of this type is used up.`,
  event_limit_exceeded: () => $localize`:@@absences.eventLimit:The limit for this event is used up.`,
};

const stateTexts: Record<string, () => string> = {
  submitted: () => $localize`:@@absences.submitted:submitted`,
  approved: () => $localize`:@@absences.approved:approved`,
  rejected: () => $localize`:@@absences.rejected:rejected`,
  withdrawn: () => $localize`:@@absences.withdrawn:withdrawn`,
  cancelled: () => $localize`:@@absences.cancelled:cancelled`,
};

export function warningText(w: Warning): string {
  const text = warningTexts[w.code]?.() ?? w.code;
  return w.date ? `${w.date}: ${text}` : text;
}

export function blockText(code: string): string {
  return blockTexts[code]?.() ?? code;
}

export function canCancel(a: Absence, today: string): boolean {
  return a.state === 'approved' && !a.cancellation && a.from > today;
}

export function days(minutes: number): string {
  const d = Math.floor(minutes / 480);
  const rest = minutes % 480;
  return rest ? `${d}d ${hoursAndMinutes(rest)}` : `${d}d`;
}

@Component({
  selector: 'cw-my-absences',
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
    .cards {
      display: grid;
      grid-template-columns: repeat(auto-fill, minmax(16rem, 1fr));
      gap: 0.75rem;
    }
    .card {
      border: 1px solid var(--cw-track);
      border-radius: 0.5rem;
      padding: 0.75rem;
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
    .muted {
      color: var(--p-text-muted-color, #6b7280);
    }
  `,
  template: `
    <h1 i18n="@@absences.title">Absences</h1>
    <div class="row">
      <button type="button" class="link" (click)="year.set(year() - 1)" data-test="prev-year">‹</button>
      <strong data-test="year">{{ year() }}</strong>
      <button type="button" class="link" (click)="year.set(year() + 1)" data-test="next-year">›</button>
    </div>
    @if (error(); as e) {
      <p-message severity="error" data-test="error">{{ e }}</p-message>
    }

    <div class="cards" data-test="balances">
      @for (b of balances(); track b.employmentId) {
        <div class="card">
          @if (b.pool; as p) {
            @if (p.entitlementSet) {
              <p>
                <strong i18n="@@absences.leave">Annual leave</strong>:
                <span data-test="remaining">{{ days(p.remainingMinutes) }}</span>
                <span i18n="@@absences.of">of</span> {{ days(p.entitledMinutes + p.carryOverMinutes) }}
              </p>
              @if (p.carryOverMinutes > 0) {
                <p class="muted" i18n="@@absences.carryOver">
                  carried over {{ days(p.carryOverMinutes) }}, use by {{ p.carryOverDeadline }}
                </p>
              }
            } @else {
              <p data-test="no-limit" i18n="@@absences.notSet">Leave pool not set yet.</p>
            }
          }
          @for (l of b.limits; track l.typeId) {
            <p>{{ typeName(l.typeId) }}: {{ l.used }} / {{ l.limit }}</p>
          }
          <p><span i18n="@@absences.timeBank">Time bank</span>: {{ hoursAndMinutes(b.timeBank.balanceMinutes) }}</p>
        </div>
      }
    </div>

    @if (own()) {
      <h2 i18n="@@absences.new">New request</h2>
      <form #requestForm class="row" (submit)="submit($event)" (change)="preview.set(null)" data-test="request">
        @if (balances().length > 1) {
          <select name="employment" data-test="employment">
            @for (b of balances(); track b.employmentId) {
              <option [value]="b.employmentId">{{ b.employmentId.slice(0, 8) }}</option>
            }
          </select>
        }
        <select name="type" required data-test="type">
          @for (t of requestable(); track t.id) {
            <option [value]="t.id">{{ t.name }}</option>
          }
        </select>
        <input type="date" name="from" required data-test="from" />
        <input type="date" name="to" required data-test="to" />
        <input type="time" name="start" data-test="start" />
        <input type="time" name="end" data-test="end" />
        <input name="note" placeholder="Note" i18n-placeholder="@@absences.note" />
        <p-button label="Check" [text]="true" (onClick)="check()" data-test="check" i18n-label="@@absences.check" />
        <p-button
          type="submit"
          label="Send request"
          [disabled]="!!preview()?.blocks?.length"
          data-test="send"
          i18n-label="@@absences.send"
        />
      </form>
      @if (preview(); as p) {
        <p data-test="preview" i18n="@@absences.previewText">
          Takes {{ days(p.minutes) }} ({{ hoursAndMinutes(p.minutes) }}) by the schedule.
        </p>
        @for (b of p.blocks; track b) {
          <p-message severity="error" data-test="block">{{ blockText(b) }}</p-message>
        }
        @for (w of p.warnings; track $index) {
          <p-message severity="warn" data-test="warning">{{ warningText(w) }}</p-message>
        }
      }
    }

    <h2 i18n="@@absences.list">My absences</h2>
    <table data-test="absences">
      <thead>
        <tr>
          <th i18n="@@absences.type">Type</th>
          <th i18n="@@absences.when">When</th>
          <th i18n="@@absences.length">Length</th>
          <th i18n="@@absences.state">State</th>
          <th></th>
        </tr>
      </thead>
      <tbody>
        @for (a of absences(); track a.id) {
          <tr [attr.data-test]="'absence-' + a.state">
            <td>{{ typeName(a.typeId) }}</td>
            <td>
              {{ a.from }}{{ a.to !== a.from ? ' – ' + a.to : '' }} {{ a.startTime ?? ''
              }}{{ a.endTime ? '–' + a.endTime : '' }}
            </td>
            <td>{{ days(a.minutes) }}</td>
            <td>
              {{ stateText(a.state) }}
              @if (a.cancellation === 'requested') {
                <span class="muted" i18n="@@absences.cancellationRequested">(cancellation requested)</span>
              }
              @if (a.reason) {
                <span class="muted">— {{ a.reason }}</span>
              }
            </td>
            <td>
              @if (own() && a.state === 'submitted') {
                <p-button
                  label="Withdraw"
                  [text]="true"
                  (onClick)="withdraw(a)"
                  data-test="withdraw"
                  i18n-label="@@absences.withdraw"
                />
              }
              @if (own() && canCancel(a)) {
                <p-button
                  label="Ask to cancel"
                  [text]="true"
                  (onClick)="askCancel(a)"
                  data-test="ask-cancel"
                  i18n-label="@@absences.askCancel"
                />
              }
            </td>
          </tr>
        } @empty {
          <tr>
            <td colspan="5" class="muted" i18n="@@absences.none">No absences this year.</td>
          </tr>
        }
      </tbody>
    </table>
  `,
})
export class MyAbsences {
  private readonly api = inject(AbsencesApi);
  private readonly session = inject(SessionStore);
  private readonly params = toSignal(inject(ActivatedRoute).paramMap);
  private readonly today = new Date().toISOString().slice(0, 10);
  readonly hoursAndMinutes = hoursAndMinutes;
  readonly days = days;
  readonly warningText = warningText;
  readonly blockText = blockText;
  readonly stateText = (s: string) => stateTexts[s]?.() ?? s;
  readonly year = signal(Number(this.today.slice(0, 4)));
  readonly preview = signal<Preview | null>(null);
  readonly error = signal<string | null>(null);
  private readonly version = signal(0);
  private readonly form = viewChild<ElementRef<HTMLFormElement>>('requestForm');

  readonly personId = computed(() => this.params()?.get('personId') ?? this.session.person()?.personId ?? null);
  readonly own = computed(() => this.personId() === this.session.person()?.personId);
  readonly data = rxResource({
    params: () => {
      const id = this.personId();
      return id ? { id, year: this.year(), v: this.version() } : undefined;
    },
    stream: ({ params }) => this.api.getPersonAbsences({ personId: params.id, year: params.year }),
  });
  readonly types = rxResource({ stream: () => this.api.listAbsenceTypes().pipe(map((t) => t.types)) });
  readonly balances = computed<Balance[]>(() => (this.data.hasValue() ? this.data.value().balances : []));
  readonly absences = computed(() =>
    (this.data.hasValue() ? this.data.value().absences : []).toSorted((a, b) => b.from.localeCompare(a.from)),
  );
  readonly requestable = computed(() =>
    (this.types.hasValue() ? this.types.value() : []).filter((t) => t.active && t.employeeRequest),
  );

  constructor() {
    const changes = inject(ChangesService);
    const destroy = inject(DestroyRef);
    effect((cleanup) => {
      const id = this.personId();
      if (!id) {
        return;
      }
      const sub = changes
        .watch('absences', [id])
        .pipe(
          filter((e) => e.event === 'changed'),
          takeUntilDestroyed(destroy),
        )
        .subscribe(() => this.version.update((v) => v + 1));
      cleanup(() => sub.unsubscribe());
    });
  }

  typeName(id: string): string {
    return (this.types.hasValue() ? this.types.value() : []).find((t) => t.id === id)?.name ?? id;
  }

  canCancel(a: Absence): boolean {
    return canCancel(a, this.today);
  }

  check(): Promise<void> {
    const request = this.request();
    return request
      ? this.run(async () =>
          this.preview.set(await firstValueFrom(this.api.previewAbsence({ absenceRequest: request }))),
        )
      : Promise.resolve();
  }

  submit(event: Event): Promise<void> {
    event.preventDefault();
    const request = this.request();
    return request
      ? this.run(async () => {
          const result = await firstValueFrom(this.api.requestAbsence({ absenceRequest: request }));
          this.year.set(Number(request.from.slice(0, 4)));
          this.preview.set({
            minutes: result.absence.minutes,
            days: result.absence.days,
            warnings: result.warnings,
            blocks: [],
          });
          this.form()?.nativeElement.reset();
          this.version.update((v) => v + 1);
        })
      : Promise.resolve();
  }

  withdraw(a: Absence): Promise<void> {
    return this.run(async () => {
      await firstValueFrom(this.api.withdrawAbsence({ absenceId: a.id }));
      this.version.update((v) => v + 1);
    });
  }

  askCancel(a: Absence): Promise<void> {
    return this.run(async () => {
      await firstValueFrom(this.api.requestCancellation({ absenceId: a.id }));
      this.version.update((v) => v + 1);
    });
  }

  private request(): AbsenceRequest | null {
    const form = this.form()?.nativeElement;
    if (!form) {
      return null;
    }
    const data = new FormData(form);
    const text = (k: string) => String(data.get(k) ?? '').trim() || undefined;
    const employmentId = text('employment') ?? this.balances()[0]?.employmentId;
    const typeId = text('type');
    const from = text('from');
    if (!employmentId || !typeId || !from) {
      return null;
    }
    return {
      employmentId,
      typeId,
      from,
      to: text('to') ?? from,
      startTime: text('start'),
      endTime: text('end'),
      note: text('note'),
    };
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
