import { ChangeDetectionStrategy, Component, computed, effect, inject, signal } from '@angular/core';
import { rxResource, toSignal } from '@angular/core/rxjs-interop';
import { ActivatedRoute, Router } from '@angular/router';
import { ButtonModule } from 'primeng/button';
import { MessageModule } from 'primeng/message';
import { TagModule } from 'primeng/tag';
import { catchError, map, of } from 'rxjs';

import { DefaultService as WorktimeApi } from '../../../api/worktime';
import { ChangesService } from '../../core/changes';
import { SessionStore } from '../../core/session.store';
import { hoursAndMinutes, measureText, stateText } from '../../shared/format';
import { isoDay } from '../my-day/day';
import { SUMMARY, addDays, blocking, calendar, details } from './period';

@Component({
  selector: 'cw-my-period',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [ButtonModule, MessageModule, TagModule],
  template: `
    <section class="period">
      <header>
        <h1 i18n="@@myPeriod.title">My period</h1>
        @if (periods.hasValue() ? periods.value() : undefined; as list) {
          @if (list.length > 1) {
            <nav class="tabs" data-test="employments">
              @for (p of list; track p.employmentId; let i = $index) {
                <p-button
                  [label]="employmentLabel(i)"
                  [text]="p.employmentId !== selected()?.employmentId"
                  (onClick)="employment.set(p.employmentId)"
                />
              }
            </nav>
          }
        }
      </header>
      @if (selected(); as p) {
        <nav class="switch">
          <p-button
            label="‹"
            [text]="true"
            (onClick)="anchor.set(addDays(p.start, -1))"
            ariaLabel="Previous period"
            i18n-ariaLabel="@@myPeriod.previous"
          />
          <span data-test="range">{{ p.start }} – {{ p.end }}</span>
          <p-button
            label="›"
            [text]="true"
            (onClick)="anchor.set(addDays(p.end, 1))"
            ariaLabel="Next period"
            i18n-ariaLabel="@@myPeriod.next"
          />
          @if (p.partial) {
            <p-tag severity="secondary" value="Partial period" i18n-value="@@myPeriod.partial" />
          }
          @if (state.hasValue() ? state.value() : undefined; as s) {
            <p-tag data-test="state" [value]="stateText(s.state)" />
          }
          @if (blocks() > 0) {
            <p-tag severity="warn" data-test="blocks" [value]="blocksText()" />
          }
        </nav>
        <div class="calendar" data-test="calendar">
          @for (week of weeks(); track week[0].date) {
            @for (day of week; track day.date) {
              <button
                type="button"
                class="day"
                [class]="day.kind"
                [class.outside]="!day.inPeriod"
                [class.problem]="day.problem"
                [disabled]="!day.inPeriod"
                (click)="open(day.date)"
              >
                <span class="date">{{ day.date.slice(8) }}</span>
                @if (day.inPeriod && (day.worked || day.norm)) {
                  <span class="worked">{{ duration(day.worked) }} / {{ duration(day.norm) }}</span>
                }
              </button>
            }
          }
        </div>
        <table class="summary" data-test="summary">
          @for (code of summary; track code) {
            <tr>
              <th>{{ measureText(code) }}</th>
              <td>
                {{ code === 'compensatory_days_due' ? (measures()[code] ?? 0) : duration(measures()[code] ?? 0) }}
              </td>
            </tr>
          }
        </table>
        <details>
          <summary i18n="@@myPeriod.details">Details</summary>
          <table>
            @for (row of rest(); track row[0]) {
              <tr>
                <th>{{ measureText(row[0]) }}</th>
                <td>{{ duration(row[1]) }}</td>
              </tr>
            }
          </table>
        </details>
      } @else if (periods.isLoading()) {
        <p i18n="@@myPeriod.loading">Loading…</p>
      } @else {
        <p-message severity="info" i18n="@@myPeriod.none"
          >No settlement period on this day — the employment has no policy or no dates.</p-message
        >
      }
    </section>
  `,
  styles: `
    .period {
      padding: 1rem;
      display: grid;
      gap: 1rem;
    }
    .switch,
    .tabs {
      display: flex;
      align-items: center;
      gap: 0.5rem;
    }
    .calendar {
      display: grid;
      grid-template-columns: repeat(7, minmax(5rem, 1fr));
      gap: 0.25rem;
    }
    .day {
      display: grid;
      text-align: left;
      padding: 0.25rem 0.5rem;
      border: 1px solid var(--cw-track);
      background: none;
      cursor: pointer;
    }
    .day.off {
      opacity: 0.7;
    }
    .day.absence {
      border-style: dashed;
    }
    .day.outside {
      visibility: hidden;
    }
    .day.problem {
      border-color: var(--p-orange-500);
    }
    .summary th,
    details th {
      text-align: left;
      font-weight: normal;
      padding-right: 2rem;
    }
  `,
})
export class MyPeriod {
  private readonly api = inject(WorktimeApi);
  private readonly session = inject(SessionStore);
  private readonly router = inject(Router);
  private readonly changes = inject(ChangesService);
  private readonly params = toSignal(inject(ActivatedRoute).paramMap);

