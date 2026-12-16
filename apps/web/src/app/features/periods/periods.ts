import { ChangeDetectionStrategy, Component, computed, inject, signal } from '@angular/core';
import { rxResource } from '@angular/core/rxjs-interop';
import { RouterLink } from '@angular/router';
import { ButtonModule } from 'primeng/button';
import { MessageModule } from 'primeng/message';
import { Observable, firstValueFrom, map, of, switchMap, takeWhile, timer } from 'rxjs';

import { DefaultService as OrganizationApi } from '../../../api/organization';
import { Counts, Job, PeriodView, SettlementHistory, DefaultService as WorktimeApi } from '../../../api/worktime';
import { ApiProblem } from '../../core/problems';
import { hoursAndMinutes, issueText, measureText, stateText } from '../../shared/format';
import { TreeNode, tree } from '../../shared/tree';

export const COUNT_KEYS: readonly (keyof Counts)[] = [
  'closed',
  'accepted',
  'open',
  'awaitingHr',
  'blocked',
  'overdue',
  'changedAfterClose',
];

const countTexts: Record<string, () => string> = {
  closed: () => $localize`:@@periods.closed:Closed`,
  accepted: () => $localize`:@@periods.accepted:Accepted`,
  open: () => $localize`:@@periods.open:Without approval`,
  awaitingHr: () => $localize`:@@periods.awaitingHr:Passed to HR`,
  blocked: () => $localize`:@@periods.blocked:Blocked`,
  overdue: () => $localize`:@@periods.overdue:Overdue`,
  changedAfterClose: () => $localize`:@@periods.changedAfterClose:Changed after closing`,
};

const rejectionTexts: Record<string, () => string> = {
  own_settlement: () => $localize`:@@periods.rejectOwn:own settlement`,
  forbidden: () => $localize`:@@periods.rejectForbidden:outside your scope`,
  period_not_ended: () => $localize`:@@periods.rejectNotEnded:the period has not ended`,
  already_closed: () => $localize`:@@periods.rejectClosed:already closed`,
  unknown_period: () => $localize`:@@periods.rejectUnknown:no settlement period`,
  awaiting_hr: () => $localize`:@@periods.rejectAwaitingHr:waits for HR`,
  not_accepted: () => $localize`:@@periods.rejectNotAccepted:not accepted`,
};

export function rejectionText(code: string): string {
  return rejectionTexts[code]?.() ?? issueText(code);
}

export function lastDayOfPreviousMonth(today: string): string {
  const d = new Date(`${today.slice(0, 7)}-01T00:00:00Z`);
  d.setUTCDate(0);
  return d.toISOString().slice(0, 10);
}

export function withTotals(nodes: readonly TreeNode[], direct: ReadonlyMap<string, Counts>): Map<string, Counts> {
  const out = new Map<string, Counts>();
  for (let i = nodes.length - 1; i >= 0; i--) {
    const sum: Counts = { ...empty(), ...direct.get(nodes[i].id) };
    for (let j = i + 1; j < nodes.length && nodes[j].depth > nodes[i].depth; j++) {
      if (nodes[j].depth === nodes[i].depth + 1) {
        const child = out.get(nodes[j].id) ?? empty();
        for (const k of Object.keys(sum) as (keyof Counts)[]) {
          sum[k] += child[k];
        }
      }
    }
    out.set(nodes[i].id, sum);
  }
  return out;
}

function empty(): Counts {
  return { open: 0, accepted: 0, awaitingHr: 0, closed: 0, changedAfterClose: 0, reopened: 0, blocked: 0, overdue: 0 };
}

