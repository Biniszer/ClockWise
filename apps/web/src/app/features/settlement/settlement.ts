import { DatePipe } from '@angular/common';
import { ChangeDetectionStrategy, Component, computed, effect, inject, signal } from '@angular/core';
import { rxResource } from '@angular/core/rxjs-interop';
import { RouterLink } from '@angular/router';
import { ButtonModule } from 'primeng/button';
import { MessageModule } from 'primeng/message';
import { firstValueFrom, map, of } from 'rxjs';

import { DefaultService as OrganizationApi } from '../../../api/organization';
import { Outcome, PeriodView, DefaultService as WorktimeApi } from '../../../api/worktime';
import { ChangesService } from '../../core/changes';
import { SessionStore } from '../../core/session.store';
import { hoursAndMinutes, issueText, measureText, stateText } from '../../shared/format';
import { tree } from '../../shared/tree';
import { DepartmentTree } from '../../shared/ui/department-tree';
import { RequestDialog, RequestDraft } from '../../shared/ui/request-dialog';
import { addDays } from '../my-period/period';

export const COLUMNS = [
  'worked',
  'period_norm',
  'overtime_daily_lower',
  'overtime_daily_higher',
  'time_bank_balance',
  'night',
];

const warningTexts: Record<string, () => string> = {
  off_plan_unapproved: () => $localize`:@@warning.offPlan:Unapproved time outside the plan`,
  compensatory_days_due: () => $localize`:@@warning.compensatory:Days off not given`,
  rest: () => $localize`:@@warning.rest:Rest too short`,
  break_overrun: () => $localize`:@@warning.breakOverrun:Break overrun`,
};

const hrTexts: Record<string, () => string> = {
  policy: () => $localize`:@@hr.policy:Policy requires HR`,
  verification_request: () => $localize`:@@hr.verification:HR asked to verify`,
  manager_flag: () => $localize`:@@hr.managerFlag:Passed to HR`,
  department_change: () => $localize`:@@hr.departmentChange:Department changed in the period`,
};

export function approvable(v: PeriodView, me: string | undefined): boolean {
  return v.state === 'open' && v.blocking.length === 0 && v.personId !== me;
}

export function bulkApprovable(v: PeriodView, me: string | undefined): boolean {
  return approvable(v, me) && v.warnings.length === 0;
}

export function defaultDay(items: readonly PeriodView[], today: string): string {
  const start = items.map((v) => v.periodStart).sort()[0];
  return start ? addDays(start, -1) : today;
}

