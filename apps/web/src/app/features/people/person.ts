import { ChangeDetectionStrategy, Component, computed, inject, signal } from '@angular/core';
import { rxResource, toSignal } from '@angular/core/rxjs-interop';
import { ActivatedRoute, Router, RouterLink } from '@angular/router';
import { ButtonModule } from 'primeng/button';
import { MessageModule } from 'primeng/message';
import { Observable, catchError, firstValueFrom, of } from 'rxjs';

import { DefaultService as AbsencesApi } from '../../../api/absences';
import { Employment, Fraction, DefaultService as OrganizationApi, Person, Warning } from '../../../api/organization';
import { PolicyStatus, DefaultService as WorktimeApi } from '../../../api/worktime';
import { Can } from '../../core/permissions';
import { ApiProblem } from '../../core/problems';
import { tree } from '../../shared/tree';
import { PolicyAssignment } from '../../shared/ui/policy-assignment';
import { accountText } from './people';

export function valueOn<T extends { from: string }>(entries: readonly T[], day: string): T | undefined {
  return (
    [...entries]
      .sort((a, b) => a.from.localeCompare(b.from))
      .filter((e) => e.from <= day)
      .pop() ?? entries[0]
  );
}

export function parseFraction(text: string): Fraction | null {
  const t = text.trim().replace(',', '.');
  const slash = /^(\d+)\/(\d+)$/.exec(t);
  if (slash) {
    const [n, d] = [Number(slash[1]), Number(slash[2])];
    return n > 0 && d > 0 && n <= d ? { numerator: n, denominator: d } : null;
  }
  const value = Number(t);
  if (!Number.isFinite(value) || value <= 0 || value > 1) {
    return null;
  }
  for (const d of [1, 2, 3, 4, 5, 8, 10, 16, 20, 25, 40, 50, 100, 1000]) {
    const n = Math.round(value * d);
    if (Math.abs(n / d - value) < 1e-9) {
      return { numerator: n, denominator: d };
    }
  }
  return null;
}

export function fractionText(f: Fraction | undefined): string {
  return f ? `${f.numerator}/${f.denominator}` : '';
}

const warningTexts: Record<string, () => string> = {
  fte_sum_exceeded: () => $localize`:@@person.warning.fteSum:The person's FTEs add up to more than 1.`,
  role_assignments_to_review: () =>
    $localize`:@@person.warning.assignments:Review the role grants after the department change.`,
};

export function warningText(w: Warning): string {
  return warningTexts[w.code]?.() ?? w.code;
}

type AxisKind = 'department' | 'fte' | 'end';

