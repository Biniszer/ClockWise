import { DatePipe } from '@angular/common';
import { ChangeDetectionStrategy, Component, computed, inject, signal } from '@angular/core';
import { rxResource, toSignal } from '@angular/core/rxjs-interop';
import { ActivatedRoute } from '@angular/router';
import { ButtonModule } from 'primeng/button';
import { MessageModule } from 'primeng/message';
import { Observable, catchError, firstValueFrom, forkJoin, map, of, switchMap, tap } from 'rxjs';

import { PERMISSIONS } from '../../../api/permissions';
import {
  AccessOperation,
  AccessRequestStatus,
  AuditEntry,
  AuditEntryKindEnum,
  DepartmentAccess,
  DefaultService as OrganizationApi,
  Person,
  PersonAccountStateEnum,
  Role,
  RoleAssignment,
  Scope,
  ScopeKindEnum,
} from '../../../api/organization';
import { ApiProblem } from '../../core/problems';
import { operationText, statusText } from '../../shared/access-text';
import { tree } from '../../shared/tree';
import { DepartmentTree } from '../../shared/ui/department-tree';
import { accountText } from '../people/people';
import { permissionText } from './permission-texts';

export type Tab = 'roles' | 'grants' | 'access' | 'audit';

export function byService(): { service: string; names: string[] }[] {
  const groups = new Map<string, string[]>();
  for (const p of PERMISSIONS) {
    groups.set(p.service, [...(groups.get(p.service) ?? []), p.name]);
  }
  return [...groups].map(([service, names]) => ({ service, names }));
}

export function scopeOf(kind: string, departments: readonly string[], subtree: boolean): Scope {
  return kind === 'departments'
    ? {
        kind: ScopeKindEnum.Departments,
        departments: departments.map((departmentId) => ({ departmentId, includeSubtree: subtree })),
      }
    : { kind: kind as ScopeKindEnum };
}

const viaTexts: Record<string, () => string> = {
  direct: () => $localize`:@@roles.via.direct:this department`,
  ancestor: () => $localize`:@@roles.via.ancestor:a parent department with its subtree`,
  organization: () => $localize`:@@roles.via.organization:the whole organization`,
};

