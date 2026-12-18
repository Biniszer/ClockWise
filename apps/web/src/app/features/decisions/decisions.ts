import { ChangeDetectionStrategy, Component, DestroyRef, computed, effect, inject, signal } from '@angular/core';
import { rxResource, takeUntilDestroyed } from '@angular/core/rxjs-interop';
import { ActivatedRoute, RouterLink } from '@angular/router';
import { ButtonModule } from 'primeng/button';
import { MessageModule } from 'primeng/message';
import { Observable, catchError, firstValueFrom, forkJoin, map, of, filter } from 'rxjs';

import { DefaultService as AbsencesApi, PendingItem } from '../../../api/absences';
import { DefaultService as OrganizationApi } from '../../../api/organization';
import { DefaultService as SchedulesApi, SwapResult } from '../../../api/schedules';
import { CorrectionRequest, DecisionKind, Op, Segment, DefaultService as WorktimeApi } from '../../../api/worktime';
import { ChangesService } from '../../core/changes';
import { InboxStore } from '../../core/inbox.store';
import { hasAny } from '../../core/permissions';
import { ApiProblem } from '../../core/problems';
import { SessionStore } from '../../core/session.store';
import { tree } from '../../shared/tree';
import { DayTimeline } from '../../shared/ui/day-timeline';
import { warningText } from '../absences/my-absences';
import { describe } from '../my-requests/requests';
import { scheduleWarningText } from '../schedule/warnings';

export type Kind = 'correction' | 'absence' | 'cancellation' | 'swap';

export interface Item {
  key: string;
  kind: Kind;
  at: string;
  personIds: string[];
  names: string;
  summary: string;
  day: string;
  warnings: string[];
  stale: boolean;
  own: boolean;
  correction?: CorrectionRequest;
  absence?: PendingItem;
  swap?: SwapResult;
}

export function opDay(op: Op, fallback: string): string {
  switch (op.kind) {
    case 'add_attendance_event':
      return op.attendanceEvent.at.slice(0, 10);
    case 'replace_attendance_event':
      return op.add.at.slice(0, 10);
    case 'approve_off_plan':
      return op.start.slice(0, 10);
    case 'set_overtime_destination':
      return op.date;
    default:
      return fallback.slice(0, 10);
  }
}

export function merge(
  corrections: readonly CorrectionRequest[],
  absences: readonly PendingItem[],
  swaps: readonly SwapResult[],
  names: ReadonlyMap<string, string>,
  me: string,
): Item[] {
  const name = (id: string) => names.get(id) ?? id;
  return [
    ...corrections
      .filter((c) => c.state === 'submitted')
      .map((c): Item => ({
        key: `c:${c.id}`,
        kind: 'correction',
        at: c.createdAt,
        personIds: [c.personId],
        names: name(c.personId),
        summary: `${describe(c.op)} — ${c.reason}`,
        day: opDay(c.op, c.createdAt),
        warnings: [],
        stale: false,
        own: c.personId === me,
        correction: c,
      })),
    ...absences.map((p): Item => ({
      key: `a:${p.absence.id}:${p.kind}`,
      kind: p.kind === 'cancellation' ? 'cancellation' : 'absence',
      at: p.absence.submittedAt,
      personIds: [p.absence.personId],
      names: `${p.lastName} ${p.firstName}`,
      summary: `${p.absence.from}${p.absence.to !== p.absence.from ? ' – ' + p.absence.to : ''}`,
      day: p.absence.from,
      warnings: p.warnings.map(warningText),
      stale: false,
      own: p.absence.personId === me,
      absence: p,
    })),
    ...swaps.map((s): Item => ({
      key: `s:${s.swap.id}`,
      kind: 'swap',
      at: s.swap.createdAt,
      personIds: [s.swap.requesterPersonId, s.swap.partnerPersonId],
      names: `${name(s.swap.requesterPersonId)} ↔ ${name(s.swap.partnerPersonId)}`,
      summary: `${s.swap.requesterDate}${s.swap.partnerDate ? ' ↔ ' + s.swap.partnerDate : ''}`,
      day: s.swap.requesterDate,
      warnings: s.warnings.map(scheduleWarningText),
      stale: s.swap.stale,
      own: s.swap.requesterPersonId === me || s.swap.partnerPersonId === me,
      swap: s,
    })),
  ].sort((a, b) => a.at.localeCompare(b.at));
}

export function bulkable(item: Item): boolean {
  return !item.own && !item.stale && item.warnings.length === 0;
}

