import { ChangeDetectionStrategy, Component, computed, inject, signal } from '@angular/core';
import { rxResource } from '@angular/core/rxjs-interop';
import { Router, RouterLink } from '@angular/router';
import { ButtonModule } from 'primeng/button';
import { MessageModule } from 'primeng/message';
import { Observable, firstValueFrom, map, of, switchMap } from 'rxjs';

import { DefaultService as OrganizationApi, Person, PersonPage } from '../../../api/organization';
import { Can } from '../../core/permissions';
import { ApiProblem } from '../../core/problems';
import { tree } from '../../shared/tree';
import { DepartmentTree } from '../../shared/ui/department-tree';

const accountTexts: Record<string, () => string> = {
  none: () => $localize`:@@account.none:no account`,
  pending: () => $localize`:@@account.pending:being created`,
  invited: () => $localize`:@@account.invited:invitation sent`,
  failed: () => $localize`:@@account.failed:creation failed`,
  active: () => $localize`:@@account.active:active`,
  blocked: () => $localize`:@@account.blocked:blocked`,
};

export function accountText(state: string): string {
  return accountTexts[state]?.() ?? state;
}

export type Filter = { kind: 'search'; q: string } | { kind: 'department'; id: string } | { kind: 'due' };

export function personsOf(api: OrganizationApi, filter: Filter, today: string): Observable<Person[]> {
  switch (filter.kind) {
    case 'due':
      return api.listPersonsDueForDeletion({}).pipe(map((p: PersonPage) => p.items));
    case 'department':
      return api.listEmployments({ departmentId: filter.id, on: today, limit: 500 }).pipe(
        switchMap((page) => {
          const ids = [...new Set(page.items.map((e) => e.personId))];
          return ids.length === 0 ? of([]) : api.listPersons({ id: ids }).pipe(map((p) => p.items));
        }),
      );
    default:
      return api.listPersons({ q: filter.q || undefined, limit: 100 }).pipe(map((p) => p.items));
  }
}

@Component({
  selector: 'cw-people',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [ButtonModule, Can, DepartmentTree, MessageModule, RouterLink],
  styles: `
    :host {
      display: block;
      padding: 1rem;
    }
    .people {
      display: grid;
      grid-template-columns: 16rem 1fr;
      gap: 1rem;
    }
    .controls,
    form,
    .actions,
    .links,
    .counts {
      display: flex;
      flex-wrap: wrap;
      gap: 0.75rem;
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
    .tag {
      margin-right: 0.5rem;
    }
    .error,
    tr.error {
      color: var(--p-red-700, #b91c1c);
    }
  `,
  template: `
    <section class="people">
      <aside>
        <cw-department-tree [nodes]="nodes()" [selected]="department()" (selectedChange)="department.set($event)" />
      </aside>
      <div class="main">
        <h1 i18n="@@people.title">People and employments</h1>
        <div class="controls">
          <input
            type="search"
            placeholder="Surname, employee number or login"
            i18n-placeholder="@@people.search"
            data-test="search"
            [value]="q()"
            (input)="search($any($event.target).value)"
          />
          <label>
            <input type="checkbox" [checked]="due()" (change)="due.set(!due())" data-test="due" />
            <span i18n="@@people.due">Due for deletion</span>
          </label>
          <a *cwCan="['person.manage']" routerLink="/people/import" i18n="@@people.import">Import</a>
        </div>
        <form *cwCan="['person.manage']" class="new" (submit)="create($event)">
          <input name="firstName" required placeholder="First name" i18n-placeholder="@@person.firstName" />
          <input name="lastName" required placeholder="Last name" i18n-placeholder="@@person.lastName" />
          <input name="employeeNumber" placeholder="Employee number" i18n-placeholder="@@person.employeeNumber" />
          <input name="email" type="email" placeholder="E-mail" i18n-placeholder="@@person.email" />
          <p-button type="submit" label="Add person" data-test="add" i18n-label="@@people.add" />
        </form>
        @if (error(); as e) {
          <p-message severity="error">{{ e }}</p-message>
        }
        <table data-test="people">
          <thead>
            <tr>
              <th i18n="@@department.person">Person</th>
              <th i18n="@@person.employeeNumber">Employee number</th>
              <th i18n="@@person.login">Login</th>
              <th i18n="@@person.account">Account</th>
            </tr>
          </thead>
          <tbody>
            @for (p of (people.hasValue() ? people.value() : undefined) ?? []; track p.id) {
              <tr>
                <td>
                  <a [routerLink]="['/people', p.id]">{{ p.lastName }} {{ p.firstName }}</a>
                </td>
                <td>{{ p.employeeNumber ?? '' }}</td>
                <td>{{ p.login ?? '' }}</td>
                <td>{{ accountText(p.accountState) }}</td>
              </tr>
            }
          </tbody>
        </table>
      </div>
    </section>
  `,
})
export class People {
  private readonly api = inject(OrganizationApi);
  private readonly router = inject(Router);
  private readonly today = new Date().toISOString().slice(0, 10);
  readonly q = signal('');
  private readonly query = signal('');
  readonly department = signal<string | null>(null);
  readonly due = signal(false);
  readonly error = signal<string | null>(null);
  private timer: ReturnType<typeof setTimeout> | undefined;
  readonly accountText = accountText;

  private readonly departments = rxResource({ stream: () => this.api.listDepartments() });
  readonly nodes = computed(() =>
    tree((this.departments.hasValue() ? this.departments.value() : undefined) ?? [], this.today),
  );
  readonly filter = computed<Filter>(() => {
    if (this.due()) {
      return { kind: 'due' };
    }
    const id = this.department();
    return id && !this.query() ? { kind: 'department', id } : { kind: 'search', q: this.query() };
  });
  readonly people = rxResource({
    params: () => this.filter(),
    stream: ({ params }) => personsOf(this.api, params, this.today),
  });

  search(value: string): void {
    this.q.set(value);
    clearTimeout(this.timer);
    this.timer = setTimeout(() => this.query.set(value.trim()), 300);
  }

  async create(event: Event): Promise<void> {
    event.preventDefault();
    const data = new FormData(event.target as HTMLFormElement);
    const text = (k: string) => String(data.get(k) ?? '').trim() || undefined;
    try {
      const p = await firstValueFrom(
        this.api.createPerson({
          personInput: {
            firstName: text('firstName') ?? '',
            lastName: text('lastName') ?? '',
            employeeNumber: text('employeeNumber'),
            email: text('email'),
          },
        }),
      );
      await this.router.navigate(['/people', p.id]);
    } catch (e) {
      this.error.set(e instanceof ApiProblem ? e.message : String(e));
    }
  }
}