@Component({
  selector: 'cw-roles',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [ButtonModule, DatePipe, DepartmentTree, MessageModule],
  styles: `
    :host {
      display: block;
      padding: 1rem;
    }
    nav,
    form,
    .row {
      display: flex;
      flex-wrap: wrap;
      gap: 0.75rem;
      align-items: center;
      margin: 0.5rem 0;
    }
    .split {
      display: grid;
      grid-template-columns: 16rem 1fr;
      gap: 1rem;
    }
    fieldset label {
      display: block;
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
    nav button.active {
      font-weight: 600;
      text-decoration: underline;
    }
  `,
  template: `
    <h1 i18n="@@roles.title">Roles and grants</h1>
    <nav>
      <button type="button" [class.active]="tab() === 'roles'" (click)="tab.set('roles')" i18n="@@roles.tab.roles">
        Roles
      </button>
      <button
        type="button"
        [class.active]="tab() === 'grants'"
        (click)="tab.set('grants')"
        data-test="tab-grants"
        i18n="@@roles.tab.grants"
      >
        Grants
      </button>
      <button
        type="button"
        [class.active]="tab() === 'access'"
        (click)="tab.set('access')"
        data-test="tab-access"
        i18n="@@roles.tab.access"
      >
        Who has access
      </button>
      <button
        type="button"
        [class.active]="tab() === 'audit'"
        (click)="tab.set('audit')"
        data-test="tab-audit"
        i18n="@@roles.tab.audit"
      >
        Audit log
      </button>
    </nav>
    @if (error(); as e) {
      <p-message severity="error" data-test="error">{{ e }}</p-message>
    }
    @switch (tab()) {
      @case ('roles') {
        <div class="split">
          <ul>
            @for (r of (roles.hasValue() ? roles.value() : undefined) ?? []; track r.id) {
              <li>
                <a href="" (click)="$event.preventDefault(); editing.set(r)">{{ r.name }}</a>
              </li>
            }
            <li>
              <a href="" (click)="$event.preventDefault(); editing.set(null)" i18n="@@roles.new">New role</a>
            </li>
          </ul>
          <form (submit)="saveRole($event)" data-test="role">
            <input
              name="name"
              required
              [value]="editing()?.name ?? ''"
              placeholder="Role name"
              i18n-placeholder="@@roles.name"
            />
            @for (g of groups; track g.service) {
              <fieldset>
                <legend>{{ g.service }}</legend>
                @for (p of g.names; track p) {
                  <label>
                    <input
                      type="checkbox"
                      name="permission"
                      [value]="p"
                      [checked]="editing()?.permissions?.includes(p)"
                    />
                    <code>{{ p }}</code> — {{ permissionText(p) }}
                  </label>
                }
              </fieldset>
            }
            <p-button type="submit" label="Save role" data-test="save-role" i18n-label="@@roles.save" />
            @if (editing(); as r) {
              <p-button label="Delete role" severity="danger" (onClick)="deleteRole(r)" i18n-label="@@roles.delete" />
            }
          </form>
        </div>
      }
      @case ('grants') {
        <div class="row">
          <input
            type="search"
            placeholder="Find a person"
            i18n-placeholder="@@roles.findPerson"
            data-test="find"
            (change)="search($any($event.target).value)"
          />
          <select (change)="personId.set($any($event.target).value || null)" data-test="person">
            <option value="" i18n="@@roles.choosePerson">— person —</option>
            @for (p of found(); track p.id) {
              <option [value]="p.id" [selected]="p.id === personId()">{{ p.lastName }} {{ p.firstName }}</option>
            }
          </select>
        </div>
        <table data-test="grants">
          <thead>
            <tr>
              <th i18n="@@roles.employment">Employment</th>
              <th i18n="@@roles.role">Role</th>
              <th i18n="@@roles.scope">Scope</th>
              <th></th>
            </tr>
          </thead>
          <tbody>
            @for (a of (grants.hasValue() ? grants.value() : undefined) ?? []; track a.id) {
              <tr>
                <td>{{ employmentStart(a.employmentId) }}</td>
                <td>{{ roleName(a.roleId) }}</td>
                <td>{{ scopeText(a.scope) }}</td>
                <td>
                  <p-button
                    label="Remove"
                    severity="danger"
                    [text]="true"
                    (onClick)="removeGrant(a)"
                    i18n-label="@@roles.remove"
                  />
                </td>
              </tr>
            }
          </tbody>
        </table>
        @if (personId()) {
          <form (submit)="grant($event)" data-test="grant">
            <select name="employment" required>
              @for (e of (employments.hasValue() ? employments.value() : undefined) ?? []; track e.id) {
                <option [value]="e.id">{{ e.startDate }}{{ e.endDate ? ' – ' + e.endDate : '' }}</option>
              }
            </select>
            <select name="role" required>
              @for (r of (roles.hasValue() ? roles.value() : undefined) ?? []; track r.id) {
                <option [value]="r.id">{{ r.name }}</option>
              }
            </select>
            <select name="kind" (change)="kind.set($any($event.target).value)">
              <option value="self" i18n="@@roles.scope.self">own data</option>
              <option value="departments" i18n="@@roles.scope.departments">departments</option>
              <option value="organization" i18n="@@roles.scope.organization">organization</option>
            </select>
            @if (kind() === 'departments') {
              <select name="departments" multiple required>
                @for (d of nodes(); track d.id) {
                  <option [value]="d.id">{{ '— '.repeat(d.depth) }}{{ d.name }}</option>
                }
              </select>
              <label
                ><input type="checkbox" name="subtree" checked />
                <span i18n="@@roles.subtree">with subtree</span></label
              >
            }
            <p-button type="submit" label="Grant" data-test="grant-submit" i18n-label="@@roles.grant" />
          </form>
        }
      }
      @case ('access') {
        <div class="split">
          <cw-department-tree [nodes]="nodes()" [selected]="department()" (selectedChange)="department.set($event)" />
          <div>
            <select (change)="permission.set($any($event.target).value || null)">
              <option value="" i18n="@@roles.anyPermission">— any permission —</option>
              @for (p of permissionNames; track p) {
                <option [value]="p">{{ p }}</option>
              }
            </select>
            <table data-test="access">
              <thead>
                <tr>
                  <th i18n="@@department.person">Person</th>
                  <th i18n="@@roles.role">Role</th>
                  <th i18n="@@roles.via">Through</th>
                </tr>
              </thead>
              <tbody>
                @for (a of (access.hasValue() ? access.value() : undefined) ?? []; track a.assignmentId) {
                  <tr>
                    <td>{{ nameOf(a.personId) }}</td>
                    <td>{{ roleName(a.roleId) }}</td>
                    <td>{{ viaText(a) }}</td>
                  </tr>
                }
              </tbody>
            </table>
          </div>
        </div>
      }
      @case ('audit') {
        <table data-test="audit">
          <thead>
            <tr>
              <th i18n="@@roles.when">When</th>
              <th i18n="@@roles.who">Who</th>
              <th i18n="@@roles.whom">For whom</th>
              <th i18n="@@roles.what">What</th>
            </tr>
          </thead>
          <tbody>
            @for (e of (audit.hasValue() ? audit.value() : undefined) ?? []; track e.id) {
              <tr>
                <td>{{ e.at | date: 'dd.MM.yyyy HH:mm' }}</td>
                <td>{{ e.actorPersonId ? nameOf(e.actorPersonId) : '—' }}</td>
                <td>{{ e.subjectPersonId ? nameOf(e.subjectPersonId) : '' }}</td>
                <td>{{ auditText(e) }}</td>
              </tr>
            }
          </tbody>
        </table>
      }
    }
  `,
})
export class Roles {
  private readonly api = inject(OrganizationApi);
  private readonly query = toSignal(inject(ActivatedRoute).queryParamMap);
  readonly today = new Date().toISOString().slice(0, 10);
  readonly tab = signal<Tab>(this.query()?.get('person') ? 'grants' : 'roles');
  readonly error = signal<string | null>(null);
  readonly editing = signal<Role | null>(null);
  readonly personId = signal<string | null>(this.query()?.get('person') ?? null);
  readonly found = signal<Person[]>([]);
  readonly kind = signal('self');
  readonly department = signal<string | null>(null);
  readonly permission = signal<string | null>(null);
  readonly groups = byService();
  readonly permissionNames = PERMISSIONS.map((p) => p.name);
  readonly permissionText = permissionText;
  private readonly names = signal(new Map<string, string>());