const kindTexts: Record<Kind, () => string> = {
  correction: () => $localize`:@@decisions.correction:Correction`,
  absence: () => $localize`:@@decisions.absence:Absence`,
  cancellation: () => $localize`:@@decisions.cancellation:Absence cancellation`,
  swap: () => $localize`:@@decisions.swap:Shift swap`,
};

@Component({
  selector: 'cw-decisions',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [ButtonModule, DayTimeline, MessageModule, RouterLink],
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
    table {
      border-collapse: collapse;
      width: 100%;
    }
    th,
    td {
      text-align: left;
      padding: 0.25rem 0.5rem;
      border-bottom: 1px solid var(--cw-track);
      vertical-align: top;
    }
    tr.selected {
      background: var(--p-primary-50, #eef2ff);
    }
    .warn {
      color: var(--p-orange-700, #c2410c);
    }
    .error {
      color: var(--p-red-700, #b91c1c);
    }
    .muted {
      color: var(--p-text-muted-color, #6b7280);
    }
  `,
  template: `
    <h1 i18n="@@decisions.title">Requests to decide</h1>
    <div class="row">
      <select (change)="kind.set($any($event.target).value)" data-test="filter-kind">
        <option value="" i18n="@@decisions.allKinds">all kinds</option>
        @for (k of kinds; track k) {
          <option [value]="k" [selected]="k === kind()">{{ kindText(k) }}</option>
        }
      </select>
      <select (change)="department.set($any($event.target).value || null)" data-test="filter-department">
        <option value="" i18n="@@decisions.allDepartments">all departments</option>
        @for (n of nodes(); track n.id) {
          <option [value]="n.id">{{ '— '.repeat(n.depth) }}{{ n.name }}</option>
        }
      </select>
      <label>
        <input type="checkbox" [checked]="onlyWarnings()" (change)="onlyWarnings.set(!onlyWarnings())" />
        <span i18n="@@decisions.onlyWarnings">only with warnings</span>
      </label>
      <p-button
        label="Approve selected"
        [disabled]="chosen().length === 0 || busy()"
        (onClick)="approveSelected()"
        data-test="approve-selected"
        i18n-label="@@decisions.approveSelected"
      />
    </div>
    @if (error(); as e) {
      <p-message severity="error" data-test="error">{{ e }}</p-message>
    }
    <table data-test="items">
      <tbody>
        @for (i of shown(); track i.key) {
          <tr [class.selected]="i.key === open()?.key" [attr.data-test]="'item-' + i.kind">
            <td>
              <input
                type="checkbox"
                [disabled]="!bulkable(i)"
                [checked]="picked().has(i.key)"
                (change)="toggle(i)"
                data-test="pick"
                [attr.aria-label]="i.names"
              />
            </td>
            <td>{{ kindText(i.kind) }}</td>
            <td>{{ i.names }}</td>
            <td>
              {{ i.summary }}
              @for (w of i.warnings; track $index) {
                <span class="warn" style="display: block">{{ w }}</span>
              }
              @if (i.stale) {
                <strong class="warn" i18n="@@schedule.stale">outdated</strong>
              }
              @if (results().get(i.key); as r) {
                <span class="error" style="display: block" data-test="item-error">{{ r }}</span>
              }
            </td>
            <td class="muted">{{ i.at.slice(0, 10) }}</td>
            <td>
              <p-button
                label="Details"
                [text]="true"
                (onClick)="open.set(i)"
                data-test="details"
                i18n-label="@@decisions.details"
              />
            </td>
          </tr>
        } @empty {
          <tr>
            <td class="muted" i18n="@@decisions.none">Nothing to decide.</td>
          </tr>
        }
      </tbody>
    </table>

    @if (open(); as i) {
      <section data-test="detail">
        <h2>{{ kindText(i.kind) }} — {{ i.names }}</h2>
        <p>{{ i.summary }}</p>
        @if (context.value(); as c) {
          @if (c.segments) {
            <cw-day-timeline [day]="i.day" [segments]="c.segments" [label]="i.day" />
          }
          @for (s of c.schedules; track $index) {
            <p data-test="context-schedule">{{ s }}</p>
          }
        }
        @for (p of i.personIds; track p) {
          <a [routerLink]="['/people', p, 'schedule']" i18n="@@decisions.schedule">schedule</a>
          &nbsp;
        }
        @if (i.own) {
          <p class="muted" data-test="own" i18n="@@decisions.own">Your own request — someone else decides.</p>
        } @else {
          <div class="row">
            <p-button
              label="Approve"
              [disabled]="busy() || i.stale"
              (onClick)="decide(i, true)"
              data-test="approve"
              i18n-label="@@decisions.approve"
            />
            <input
              #reason
              placeholder="Reason for rejecting"
              i18n-placeholder="@@decisions.reason"
              (input)="reasonText.set(reason.value)"
              data-test="reason"
            />
            <p-button
              label="Reject"
              severity="danger"
              [disabled]="busy() || !reasonText().trim()"
              (onClick)="decide(i, false, reason.value)"
              data-test="reject"
              i18n-label="@@decisions.reject"
            />
          </div>
        }
      </section>
    }
  `,
})
export class Decisions {
  private readonly worktime = inject(WorktimeApi);
  private readonly absences = inject(AbsencesApi);
  private readonly schedules = inject(SchedulesApi);
  private readonly organization = inject(OrganizationApi);
  private readonly session = inject(SessionStore);
  private readonly inbox = inject(InboxStore);
  private readonly today = new Date().toISOString().slice(0, 10);
  readonly kinds: Kind[] = ['correction', 'absence', 'cancellation', 'swap'];
  readonly kindText = (k: Kind) => kindTexts[k]();
  readonly bulkable = bulkable;
  readonly kind = signal<string>(inject(ActivatedRoute).snapshot.queryParamMap.get('kind') ?? '');
  readonly department = signal<string | null>(null);
  readonly onlyWarnings = signal(false);
  readonly picked = signal(new Set<string>());
  readonly results = signal(new Map<string, string>());
  readonly open = signal<Item | null>(null);
  readonly reasonText = signal('');
  readonly error = signal<string | null>(null);
  readonly busy = signal(false);
  private readonly version = signal(0);
  private readonly granted = computed(() => this.session.person()?.permissions ?? []);

  private readonly sources = rxResource({
    params: () => ({ v: this.version(), granted: this.granted() }),
    stream: ({ params }) => {
      const when = <T>(allowed: boolean, source: () => Observable<T[]>): Observable<T[]> =>
        allowed ? source().pipe(catchError(() => of([]))) : of([]);
      return forkJoin({
        corrections: when(hasAny(params.granted, ['correction_request.approve']), () =>
          this.worktime.listRequests({ limit: 100 }).pipe(map((p) => p.items)),
        ),
        absences: when(hasAny(params.granted, ['absence.approve']), () =>
          this.absences.listPending().pipe(map((p) => p.items)),
        ),
        swaps: when(hasAny(params.granted, ['schedule.publish']), () =>
          this.schedules.pendingSwaps().pipe(map((p) => p.swaps)),
        ),
      });
    },
  });
  private readonly personIds = computed(() => {
    if (!this.sources.hasValue()) {
      return [];
    }
    const s = this.sources.value();
    return [
      ...new Set([
        ...s.corrections.map((c) => c.personId),
        ...s.swaps.flatMap((x) => [x.swap.requesterPersonId, x.swap.partnerPersonId]),
      ]),
    ].slice(0, 500);
  });
  private readonly names = rxResource({
    params: () => this.personIds(),
    stream: ({ params }) =>
      params.length === 0
        ? of(new Map<string, string>())
        : this.organization
            .listPersons({ id: params })
            .pipe(map((p) => new Map(p.items.map((x) => [x.id, `${x.lastName} ${x.firstName}`])))),
  });
  private readonly departments = rxResource({ stream: () => this.organization.listDepartments() });
  readonly nodes = computed(() => tree(this.departments.hasValue() ? this.departments.value() : [], this.today));
  private readonly inDepartment = rxResource({
    params: () => this.department() ?? undefined,
    stream: ({ params }) =>
      this.organization
        .listEmployments({ departmentId: params, on: this.today, limit: 500 })
        .pipe(map((p) => new Set(p.items.map((e) => e.personId)))),
  });
  readonly items = computed(() => {
    if (!this.sources.hasValue()) {
      return [];
    }
    const s = this.sources.value();
    return merge(
      s.corrections,
      s.absences,
      s.swaps,
      this.names.hasValue() ? this.names.value() : new Map(),
      this.session.person()?.personId ?? '',
    );
  });
  readonly shown = computed(() => {
    const department = this.department() && this.inDepartment.hasValue() ? this.inDepartment.value() : null;
    return this.items().filter(
      (i) =>
        (!this.kind() || i.kind === this.kind()) &&
        (!this.onlyWarnings() || i.warnings.length > 0) &&
        (!department || i.personIds.some((p) => department.has(p))),
    );
  });
  readonly chosen = computed(() => this.shown().filter((i) => this.picked().has(i.key) && bulkable(i)));
  readonly context = rxResource({
    params: () => this.open() ?? undefined,
    stream: ({ params }) => this.contextOf(params),
  });

  constructor() {
    const changes = inject(ChangesService);
    const destroy = inject(DestroyRef);
    effect((cleanup) => {
      const persons = this.items()
        .flatMap((i) => i.personIds)
        .filter((p, n, all) => all.indexOf(p) === n)
        .slice(0, 500);
      if (persons.length === 0) {
        return;
      }
      const bump = () => this.version.update((v) => v + 1);
      const subs = (['worktime', 'absences', 'schedules'] as const).map((s) =>
        changes
          .watch(s, persons)
          .pipe(
            filter((e) => e.event === 'changed'),
            takeUntilDestroyed(destroy),
          )
          .subscribe(bump),
      );
      cleanup(() => subs.forEach((s) => s.unsubscribe()));
    });
  }

  toggle(i: Item): void {
    const next = new Set(this.picked());
    if (!next.delete(i.key)) {
      next.add(i.key);
    }
    this.picked.set(next);
  }

  decide(i: Item, approve: boolean, reason?: string): Promise<void> {
    return this.guard(async () => {
      await this.send(i, approve, reason);
      this.open.set(null);
      this.reasonText.set('');
      await this.reload();
    });
  }

  approveSelected(): Promise<void> {
    return this.guard(async () => {
      const results = new Map<string, string>();
      const kept = new Set<string>();
      for (const i of this.chosen()) {
        try {
          await this.send(i, true);
        } catch (e) {
          results.set(i.key, e instanceof ApiProblem ? e.message : String(e));
          kept.add(i.key);
        }
      }
      this.results.set(results);
      this.picked.set(kept);
      await this.reload();
    });
  }

  private async send(i: Item, approve: boolean, reason?: string): Promise<void> {
    if (i.correction) {
      const decision = approve ? DecisionKind.Approve : DecisionKind.Reject;
      await firstValueFrom(
        this.worktime.decide({
          id: i.correction.id,
          ifMatch: `"${i.correction.version}"`,
          decision: { decision, reason },
        }),
      );
    } else if (i.absence) {
      await firstValueFrom(
        this.absences.decideAbsence({ absenceId: i.absence.absence.id, decision: { approve, reason } }),
      );
    } else if (i.swap) {
      await firstValueFrom(this.schedules.decideSwap({ swapId: i.swap.swap.id, swapDecision: { approve, reason } }));
    }
  }

  private async reload(): Promise<void> {
    this.version.update((v) => v + 1);
    await this.inbox.refresh();
  }

  private contextOf(i: Item): Observable<{ segments: Segment[] | null; schedules: string[] }> {
    if (i.correction) {
      return this.worktime
        .calculation({ id: i.correction.personId, from: i.day, to: i.day })
        .pipe(map((c) => ({ segments: c.segments.filter((s) => s.workDate === i.day), schedules: [] })));
    }
    const dates = i.swap
      ? [i.swap.swap.requesterDate, i.swap.swap.partnerDate ?? i.swap.swap.requesterDate]
      : [i.day, i.absence?.absence.to ?? i.day];
    const from = dates.toSorted()[0];
    const to = dates.toSorted()[dates.length - 1];
    return forkJoin(
      i.personIds.map((p) =>
        this.schedules.getPersonSchedule({ personId: p, from, to }).pipe(
          map((s) =>
            s.employments.flatMap((e) =>
              e.days.map(
                (d) =>
                  `${this.nameOf(i, p)} ${d.date}: ${d.shifts.map((x) => `${x.start}–${x.end}`).join(', ') || d.dayType}`,
              ),
            ),
          ),
          catchError(() => of([])),
        ),
      ),
    ).pipe(map((lines) => ({ segments: null, schedules: lines.flat() })));
  }

  private nameOf(i: Item, personId: string): string {
    const names = this.names.hasValue() ? this.names.value() : new Map<string, string>();
    return names.get(personId) ?? (i.absence ? `${i.absence.lastName} ${i.absence.firstName}` : personId);
  }

  private async guard(action: () => Promise<void>): Promise<void> {
    this.busy.set(true);
    this.error.set(null);
    try {
      await action();
    } catch (e) {
      this.error.set(e instanceof ApiProblem ? e.message : String(e));
    } finally {
      this.busy.set(false);
    }
  }
}
