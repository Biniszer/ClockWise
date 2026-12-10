import { ChangeDetectionStrategy, Component, DestroyRef, computed, effect, inject, signal } from '@angular/core';
import { rxResource } from '@angular/core/rxjs-interop';
import { RouterLink } from '@angular/router';
import { MessageModule } from 'primeng/message';
import { debounceTime, forkJoin, map, of } from 'rxjs';

import { DefaultService as OrganizationApi, Person } from '../../../api/organization';
import { DefaultService as WorktimeApi, OverviewItem } from '../../../api/worktime';
import { ChangesService } from '../../core/changes';
import { issueText } from '../../shared/format';
import { tree } from '../../shared/tree';
import { DepartmentTree } from '../../shared/ui/department-tree';

export const NAMES_PAGE = 500;
export const REFRESH_MS = 5 * 60_000;

const todayTexts: Record<string, () => string> = {
  at_work: () => $localize`:@@today.atWork:At work`,
  on_break: () => $localize`:@@today.onBreak:On a break`,
  late: () => $localize`:@@today.late:Late`,
  absent: () => $localize`:@@today.absent:Absent`,
  on_absence: () => $localize`:@@today.onAbsence:On leave`,
  off_plan: () => $localize`:@@today.offPlan:Off the schedule`,
  off_duty: () => $localize`:@@today.offDuty:Off work`,
};

export function todayText(state: string): string {
  return todayTexts[state]?.() ?? state;
}

export function problemCount(item: OverviewItem): number {
  return Object.values(item.problems).reduce((a, b) => a + b, 0);
}

export function filterItems(items: readonly OverviewItem[], onlyProblems: boolean, kind: string): OverviewItem[] {
  return items.filter((i) => (!onlyProblems || problemCount(i) > 0) && (!kind || (i.problems[kind] ?? 0) > 0));
}

@Component({
  selector: 'cw-department',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [DepartmentTree, MessageModule, RouterLink],
  template: `
    <section class="department">
      <aside>
        <cw-department-tree [nodes]="nodes()" [(selected)]="selected" />
      </aside>
      <div class="main">
        <h1 i18n="@@department.title">Department</h1>
        <div class="controls">
          <label
            ><span i18n="@@department.period">Period containing</span>
            <input type="date" [value]="day()" (change)="day.set($any($event.target).value)" />
          </label>
          <label
            ><input type="checkbox" [checked]="subtree()" (change)="subtree.set($any($event.target).checked)" />
            <span i18n="@@department.subtree">With sub-departments</span></label
          >
        </div>
        <div class="tabs" role="tablist">
          <button
            type="button"
            role="tab"
            [attr.aria-selected]="tab() === 'problems'"
            (click)="tab.set('problems')"
            i18n="@@department.problems"
          >
            Problems
          </button>
          <button
            type="button"
            role="tab"
            [attr.aria-selected]="tab() === 'today'"
            (click)="tab.set('today')"
            i18n="@@department.today"
          >
            Today
          </button>
        </div>
        @if (overview.error()) {
          <p-message severity="error" i18n="@@department.error">The department cannot be shown.</p-message>
        }
        @if (tab() === 'problems') {
          <div class="controls">
            <label
              ><input
                type="checkbox"
                [checked]="onlyProblems()"
                (change)="onlyProblems.set($any($event.target).checked)"
              />
              <span i18n="@@department.onlyProblems">Only with problems</span></label
            >
            <select [value]="kind()" (change)="kind.set($any($event.target).value)" data-test="kind">
              <option value="" i18n="@@department.anyKind">Any problem</option>
              @for (k of kinds(); track k) {
                <option [value]="k">{{ issueText(k) }}</option>
              }
            </select>
          </div>
          <table data-test="problems">
            <thead>
              <tr>
                <th i18n="@@department.person">Person</th>
                <th i18n="@@department.period">Period containing</th>
                <th i18n="@@department.problemsCol">Problems</th>
                <th i18n="@@department.oldest">Oldest</th>
                <th i18n="@@department.pending">Pending requests</th>
              </tr>
            </thead>
            <tbody>
              @for (i of shown(); track i.employmentId) {
                <tr>
                  <td>
                    <a [routerLink]="['/people', i.personId, 'record']">{{ name(i.personId) }}</a>
                  </td>
                  <td>{{ i.period.start }} – {{ i.period.end }}</td>
                  <td>
                    @for (p of entries(i); track p[0]) {
                      <span class="problem">{{ issueText(p[0]) }}: {{ p[1] }}</span>
                    }
                  </td>
                  <td>{{ i.oldestProblem ?? '' }}</td>
                  <td>{{ i.pendingRequests || '' }}</td>
                </tr>
              } @empty {
                <tr>
                  <td colspan="5" i18n="@@department.empty">Nobody to show.</td>
                </tr>
              }
            </tbody>
          </table>
        } @else {
          <table data-test="today">
            <tbody>
              @for (i of items(); track i.employmentId) {
                <tr>
                  <td>
                    <a [routerLink]="['/people', i.personId, 'record']">{{ name(i.personId) }}</a>
                  </td>
                  <td>{{ todayText(i.today.state) }}</td>
                  <td>{{ i.today.since ? i.today.since.slice(11, 16) : '' }}</td>
                </tr>
              } @empty {
                <tr>
                  <td colspan="3" i18n="@@department.empty">Nobody to show.</td>
                </tr>
              }
            </tbody>
          </table>
        }
      </div>
    </section>
  `,
  styles: `
    .department {
      display: grid;
      grid-template-columns: 16rem 1fr;
      gap: 1rem;
      padding: 1rem;
    }
    .controls,
    .tabs {
      display: flex;
      gap: 1rem;
      align-items: center;
      margin-bottom: 0.75rem;
    }
    .tabs [aria-selected='true'] {
      font-weight: 600;
      text-decoration: underline;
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
    }
    .problem {
      margin-right: 0.75rem;
    }
  `,
})
export class Department {
  private readonly worktime = inject(WorktimeApi);
  private readonly organization = inject(OrganizationApi);
  private readonly changes = inject(ChangesService);