  readonly roles = rxResource({ stream: () => this.api.listRoles({ limit: 200 }).pipe(map((p) => p.items)) });
  private readonly departments = rxResource({ stream: () => this.api.listDepartments() });
  readonly nodes = computed(() =>
    tree((this.departments.hasValue() ? this.departments.value() : undefined) ?? [], this.today),
  );
  readonly employments = rxResource({
    params: () => this.personId() ?? undefined,
    stream: ({ params }) => this.api.listEmployments({ personId: params, limit: 100 }).pipe(map((p) => p.items)),
  });
  readonly grants = rxResource({
    params: () => ((this.employments.hasValue() ? this.employments.value() : undefined) ?? []).map((e) => e.id),
    stream: ({ params }) =>
      params.length === 0
        ? of([] as RoleAssignment[])
        : forkJoin(params.map((employmentId) => this.api.listRoleAssignments({ employmentId, limit: 200 }))).pipe(
            map((pages) => pages.flatMap((p) => p.items)),
          ),
  });
  readonly access = rxResource({
    params: () => (this.department() ? { id: this.department()!, permission: this.permission() } : undefined),
    stream: ({ params }) =>
      this.named(
        this.api.getDepartmentAccess({ id: params.id, on: this.today, permission: params.permission ?? undefined }),
        (a: DepartmentAccess[]) => a.map((x) => x.personId),
      ),
  });
  readonly audit = rxResource({
    params: () => ({ tab: this.tab(), person: this.personId() }),
    stream: ({ params }) =>
      params.tab !== 'audit'
        ? of([] as AuditEntry[])
        : this.named(
            this.api
              .listAssignmentAudit({ personId: params.person ?? undefined, limit: 200 })
              .pipe(map((p) => p.items)),
            (items: AuditEntry[]) =>
              items.flatMap((e) =>
                [e.actorPersonId, e.subjectPersonId, e.approverPersonId].filter((x): x is string => !!x),
              ),
          ),
  });

  private named<T>(source: Observable<T>, ids: (value: T) => string[]): Observable<T> {
    return source.pipe(
      switchMap((value) => {
        const missing = [...new Set(ids(value))].filter((id) => !this.names().has(id)).slice(0, 500);
        if (missing.length === 0) {
          return of(value);
        }
        return this.api.listPersons({ id: missing }).pipe(
          tap((page) => {
            const next = new Map(this.names());
            page.items.forEach((p) => next.set(p.id, `${p.lastName} ${p.firstName}`));
            this.names.set(next);
          }),
          map(() => value),
          catchError(() => of(value)),
        );
      }),
    );
  }

  nameOf(id: string): string {
    return this.names().get(id) ?? id.slice(0, 8);
  }

  roleName(id: string): string {
    return (
      ((this.roles.hasValue() ? this.roles.value() : undefined) ?? []).find((r) => r.id === id)?.name ?? id.slice(0, 8)
    );
  }

  employmentStart(id: string): string {
    return (
      ((this.employments.hasValue() ? this.employments.value() : undefined) ?? []).find((e) => e.id === id)
        ?.startDate ?? id.slice(0, 8)
    );
  }