@Component({
  selector: 'cw-settlement',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [ButtonModule, DatePipe, DepartmentTree, MessageModule, RequestDialog, RouterLink],
  template: `
    <section class="settlement">
      <aside>
        <cw-department-tree [nodes]="nodes()" [(selected)]="selected" />
      </aside>
      <div class="main">
        <h1 i18n="@@settlement.title">Settlement approval</h1>
        <div class="controls">
          <label
            ><span i18n="@@department.period">Period containing</span>
            <input type="date" [value]="day() ?? ''" (change)="day.set($any($event.target).value)" />
          </label>
          <p-button
            label="Approve selected"
            [disabled]="chosen().length === 0"
            data-test="bulk"
            (onClick)="approve(chosen(), false)"
            i18n-label="@@settlement.approveSelected"
          />
        </div>
        @if (error()) {
          <p-message severity="error">{{ error() }}</p-message>
        }
        @for (o of failed(); track o.employmentId) {
          <p-message severity="warn" data-test="failed"
            >{{ name(personOf(o.employmentId)) }}: {{ o.code ?? '' }}</p-message
          >
        }
        <table data-test="settlements">
          <thead>
            <tr>
              <th></th>
              <th i18n="@@department.person">Person</th>
              @for (m of columns; track m) {
                <th>{{ measureText(m) }}</th>
              }
              <th i18n="@@settlement.state">State</th>
              <th></th>
            </tr>
          </thead>
          <tbody>
            @for (v of items(); track v.employmentId) {
              <tr>
                <td>
                  @if (bulk(v)) {
                    <input
                      type="checkbox"
                      [checked]="picked().has(v.employmentId)"
                      (change)="toggle(v.employmentId)"
                      data-test="pick"
                    />
                  }
                </td>
                <td>
                  <a [routerLink]="['/people', v.personId, 'record']">{{ name(v.personId) }}</a>
                </td>
                @for (m of columns; track m) {
                  <td>{{ hoursAndMinutes(v.measures[m] ?? 0) }}</td>
                }
                <td>
                  @if (v.blocking.length > 0) {
                    <span i18n="@@settlement.toExplain">To explain</span>:
                    @for (b of v.blocking; track b.issue) {
                      <span class="tag">{{ issueText(b.code) }} {{ b.date }}</span>
                    }
                  } @else if (v.lastApproval?.expired) {
                    <span i18n="@@settlement.expired">Approval expired</span>
                  } @else {
                    {{ stateText(v.state) }}
                  }
                  @if (v.overdue) {
                    <span class="tag overdue" i18n="@@settlement.overdue">overdue</span>
                  }
                  @for (w of v.warnings; track w) {
                    <span class="tag warning">{{ warningText(w) }}</span>
                  }
                  @for (h of v.hrRequired; track h) {
                    <span class="tag">{{ hrText(h) }}</span>
                  }
                  @if (v.lastApproval; as a) {
                    <details>
                      <summary i18n="@@settlement.history">Last approval</summary>
                      {{ a.at | date: 'dd.MM HH:mm' }}, {{ name(a.author) }}
                      @if (a.comment) {
                        — {{ a.comment }}
                      }
                      @for (d of a.diff; track d.measure) {
                        <div>
                          {{ measureText(d.measure) }}: {{ hoursAndMinutes(d.before) }} → {{ hoursAndMinutes(d.after) }}
                        </div>
                      }
                    </details>
                  }
                </td>
                <td>
                  @if (approvable(v)) {
                    <p-button
                      label="Approve"
                      [text]="true"
                      size="small"
                      data-test="approve"
                      (onClick)="approve([v], v.warnings.length > 0)"
                      i18n-label="@@record.approve"
                    />
                    <p-button
                      label="Approve, pass to HR"
                      [text]="true"
                      size="small"
                      (onClick)="toHr(v)"
                      i18n-label="@@settlement.toHr"
                    />
                  }
                </td>
              </tr>
            } @empty {
              <tr>
                <td [attr.colspan]="columns.length + 4" i18n="@@department.empty">Nobody to show.</td>
              </tr>
            }
          </tbody>
        </table>
      </div>
      <cw-request-dialog
        [(visible)]="dialog"
        title="Approve and pass to HR"
        i18n-title="@@settlement.toHrTitle"
        (submitted)="sendToHr($event)"
      />
    </section>
  `,
  styles: `
    .settlement {
      display: grid;
      grid-template-columns: 16rem 1fr;
      gap: 1rem;
      padding: 1rem;
    }
    .controls {
      display: flex;
      gap: 1rem;
      align-items: center;
      margin-bottom: 0.75rem;
    }
    table {
      border-collapse: collapse;
      width: 100%;
    }
    td,
    th {
      text-align: left;
      padding: 0.25rem 0.5rem;
      border-bottom: 1px solid var(--cw-track);
      vertical-align: top;
    }
    .tag {
      display: inline-block;
      margin-right: 0.5rem;
      font-size: 0.85em;
    }
    .warning,
    .overdue {
      color: var(--p-orange-600, #c2410c);
    }
  `,
})
export class Settlement {
  private readonly worktime = inject(WorktimeApi);
  private readonly organization = inject(OrganizationApi);
  private readonly changes = inject(ChangesService);
  private readonly session = inject(SessionStore);

  protected readonly columns = COLUMNS;
  protected readonly measureText = measureText;
  protected readonly hoursAndMinutes = hoursAndMinutes;
  protected readonly issueText = issueText;
  protected readonly stateText = stateText;
  private readonly today = new Date().toISOString().slice(0, 10);
  protected readonly selected = signal<string | null>(null);
  protected readonly day = signal<string | null>(null);
  protected readonly picked = signal(new Set<string>());
  protected readonly error = signal('');
  protected readonly failed = signal<Outcome[]>([]);
  protected readonly dialog = signal(false);
  private readonly version = signal(0);
  private target: PeriodView | null = null;