  protected readonly issueText = issueText;
  protected readonly todayText = todayText;
  protected readonly day = signal(new Date().toISOString().slice(0, 10));
  protected readonly selected = signal<string | null>(null);
  protected readonly subtree = signal(true);
  protected readonly tab = signal<'problems' | 'today'>('problems');
  protected readonly onlyProblems = signal(true);
  protected readonly kind = signal('');
  private readonly version = signal(0);

  private readonly departments = rxResource({ stream: () => this.organization.listDepartments() });
  protected readonly nodes = computed(() =>
    tree(this.departments.hasValue() ? this.departments.value() : [], this.day()),
  );

  protected readonly overview = rxResource({
    params: () => {
      const id = this.selected();
      return id ? { id, periodContaining: this.day(), subtree: this.subtree(), v: this.version() } : undefined;
    },
    stream: ({ params }) =>
      this.worktime
        .departmentOverview({ id: params.id, periodContaining: params.periodContaining, subtree: params.subtree })
        .pipe(map((o) => o.items)),
  });
  protected readonly items = computed(() => (this.overview.hasValue() ? this.overview.value() : []));
  protected readonly shown = computed(() => filterItems(this.items(), this.onlyProblems(), this.kind()));
  protected readonly kinds = computed(() => [...new Set(this.items().flatMap((i) => Object.keys(i.problems)))].sort());
  private readonly persons = computed(() => [...new Set(this.items().map((i) => i.personId))]);

  private readonly names = rxResource({
    params: () => this.persons(),
    stream: ({ params }) => {
      const chunks: string[][] = [];
      for (let i = 0; i < params.length; i += NAMES_PAGE) {
        chunks.push(params.slice(i, i + NAMES_PAGE));
      }
      return chunks.length === 0
        ? of(new Map<string, Person>())
        : forkJoin(chunks.map((id) => this.organization.listPersons({ id }))).pipe(
            map((pages) => new Map(pages.flatMap((p) => p.items).map((p) => [p.id, p] as const))),
          );
    },
  });

  constructor() {
    effect(() => {
      const first = this.nodes()[0];
      if (!this.selected() && first) {
        this.selected.set(first.id);
      }
    });
    effect((cleanup) => {
      const persons = this.persons().slice(0, NAMES_PAGE);
      if (persons.length === 0) {
        return;
      }
      const sub = this.changes
        .watch('worktime', persons)
        .pipe(debounceTime(2000))
        .subscribe((e) => {
          if (e.event === 'changed') {
            this.version.update((v) => v + 1);
          }
        });
      cleanup(() => sub.unsubscribe());
    });
    const timer = setInterval(() => this.version.update((v) => v + 1), REFRESH_MS);
    inject(DestroyRef).onDestroy(() => clearInterval(timer));
  }

  protected name(personId: string): string {
    const p = this.names.hasValue() ? this.names.value().get(personId) : undefined;
    return p ? `${p.lastName} ${p.firstName}` : personId.slice(0, 8);
  }

  protected entries(item: OverviewItem): [string, number][] {
    return Object.entries(item.problems);
  }
}