@Component({
  selector: 'cw-person',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [ButtonModule, Can, MessageModule, PolicyAssignment, RouterLink],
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
    <section class="person">
      <a routerLink="/people" i18n="@@people.back">← People</a>
      @if (person.hasValue() ? person.value() : undefined; as p) {
        <h1>{{ p.lastName }} {{ p.firstName }}</h1>
        @if (error(); as e) {
          <p-message severity="error" data-test="error">{{ e }}</p-message>
        }
        @for (w of warnings(); track w.code) {
          <p-message severity="warn">{{ warningText(w) }}</p-message>
        }
        <nav class="links">
          <a [routerLink]="['/people', p.id, 'record']" i18n="@@person.record">Attendance record</a>
          <a [routerLink]="['/people', p.id, 'period']" i18n="@@person.period">Period</a>
          <a [routerLink]="['/badges']" [queryParams]="{ person: p.id }" i18n="@@person.badges">Badges</a>
          <a [routerLink]="['/roles']" [queryParams]="{ person: p.id }" i18n="@@person.roles">Roles</a>
        </nav>

        <h2 i18n="@@person.data">Personal data</h2>
        <form (submit)="save($event, p)" data-test="data">
          <input name="firstName" [value]="p.firstName" required />
          <input name="lastName" [value]="p.lastName" required />
          <input
            name="employeeNumber"
            [value]="p.employeeNumber ?? ''"
            i18n-placeholder="@@person.employeeNumber"
            placeholder="Employee number"
          />
          <input
            name="email"
            type="email"
            [value]="p.email ?? ''"
            i18n-placeholder="@@person.email"
            placeholder="E-mail"
          />
          <p-button *cwCan="['person.manage']" type="submit" label="Save" i18n-label="@@person.save" />
        </form>

        <h2 i18n="@@person.account">Account</h2>
        <p data-test="account">{{ accountText(p.accountState) }} {{ p.login ? '(' + p.login + ')' : '' }}</p>
        <div *cwCan="['person.manage']" class="actions">
          @switch (p.accountState) {
            @case ('none') {
              <input #login placeholder="Login" i18n-placeholder="@@person.login" />
              <p-button
                label="Create account"
                data-test="request"
                (onClick)="requestAccount(p, login.value)"
                i18n-label="@@person.createAccount"
              />
            }
            @case ('failed') {
              <input #login [value]="p.login ?? ''" />
              <p-button
                label="Create account"
                (onClick)="requestAccount(p, login.value)"
                i18n-label="@@person.createAccount"
              />
            }
            @case ('invited') {
              <p-button
                label="Activation code"
                data-test="code"
                (onClick)="activationCode(p)"
                i18n-label="@@person.activationCode"
              />
              <p-button
                label="Reset login"
                severity="danger"
                data-test="reset"
                (onClick)="resetLogin(p)"
                i18n-label="@@person.reset"
              />
              <p-button
                label="Block"
                severity="danger"
                data-test="block"
                (onClick)="block(p, true)"
                i18n-label="@@person.block"
              />
            }
            @case ('active') {
              <p-button
                label="Reset login"
                severity="danger"
                data-test="reset"
                (onClick)="resetLogin(p)"
                i18n-label="@@person.reset"
              />
              <p-button
                label="Block"
                severity="danger"
                data-test="block"
                (onClick)="block(p, true)"
                i18n-label="@@person.block"
              />
            }
            @case ('blocked') {
              <p-button label="Unblock" data-test="unblock" (onClick)="block(p, false)" i18n-label="@@person.unblock" />
            }
          }
        </div>

        <form *cwCan="['person.manage']" (submit)="setAccountEmail($event, p)" data-test="account-email">
          <label>
            <span i18n="@@person.accountEmail">Address for notifications about the account</span>
            <input name="accountEmail" type="email" [value]="p.accountEmail ?? ''" />
          </label>
          <p-button type="submit" label="Change address" i18n-label="@@person.changeAccountEmail" />
        </form>

        <h2 i18n="@@person.employments">Employments</h2>
        <table data-test="employments">
          <thead>
            <tr>
              <th i18n="@@employment.from">From</th>
              <th i18n="@@employment.to">To</th>
              <th i18n="@@employment.department">Department</th>
              <th i18n="@@employment.fte">FTE</th>
              <th i18n="@@employment.pool">Leave pool {{ year() }}</th>
            </tr>
          </thead>
          <tbody>
            @for (e of employmentList(); track e.id) {
              <tr>
                <td>{{ e.startDate }}</td>
                <td>{{ e.endDate ?? '' }}</td>
                <td>{{ departmentName(valueOn(e.department, today)?.departmentId) }}</td>
                <td>{{ fractionText(valueOn(e.fte, today)?.fte.fraction) }}</td>
                <td>{{ poolText(e.id) }}</td>
              </tr>
            }
          </tbody>
        </table>

        <ng-container *cwCan="['policy.configure']">
          <h3 i18n="@@person.policyOverride">Policy override</h3>
          @for (e of employmentList(); track e.id) {
            <p>{{ e.startDate }} – {{ e.endDate ?? '…' }}</p>
            <cw-policy-assignment
              [target]="{ kind: 'employment', id: e.id }"
              [policies]="(policies.hasValue() ? policies.value() : undefined) ?? []"
            />
          }
        </ng-container>

        <form *cwCan="['employment.manage']" (submit)="change($event)" class="change" data-test="change">
          <select name="employment" required>
            @for (e of employmentList(); track e.id) {
              <option [value]="e.id">{{ e.startDate }}</option>
            }
          </select>
          <select name="kind" #kind (change)="axis.set($any(kind.value))">
            <option value="department" i18n="@@employment.department">Department</option>
            <option value="fte" i18n="@@employment.fte">FTE</option>
            <option value="end" i18n="@@employment.end">End date</option>
          </select>
          <input name="from" type="date" required />
          @switch (axis()) {
            @case ('department') {
              <select name="value" required>
                @for (d of nodes(); track d.id) {
                  <option [value]="d.id">{{ '— '.repeat(d.depth) }}{{ d.name }}</option>
                }
              </select>
            }
            @case ('fte') {
              <input name="value" placeholder="1/2" required />
            }
          }
          <p-button type="submit" label="Change from date" i18n-label="@@employment.changeFrom" />
        </form>

        <form *cwCan="['employment.manage']" (submit)="addEmployment($event, p)" class="new" data-test="new-employment">
          <input name="start" type="date" required />
          <input name="end" type="date" />
          <select name="department" required>
            @for (d of nodes(); track d.id) {
              <option [value]="d.id">{{ '— '.repeat(d.depth) }}{{ d.name }}</option>
            }
          </select>
          <input name="fte" value="1/1" required />
          <p-button type="submit" label="Add employment" i18n-label="@@employment.add" />
        </form>

        <form *cwCan="['leave_entitlement.manage']" (submit)="setPool($event)" class="pool" data-test="pool">
          <h3 i18n="@@person.pool">Leave pool</h3>
          <select name="employment" required>
            @for (e of employmentList(); track e.id) {
              <option [value]="e.id">{{ e.startDate }}</option>
            }
          </select>
          <input name="year" type="number" [value]="year()" (change)="year.set(+$any($event.target).value)" required />
          <input
            name="days"
            type="number"
            min="0"
            max="100"
            required
            placeholder="Days after proportions"
            i18n-placeholder="@@pool.days"
          />
          <input
            name="carriedOver"
            type="number"
            min="0"
            step="0.5"
            placeholder="Carried over (h)"
            i18n-placeholder="@@pool.carriedOver"
          />
          <input
            name="usedOutside"
            type="number"
            min="0"
            step="0.5"
            placeholder="Used outside (h)"
            i18n-placeholder="@@pool.usedOutside"
          />
          <input
            name="onDemand"
            type="number"
            min="0"
            max="4"
            placeholder="On demand outside (days)"
            i18n-placeholder="@@pool.onDemand"
          />
          <p-button type="submit" label="Save pool" i18n-label="@@pool.save" />
        </form>

        <p-button
          *cwCan="['person.delete']"
          label="Delete person"
          severity="danger"
          data-test="delete"
          (onClick)="remove(p)"
          i18n-label="@@person.delete"
        />
      }
    </section>
  `,
})
export class PersonCard {
  private readonly organization = inject(OrganizationApi);
  private readonly absences = inject(AbsencesApi);
  private readonly worktime = inject(WorktimeApi);
  readonly policies = rxResource({
    stream: () => this.worktime.listPolicies({ status: PolicyStatus.Active }).pipe(catchError(() => of([]))),
  });
  private readonly router = inject(Router);
  private readonly params = toSignal(inject(ActivatedRoute).paramMap);
  readonly personId = computed(() => this.params()?.get('personId') ?? '');
  readonly today = new Date().toISOString().slice(0, 10);
  readonly year = signal(Number(this.today.slice(0, 4)));
  readonly axis = signal<AxisKind>('department');
  readonly error = signal<string | null>(null);
  readonly warnings = signal<Warning[]>([]);
  readonly accountText = accountText;
  readonly warningText = warningText;
  readonly valueOn = valueOn;
  readonly fractionText = fractionText;

  readonly person = rxResource({
    params: () => this.personId(),
    stream: ({ params }) => this.organization.getPerson({ id: params }),
  });
  readonly employments = rxResource({
    params: () => this.personId(),
    stream: ({ params }) => this.organization.listEmployments({ personId: params, limit: 100 }),
  });
  readonly employmentList = computed(
    () => (this.employments.hasValue() ? this.employments.value() : undefined)?.items ?? [],
  );
  private readonly departments = rxResource({ stream: () => this.organization.listDepartments() });
  readonly nodes = computed(() =>
    tree((this.departments.hasValue() ? this.departments.value() : undefined) ?? [], this.today),
  );
  readonly pools = rxResource({
    params: () => ({ person: this.personId(), year: this.year() }),
    stream: ({ params }) => this.absences.getPersonAbsences({ personId: params.person, year: params.year }),
  });

  departmentName(id: string | undefined): string {
    return (
      ((this.departments.hasValue() ? this.departments.value() : undefined) ?? []).find((d) => d.id === id)?.name ?? ''
    );
  }

  poolText(employment: string): string {
    const pool = (this.pools.hasValue() ? this.pools.value() : undefined)?.balances.find(
      (b) => b.employmentId === employment,
    )?.pool;
    if (!pool) {
      return '';
    }
    const h = (m: number) => `${Math.round((m / 60) * 10) / 10} h`;
    return pool.entitlementSet
      ? $localize`:@@pool.summary:${h(pool.entitledMinutes)}:entitled: + ${h(pool.carryOverMinutes)}:carry: carried over, left ${h(pool.remainingMinutes)}:left:`
      : $localize`:@@pool.missing:not set`;
  }

  private async act<T>(call: Observable<T>): Promise<T | undefined> {
    this.error.set(null);
    try {
      return await firstValueFrom(call);
    } catch (e) {
      this.error.set(e instanceof ApiProblem ? e.message : String(e));
      return undefined;
    }
  }

  private reload(): void {
    this.person.reload();
    this.employments.reload();
  }

  async save(event: Event, p: Person): Promise<void> {
    event.preventDefault();
    const data = new FormData(event.target as HTMLFormElement);
    const text = (k: string) => String(data.get(k) ?? '').trim() || undefined;
    await this.act(
      this.organization.updatePerson({
        id: p.id,
        ifMatch: `"${p.version}"`,
        personInput: {
          firstName: text('firstName') ?? '',
          lastName: text('lastName') ?? '',
          employeeNumber: text('employeeNumber'),
          email: text('email'),
        },
      }),
    );
    this.reload();
  }

  async requestAccount(p: Person, login: string): Promise<void> {
    await this.act(
      this.organization.requestPersonAccount({
        id: p.id,
        ifMatch: `"${p.version}"`,
        accountRequest: { login: login.trim(), email: p.accountEmail ?? p.email },
      }),
    );
    this.reload();
  }

  async setAccountEmail(event: Event, p: Person): Promise<void> {
    event.preventDefault();
    const email = String(new FormData(event.target as HTMLFormElement).get('accountEmail') ?? '').trim() || undefined;
    await this.act(this.organization.setPersonAccountEmail({ id: p.id, accountEmail: { email } }));
    this.reload();
  }

  async activationCode(p: Person): Promise<void> {
    await this.act(this.organization.issueActivationCode({ id: p.id }));
  }

  async block(p: Person, blocked: boolean): Promise<void> {
    await this.act(
      blocked
        ? this.organization.blockPersonAccount({ id: p.id })
        : this.organization.unblockPersonAccount({ id: p.id }),
    );
    this.reload();
  }

  async resetLogin(p: Person): Promise<void> {
    if (
      !confirm(
        $localize`:@@person.resetConfirm:Reset the login of ${p.firstName}:first: ${p.lastName}:last:? The password and second factor stop working at once; issue a new activation code afterwards.`,
      )
    ) {
      return;
    }
    await this.act(this.organization.resetPersonLogin({ id: p.id }));
    this.reload();
  }

  async change(event: Event): Promise<void> {
    event.preventDefault();
    const data = new FormData(event.target as HTMLFormElement);
    const e = this.employmentList().find((x: Employment) => x.id === data.get('employment'));
    const from = String(data.get('from') ?? '');
    const value = String(data.get('value') ?? '');
    if (!e || !from) {
      return;
    }
    const ifMatch = `"${e.version}"`;
    let call: Observable<{ warnings: Warning[] }>;
    if (this.axis() === 'department') {
      call = this.organization.setEmploymentDepartment({
        id: e.id,
        ifMatch,
        departmentChange: { from, departmentId: value },
      });
    } else if (this.axis() === 'fte') {
      const fraction = parseFraction(value);
      if (!fraction) {
        this.error.set($localize`:@@employment.badFte:Enter the FTE like 1/2 or 0.5.`);
        return;
      }
      call = this.organization.setEmploymentFte({ id: e.id, ifMatch, fteChange: { from, fte: { fraction } } });
    } else {
      call = this.organization.setEmploymentDates({
        id: e.id,
        ifMatch,
        employmentDates: { startDate: e.startDate, endDate: from },
      });
    }
    const written = await this.act(call);
    this.warnings.set(written?.warnings ?? []);
    this.reload();
  }

  async addEmployment(event: Event, p: Person): Promise<void> {
    event.preventDefault();
    const data = new FormData(event.target as HTMLFormElement);
    const fraction = parseFraction(String(data.get('fte') ?? ''));
    if (!fraction) {
      this.error.set($localize`:@@employment.badFte:Enter the FTE like 1/2 or 0.5.`);
      return;
    }
    const written = await this.act(
      this.organization.createEmployment({
        employmentCreate: {
          personId: p.id,
          startDate: String(data.get('start')),
          endDate: String(data.get('end') ?? '') || undefined,
          departmentId: String(data.get('department')),
          fte: { fraction },
        },
      }),
    );
    this.warnings.set(written?.warnings ?? []);
    this.reload();
  }

  async setPool(event: Event): Promise<void> {
    event.preventDefault();
    const data = new FormData(event.target as HTMLFormElement);
    const minutes = (k: string) => {
      const v = String(data.get(k) ?? '');
      return v === '' ? undefined : Math.round(Number(v) * 60);
    };
    const onDemand = String(data.get('onDemand') ?? '');
    await this.act(
      this.absences.setEntitlement({
        employmentId: String(data.get('employment')),
        year: Number(data.get('year')),
        entitlement: {
          days: Number(data.get('days')),
          carriedOverMinutes: minutes('carriedOver'),
          usedOutsideMinutes: minutes('usedOutside') ?? 0,
          onDemandUsedOutside: onDemand === '' ? 0 : Number(onDemand),
        },
      }),
    );
    this.pools.reload();
  }

  async remove(p: Person): Promise<void> {
    if (
      !confirm(
        $localize`:@@person.deleteConfirm:Delete ${p.firstName}:first: ${p.lastName}:last: with all employments?`,
      )
    ) {
      return;
    }
    if ((await this.act(this.organization.deletePerson({ id: p.id, ifMatch: `"${p.version}"` }))) !== undefined) {
      await this.router.navigate(['/people']);
    }
  }
}