  scopeText(s: Scope): string {
    switch (s.kind) {
      case ScopeKindEnum.Organization:
        return $localize`:@@roles.scope.organization:organization`;
      case ScopeKindEnum.Departments:
        return (s.departments ?? [])
          .map(
            (d) =>
              ((this.departments.hasValue() ? this.departments.value() : undefined) ?? []).find(
                (x) => x.id === d.departmentId,
              )?.name + (d.includeSubtree ? ' +' : ''),
          )
          .join(', ');
      default:
        return $localize`:@@roles.scope.self:own data`;
    }
  }

  viaText(a: DepartmentAccess): string {
    return viaTexts[a.via]?.() ?? a.via;
  }

  auditText(e: AuditEntry): string {
    const verb = !e.before
      ? $localize`:@@roles.audit.created:created`
      : !e.after
        ? $localize`:@@roles.audit.deleted:deleted`
        : $localize`:@@roles.audit.changed:changed`;
    if (e.kind === AuditEntryKindEnum.Request) {
      const { operation, outcome } = e.after as { operation: AccessOperation; outcome: string };
      const text =
        outcome === 'refused'
          ? $localize`:@@roles.audit.refused:confirmation refused`
          : statusText(outcome as AccessRequestStatus);
      return `${operationText(operation)} — ${text}`;
    }
    if (e.kind === AuditEntryKindEnum.Mail) {
      const after = e.after as { enabled?: boolean };
      return after.enabled === undefined
        ? $localize`:@@roles.audit.mailFailed:a notification was not delivered`
        : after.enabled
          ? $localize`:@@roles.audit.mailOn:e-mail notifications turned on`
          : $localize`:@@roles.audit.mailOff:e-mail notifications turned off`;
    }
    const approver = e.approverPersonId
      ? $localize`:@@roles.audit.approved: (approved by ${this.nameOf(e.approverPersonId)}:name:)`
      : '';
    const single = {
      activation_code: AccessOperation.ActivationCode,
      login_reset: AccessOperation.LoginReset,
      pairing_code: AccessOperation.PairingCode,
    };
    if (e.kind in single) {
      return operationText(single[e.kind as keyof typeof single]) + approver;
    }
    if (e.kind === AuditEntryKindEnum.Account) {
      return (
        $localize`:@@roles.audit.account:account: ${accountText(e.after?.['state'] as PersonAccountStateEnum)}:state:` +
        approver
      );
    }
    const what = e.kind === 'role' ? $localize`:@@roles.audit.role:role` : $localize`:@@roles.audit.assignment:grant`;
    const role = (e.after ?? e.before)?.['roleId'] as string | undefined;
    return `${what} ${verb}${role ? ' — ' + this.roleName(role) : ''}${approver}`;
  }

  async search(q: string): Promise<void> {
    if (q.trim()) {
      this.found.set((await firstValueFrom(this.api.listPersons({ q: q.trim(), limit: 50 }))).items);
    }
  }

  private async act<T>(call: Observable<T>): Promise<boolean> {
    this.error.set(null);
    try {
      await firstValueFrom(call);
      return true;
    } catch (e) {
      this.error.set(e instanceof ApiProblem ? e.message : String(e));
      return false;
    }
  }

  async saveRole(event: Event): Promise<void> {
    event.preventDefault();
    const data = new FormData(event.target as HTMLFormElement);
    const input = { name: String(data.get('name') ?? '').trim(), permissions: data.getAll('permission').map(String) };
    const r = this.editing();
    const ok = await this.act(
      r
        ? this.api.updateRole({ id: r.id, ifMatch: `"${r.version}"`, roleInput: input })
        : this.api.createRole({ roleInput: input }),
    );
    if (ok) {
      this.editing.set(null);
      this.roles.reload();
    }
  }

  async deleteRole(r: Role): Promise<void> {
    if (await this.act(this.api.deleteRole({ id: r.id, ifMatch: `"${r.version}"` }))) {
      this.editing.set(null);
      this.roles.reload();
    }
  }

  async grant(event: Event): Promise<void> {
    event.preventDefault();
    const data = new FormData(event.target as HTMLFormElement);
    const scope = scopeOf(this.kind(), data.getAll('departments').map(String), data.get('subtree') !== null);
    const ok = await this.act(
      this.api.createRoleAssignment({
        roleAssignmentCreate: { employmentId: String(data.get('employment')), roleId: String(data.get('role')), scope },
      }),
    );
    if (ok) {
      this.grants.reload();
    }
  }

  async removeGrant(a: RoleAssignment): Promise<void> {
    if (await this.act(this.api.deleteRoleAssignment({ id: a.id, ifMatch: `"${a.version}"` }))) {
      this.grants.reload();
    }
  }
}