@Component({
  selector: 'cw-periods',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [ButtonModule, MessageModule, RouterLink],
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
    }
    tr.selected {
      background: var(--p-primary-50, #eef2ff);
    }
    .tree button {
      background: none;
      border: none;
      cursor: pointer;
      text-align: left;
    }
    .warn {
      color: var(--p-orange-700, #c2410c);
    }
  `,
  template: `
    <h1 i18n="@@periods.title">Periods and closings</h1>
    <label class="row">
      <span i18n="@@periods.periodContaining">Period containing</span>
      <input type="date" [value]="day()" (change)="setDay($any($event.target).value)" data-test="day" />
    </label>
    @if (error(); as e) {
      <p-message severity="error" data-test="error">{{ e }}</p-message>
    }

    <table class="tree" data-test="tree">
      <thead>
        <tr>
          <th i18n="@@periods.department">Department</th>
          @for (k of countKeys; track k) {
            <th>{{ countText(k) }}</th>
          }
        </tr>
      </thead>
      <tbody>
        @for (n of nodes(); track n.id) {
          <tr [class.selected]="n.id === selected()">
            <td [style.padding-left.rem]="n.depth + 0.5">
              <button type="button" (click)="select(n.id)" [attr.data-test]="'node-' + n.name">{{ n.name }}</button>
            </td>
            @for (k of countKeys; track k) {
              <td [class.warn]="(k === 'overdue' || k === 'changedAfterClose') && totals().get(n.id)?.[k]">
                {{ totals().get(n.id)?.[k] ?? 0 }}
              </td>
            }
          </tr>
        }
      </tbody>
    </table>

    @if (selected(); as id) {
      <div class="row">
        <p-button
          label="Close department"
          [disabled]="!!job()"
          (onClick)="closeDepartment(id)"
          data-test="close-department"
          i18n-label="@@periods.closeDepartment"
        />
        <a routerLink="/settlement" i18n="@@periods.toApproval">Settlement approval</a>
      </div>
      @if (job(); as j) {
        @if (!j.done) {
          <p-message severity="info" data-test="job-running">
            @if (j.waitingForCopies) {
              <span i18n="@@periods.waitingForCopies">Waiting for the copies to catch up…</span>
            } @else {
              <span i18n="@@periods.closing">Closing…</span>
            }
          </p-message>
        } @else if (j.result; as r) {
          <p-message severity="success" data-test="job-done" i18n="@@periods.jobDone"
            >Closed {{ r.closed.length }}, refused {{ r.rejected.length }}.</p-message
          >
          @if (r.rejected.length > 0) {
            <ul data-test="rejected">
              @for (x of r.rejected; track x.employmentId) {
                <li>
                  {{ nameOfEmployment(x.employmentId) }}: {{ rejectionText(x.code) }}
                  @for (b of x.blocking; track b.issue) {
                    <span>({{ b.date }} {{ issueText(b.code) }})</span>
                  }
                </li>
              }
            </ul>
          }
        }
      }

      <table data-test="employments">
        <thead>
          <tr>
            <th i18n="@@department.person">Person</th>
            <th i18n="@@periods.period">Period</th>
            <th i18n="@@periods.state">State</th>
            <th></th>
          </tr>
        </thead>
        <tbody>
          @for (v of items(); track v.employmentId) {
            <tr [attr.data-test]="'employment-' + v.state">
              <td>{{ (names.hasValue() ? names.value() : undefined)?.get(v.personId) ?? v.personId }}</td>
              <td>{{ v.periodStart }} – {{ v.periodEnd }}</td>
              <td>
                {{ stateText(v.state) }}
                @if (v.overdue) {
                  <span class="warn" i18n="@@periods.overdueTag">overdue</span>
                }
                @for (b of v.blocking; track b.issue) {
                  <span class="warn">{{ issueText(b.code) }}</span>
                }
              </td>
              <td>
                @if (v.state === 'changed_after_close') {
                  <p-button
                    label="Difference"
                    [text]="true"
                    (onClick)="showDiff(v)"
                    data-test="diff"
                    i18n-label="@@periods.diff"
                  />
                } @else if (v.state !== 'closed') {
                  <p-button
                    label="Close without approval"
                    [text]="true"
                    (onClick)="closeOne(v)"
                    data-test="close-one"
                    i18n-label="@@periods.closeOne"
                  />
                  <p-button
                    label="Ask HR to verify"
                    [text]="true"
                    (onClick)="verify(v)"
                    data-test="verify"
                    i18n-label="@@periods.verify"
                  />
                }
              </td>
            </tr>
            @if (history()?.period?.employmentId === v.employmentId) {
              <tr>
                <td colspan="4" data-test="history">
                  <table>
                    <tbody>
                      @for (d of history()?.closingDiffs ?? []; track d.measure) {
                        <tr>
                          <td>{{ measureText(d.measure) }}</td>
                          <td>{{ hoursAndMinutes(d.before) }} → {{ hoursAndMinutes(d.after) }}</td>
                          <td>{{ d.sources.join(', ') }}</td>
                        </tr>
                      }
                    </tbody>
                  </table>
                  <div class="row">
                    <input #reason placeholder="Reason" i18n-placeholder="@@periods.reason" data-test="reason" />
                    <p-button
                      label="Reopen"
                      (onClick)="reopen(v, reason.value)"
                      data-test="reopen"
                      i18n-label="@@periods.reopen"
                    />
                    <p-button
                      label="Carry the difference over"
                      (onClick)="carryOver(v, reason.value)"
                      data-test="carry-over"
                      i18n-label="@@periods.carryOver"
                    />
                  </div>
                </td>
              </tr>
            }
          } @empty {
            <tr>
              <td colspan="4" i18n="@@periods.none">No employments in this period.</td>
            </tr>
          }
        </tbody>
      </table>
    }
  `,
})
export class Periods {
  private readonly worktime = inject(WorktimeApi);
  private readonly organization = inject(OrganizationApi);
  protected readonly countKeys = COUNT_KEYS;
  protected readonly countText = (k: string) => countTexts[k]?.() ?? k;
  protected readonly rejectionText = rejectionText;
  protected readonly issueText = issueText;
  protected readonly stateText = stateText;
  protected readonly measureText = measureText;
  protected readonly hoursAndMinutes = hoursAndMinutes;
  readonly day = signal(lastDayOfPreviousMonth(new Date().toISOString().slice(0, 10)));
  readonly selected = signal<string | null>(null);
  readonly job = signal<Job | null>(null);
  readonly history = signal<SettlementHistory | null>(null);
  readonly error = signal<string | null>(null);
  private readonly version = signal(0);

  private readonly departments = rxResource({ stream: () => this.organization.listDepartments() });
  readonly nodes = computed(() =>
    tree((this.departments.hasValue() ? this.departments.value() : undefined) ?? [], this.day()),
  );
  private readonly direct = rxResource({
    params: () => ({
      roots: this.nodes()
        .filter((n) => n.depth === 0)
        .map((n) => n.id),
      day: this.day(),
      v: this.version(),
    }),
    stream: ({ params }) => this.countsOf(params.roots, params.day),
  });
  readonly totals = computed(() =>
    withTotals(this.nodes(), (this.direct.hasValue() ? this.direct.value() : undefined) ?? new Map()),
  );
  private readonly settlements = rxResource({
    params: () => {
      const id = this.selected();
      return id ? { id, day: this.day(), v: this.version() } : undefined;
    },
    stream: ({ params }) =>
      this.worktime.departmentSettlements({ id: params.id, periodContaining: params.day }).pipe(map((s) => s.items)),
  });
  readonly items = computed(() => (this.settlements.hasValue() ? this.settlements.value() : undefined) ?? []);
  readonly names = rxResource({
    params: () => [...new Set(this.items().map((v) => v.personId))].slice(0, 500),
    stream: ({ params }) =>
      params.length === 0
        ? of(new Map<string, string>())
        : this.organization
            .listPersons({ id: params })
            .pipe(map((p) => new Map(p.items.map((x) => [x.id, `${x.lastName} ${x.firstName}`])))),
  });

  setDay(value: string): void {
    if (value) {
      this.day.set(value);
      this.job.set(null);
      this.history.set(null);
    }
  }

  select(id: string): void {
    this.selected.set(id);
    this.job.set(null);
    this.history.set(null);
  }

  nameOfEmployment(id: string): string {
    const v = this.items().find((x) => x.employmentId === id);
    return v ? ((this.names.hasValue() ? this.names.value() : undefined)?.get(v.personId) ?? v.personId) : id;
  }

  closeDepartment(id: string): Promise<void> {
    return this.startClosing({ departmentId: id, periodContaining: this.day() });
  }

  closeOne(v: PeriodView): Promise<void> {
    return this.startClosing({ employmentIds: [v.employmentId], periodContaining: v.periodStart });
  }

  verify(v: PeriodView): Promise<void> {
    const comment = prompt($localize`:@@periods.verifyComment:What should HR check?`);
    if (!comment) {
      return Promise.resolve();
    }
    return this.run(async () => {
      await firstValueFrom(
        this.worktime.requestVerification({
          newVerificationRequest: { employmentId: v.employmentId, periodStart: v.periodStart, comment },
        }),
      );
      this.version.update((x) => x + 1);
    });
  }

  showDiff(v: PeriodView): Promise<void> {
    return this.run(async () => {
      this.history.set(
        await firstValueFrom(this.worktime.settlementHistory({ id: v.employmentId, periodStart: v.periodStart })),
      );
    });
  }

  reopen(v: PeriodView, reason: string): Promise<void> {
    return this.run(async () => {
      await firstValueFrom(
        this.worktime.reopen({ id: v.employmentId, periodStart: v.periodStart, reason: { reason } }),
      );
      this.history.set(null);
      this.version.update((x) => x + 1);
    });
  }

  carryOver(v: PeriodView, reason: string): Promise<void> {
    return this.run(async () => {
      await firstValueFrom(
        this.worktime.carryOver({ id: v.employmentId, periodStart: v.periodStart, reason: { reason } }),
      );
      this.history.set(null);
      this.version.update((x) => x + 1);
    });
  }

  private countsOf(roots: readonly string[], day: string): Observable<Map<string, Counts>> {
    if (roots.length === 0) {
      return of(new Map());
    }
    return this.worktime
      .departmentSettlements({ id: roots[0], periodContaining: day, subtree: true })
      .pipe(map((s) => new Map((s.byDepartment ?? []).map((d) => [d.departmentId, d.counts]))));
  }

  private startClosing(newClosing: { departmentId?: string; employmentIds?: string[]; periodContaining: string }) {
    return this.run(async () => {
      const { jobId } = await firstValueFrom(this.worktime.requestClosing({ newClosing }));
      this.job.set({ id: jobId, done: false, waitingForCopies: false });
      timer(0, 1000)
        .pipe(
          switchMap(() => this.worktime.closingJob({ id: jobId })),
          takeWhile((j) => !j.done, true),
        )
        .subscribe({
          next: (j) => {
            this.job.set(j);
            if (j.done) {
              this.version.update((x) => x + 1);
            }
          },
          error: (e: unknown) => this.error.set(e instanceof ApiProblem ? e.message : String(e)),
        });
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