  protected readonly summary = SUMMARY;
  protected readonly addDays = addDays;
  protected readonly anchor = signal(isoDay(new Date()));
  protected readonly employment = signal<string | null>(null);
  private readonly version = signal(0);

  protected readonly personId = computed(
    () => this.params()?.get('personId') ?? this.session.person()?.personId ?? null,
  );

  protected readonly periods = rxResource({
    params: () => {
      const id = this.personId();
      return id ? { id, day: this.anchor(), version: this.version() } : undefined;
    },
    stream: ({ params }) =>
      this.api.calculation({ id: params.id, from: params.day, to: params.day }).pipe(map((c) => c.periods)),
  });

  protected readonly selected = computed(() => {
    const list = (this.periods.hasValue() ? this.periods.value() : undefined) ?? [];
    return list.find((p) => p.employmentId === this.employment()) ?? list[0] ?? null;
  });

  private readonly detail = rxResource({
    params: () => {
      const p = this.selected();
      const id = this.personId();
      return p && id ? { id, from: p.start, to: p.end, version: this.version() } : undefined;
    },
    stream: ({ params }) => this.api.calculation({ id: params.id, from: params.from, to: params.to }),
  });

  protected readonly state = rxResource({
    params: () => {
      const p = this.selected();
      return p ? { id: p.employmentId, periodStart: p.start, version: this.version() } : undefined;
    },
    stream: ({ params }) =>
      this.api.settlementHistory({ id: params.id, periodStart: params.periodStart }).pipe(
        map((h) => h.period),
        catchError(() => of(null)),
      ),
  });

  protected readonly weeks = computed(() => {
    const c = this.detail.hasValue() ? this.detail.value() : undefined;
    const p = this.selected();
    return c && p ? calendar(c, p) : [];
  });
  protected readonly measures = computed(() => {
    const c = this.detail.hasValue() ? this.detail.value() : undefined;
    const p = this.selected();
    return c?.periods.find((x) => x.employmentId === p?.employmentId && x.start === p.start)?.measures ?? {};
  });
  protected readonly rest = computed(() => details(this.measures()));
  protected readonly blocks = computed(() => {
    const c = this.detail.hasValue() ? this.detail.value() : undefined;
    const p = this.selected();
    return c && p ? blocking(c, p) : 0;
  });

  constructor() {
    effect((cleanup) => {
      const id = this.personId();
      if (!id) {
        return;
      }
      const sub = this.changes.watch('worktime', [id]).subscribe((e) => {
        if (e.event === 'changed') {
          this.version.update((v) => v + 1);
        }
      });
      cleanup(() => sub.unsubscribe());
    });
  }

  protected employmentLabel(index: number): string {
    return $localize`:@@myPeriod.employment:Employment ${index + 1}:n:`;
  }

  protected blocksText(): string {
    return $localize`:@@myPeriod.blocks:Problems blocking closing: ${this.blocks()}:n:`;
  }

  protected duration(minutes: number): string {
    return hoursAndMinutes(minutes);
  }

  protected measureText(code: string): string {
    return measureText(code);
  }

  protected stateText(state: string): string {
    return stateText(state);
  }

  protected open(day: string): void {
    void this.router.navigate(['/'], { queryParams: { day } });
  }
}