  private readonly departments = rxResource({ stream: () => this.organization.listDepartments() });
  protected readonly nodes = computed(() =>
    tree(this.departments.hasValue() ? this.departments.value() : [], this.day() ?? this.today),
  );

  private readonly current = rxResource({
    params: () => {
      const id = this.selected();
      return id && !this.day() ? id : undefined;
    },
    stream: ({ params }) => this.worktime.departmentSettlements({ id: params, periodContaining: this.today }),
  });
  private readonly settlements = rxResource({
    params: () => {
      const id = this.selected();
      const day = this.day();
      return id && day ? { id, day, v: this.version() } : undefined;
    },
    stream: ({ params }) =>
      this.worktime.departmentSettlements({ id: params.id, periodContaining: params.day }).pipe(map((s) => s.items)),
  });
  protected readonly items = computed(() => (this.settlements.hasValue() ? this.settlements.value() : []));
  protected readonly chosen = computed(() =>
    this.items().filter((v) => this.picked().has(v.employmentId) && this.bulk(v)),
  );
  private readonly people = computed(() => [
    ...new Set(this.items().flatMap((v) => [v.personId, ...(v.lastApproval ? [v.lastApproval.author] : [])])),
  ]);
  private readonly names = rxResource({
    params: () => this.people(),
    stream: ({ params }) =>
      params.length === 0
        ? of(new Map<string, string>())
        : this.organization
            .listPersons({ id: params.slice(0, 500) })
            .pipe(map((p) => new Map(p.items.map((x) => [x.id, `${x.lastName} ${x.firstName}`])))),
  });

  constructor() {
    effect(() => {
      const first = this.nodes()[0];
      if (!this.selected() && first) {
        this.selected.set(first.id);
      }
    });
    effect(() => {
      if (this.current.hasValue() && !this.day()) {
        this.day.set(defaultDay(this.current.value().items, this.today));
      }
    });
    effect((cleanup) => {
      const persons = [...new Set(this.items().map((v) => v.personId))].slice(0, 500);
      if (persons.length === 0) {
        return;
      }
      const sub = this.changes.watch('worktime', persons).subscribe((e) => {
        if (e.event === 'changed') {
          this.version.update((v) => v + 1);
        }
      });
      cleanup(() => sub.unsubscribe());
    });
  }

  private me(): string | undefined {
    return this.session.person()?.personId;
  }

  protected approvable(v: PeriodView): boolean {
    return approvable(v, this.me());
  }

  protected bulk(v: PeriodView): boolean {
    return bulkApprovable(v, this.me());
  }

  protected warningText(w: string): string {
    return warningTexts[w]?.() ?? w;
  }

  protected hrText(h: string): string {
    return hrTexts[h]?.() ?? h;
  }

  protected name(id: string): string {
    return (this.names.hasValue() ? this.names.value().get(id) : undefined) ?? id.slice(0, 8);
  }

  protected personOf(employmentId: string): string {
    return this.items().find((v) => v.employmentId === employmentId)?.personId ?? employmentId;
  }

  protected toggle(id: string): void {
    const next = new Set(this.picked());
    if (!next.delete(id)) {
      next.add(id);
    }
    this.picked.set(next);
  }

  protected toHr(v: PeriodView): void {
    this.target = v;
    this.dialog.set(true);
  }

  protected async sendToHr(draft: RequestDraft): Promise<void> {
    if (this.target) {
      await this.approve([this.target], this.target.warnings.length > 0, draft.reason);
    }
  }

  async approve(views: readonly PeriodView[], acceptWarnings: boolean, comment?: string): Promise<void> {
    this.error.set('');
    try {
      const result = await firstValueFrom(
        this.worktime.approve({
          newApprovals: {
            items: views.map((v) => ({ employmentId: v.employmentId, periodStart: v.periodStart })),
            acceptWarnings,
            toHr: comment !== undefined,
            comment: comment ?? null,
          },
        }),
      );
      this.failed.set(result.results.filter((o) => !o.approved));
      this.picked.set(new Set());
      this.version.update((v) => v + 1);
    } catch (e) {
      this.error.set(e instanceof Error ? e.message : String(e));
    }
  }
}
