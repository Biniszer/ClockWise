import { ChangeDetectionStrategy, Component, computed, inject, signal, viewChild } from '@angular/core';
import { rxResource } from '@angular/core/rxjs-interop';
import { RouterLink } from '@angular/router';
import { ButtonModule } from 'primeng/button';
import { MessageModule } from 'primeng/message';
import { Observable, catchError, firstValueFrom, map, of, switchMap } from 'rxjs';

import { Department, DefaultService as OrganizationApi, Person } from '../../../api/organization';
import { Policy, PolicyImpact, PolicyVersion, DefaultService as WorktimeApi } from '../../../api/worktime';
import { Can, hasAny } from '../../core/permissions';
import { ApiProblem } from '../../core/problems';
import { SessionStore } from '../../core/session.store';
import { parentOn, tree } from '../../shared/tree';
import { DepartmentTree } from '../../shared/ui/department-tree';
import { PolicyAssignment } from '../../shared/ui/policy-assignment';
import { PolicyEditor, Violation, defaultVersion, diff } from './policy-editor';

export interface Unassigned {
  employmentId: string;
  personId: string;
  name: string;
}

export function violationsOf(e: unknown): Violation[] {
  const body = e instanceof ApiProblem ? (e.body as { violations?: Violation[] } | undefined) : undefined;
  return body?.violations ?? [];
}

function unassignedIn(
  worktime: WorktimeApi,
  organization: OrganizationApi,
  department: string,
  today: string,
): Observable<Unassigned[]> {
  return worktime.departmentOverview({ id: department, periodContaining: today, subtree: true }).pipe(
    map((o) => o.items.filter((i) => (i.problems['no_policy'] ?? 0) > 0)),
    switchMap((items) => {
      const ids = [...new Set(items.map((i) => i.personId))];
      const persons: Observable<Person[]> =
        ids.length === 0 ? of([]) : organization.listPersons({ id: ids }).pipe(map((p) => p.items));
      return persons.pipe(
        map((people) => {
          const names = new Map(people.map((p) => [p.id, `${p.lastName} ${p.firstName}`]));
          return items.map((i) => ({
            employmentId: i.employmentId,
            personId: i.personId,
            name: names.get(i.personId) ?? i.personId,
          }));
        }),
      );
    }),
    catchError(() => of([])),
  );
}

interface PendingAssignment {
  department: Department;
  policyId: string;
}

@Component({
  selector: 'cw-organization',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [ButtonModule, Can, DepartmentTree, MessageModule, PolicyAssignment, PolicyEditor, RouterLink],
  styles: `
    :host {
      display: block;
      padding: 1rem;
    }
    .layout {
      display: grid;
      grid-template-columns: 16rem 1fr;
      gap: 1rem;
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
    tr.differs {
      font-weight: 600;
      background: var(--p-yellow-50, #fefce8);
    }
    .muted {
      color: var(--p-text-muted-color, #6b7280);
    }
  `,
  template: `
    <h1 i18n="@@organization.title">Departments and policies</h1>
    @if (error(); as e) {
      <p-message severity="error" data-test="error">{{ e }}</p-message>
    }
    @if (retry(); as r) {
      <p-message severity="warn" data-test="retry-message" i18n="@@organization.retryText"
        >The department {{ r.department.name }} was created, but the policy was not assigned.</p-message
      >
      <p-button
        label="Assign the policy again"
        (onClick)="assignNew(r)"
        data-test="retry"
        i18n-label="@@organization.retry"
      />
    }

    <div class="layout">
      <aside>
        <label class="row">
          <span i18n="@@organization.on">Structure on</span>
          <input type="date" [value]="day()" (change)="day.set($any($event.target).value || today)" data-test="on" />
        </label>
        <cw-department-tree [nodes]="nodes()" [selected]="selectedId()" (selectedChange)="selectedId.set($event)" />
      </aside>

      <div>
        @if (selected(); as d) {
          <section data-test="department">
            <h2>{{ d.name }}</h2>
            <p class="muted" i18n="@@organization.since">Since {{ d.startDate }}</p>
            <ng-container *cwCan="['department.manage']">
              <form class="row" (submit)="rename($event, d)">
                <input name="name" required [value]="d.name" data-test="rename-name" />
                <p-button type="submit" label="Rename" data-test="rename" i18n-label="@@organization.rename" />
              </form>
              <h3 i18n="@@organization.parent">Place in the structure</h3>
              <ul>
                @for (p of d.parent; track p.from) {
                  <li>{{ p.from }}: {{ nameOf(p.parentId) }}</li>
                }
              </ul>
              <form class="row" (submit)="move($event, d)">
                <select name="parent" data-test="move-parent">
                  @for (n of nodes(); track n.id) {
                    @if (n.id !== d.id) {
                      <option [value]="n.id">{{ n.name }}</option>
                    }
                  }
                </select>
                <input type="date" name="from" required [value]="today" />
                <p-button type="submit" label="Move" data-test="move" i18n-label="@@organization.move" />
              </form>
              @if (isRoot(d)) {
                <h3 i18n="@@organization.timeZone">Time zone</h3>
                <ul>
                  @for (z of d.timeZone; track z.from) {
                    <li>{{ z.from }}: {{ z.timeZone ?? '—' }}</li>
                  }
                </ul>
                <form class="row" (submit)="setZone($event, d)">
                  <input name="zone" required placeholder="Europe/Warsaw" />
                  <input type="date" name="from" required [value]="today" />
                  <p-button type="submit" label="Set" i18n-label="@@organization.setZone" />
                </form>
              }
            </ng-container>

            <ng-container *cwCan="['policy.configure']">
              <h3 i18n="@@organization.departmentPolicy">Department policy</h3>
              <cw-policy-assignment [target]="{ kind: 'department', id: d.id }" [policies]="activePolicies()" />
            </ng-container>

            <h3 i18n="@@organization.unassigned">Employments without a policy (they block closing)</h3>
            <ul data-test="unassigned">
              @for (u of (unassigned.hasValue() ? unassigned.value() : undefined) ?? []; track u.employmentId) {
                <li>
                  <a [routerLink]="['/people', u.personId]">{{ u.name }}</a>
                </li>
              } @empty {
                <li class="muted" i18n="@@organization.allAssigned">All employments have a policy.</li>
              }
            </ul>

            <form
              *cwCan="['department.manage']"
              class="row"
              (submit)="createChild($event, d)"
              data-test="new-department"
            >
              <strong i18n="@@organization.newChild">New subdepartment</strong>
              <input name="name" required placeholder="Name" i18n-placeholder="@@organization.name" />
              <input type="date" name="startDate" required [value]="today" />
              <select name="policy" data-test="new-policy-select">
                <option value="" i18n="@@organization.noPolicy">— no policy —</option>
                @for (p of activePolicies(); track p.id) {
                  <option [value]="p.id">{{ p.name }}</option>
                }
              </select>
              <p-button type="submit" label="Add" data-test="add-department" i18n-label="@@organization.add" />
            </form>
          </section>
        } @else {
          <p class="muted" i18n="@@organization.pick">Pick a department in the tree.</p>
        }

        <section *cwCan="['policy.configure']" data-test="policies">
          <h2 i18n="@@organization.policies">Policies</h2>
          <div class="row">
            <select (change)="pickPolicy($any($event.target).value)" data-test="policy-select">
              <option value="" i18n="@@organization.newPolicy">— new policy —</option>
              @for (p of (policies.hasValue() ? policies.value() : undefined) ?? []; track p.id) {
                <option [value]="p.id" [selected]="p.id === policyId()">
                  {{ p.name }}{{ p.status === 'archived' ? ' (archived)' : '' }}
                </option>
              }
            </select>
            @if (policy.hasValue() ? policy.value() : undefined; as p) {
              @if (p.status === 'active') {
                <p-button
                  label="Archive"
                  severity="danger"
                  [text]="true"
                  (onClick)="archive(p)"
                  data-test="archive"
                  i18n-label="@@organization.archive"
                />
              }
            } @else {
              <input
                placeholder="Policy name"
                i18n-placeholder="@@organization.policyName"
                [value]="newName()"
                (input)="newName.set($any($event.target).value)"
                data-test="policy-name"
              />
            }
          </div>

          @if (policy.hasValue() ? policy.value() : undefined; as p) {
            <h3 i18n="@@organization.versions">Versions</h3>
            <table data-test="versions">
              <tbody>
                @for (v of p.versions; track v.validFrom; let i = $index) {
                  <tr>
                    <td>{{ v.validFrom }}</td>
                    <td>
                      <p-button
                        label="Edit from here"
                        [text]="true"
                        (onClick)="base.set(i)"
                        i18n-label="@@organization.editFrom"
                      />
                    </td>
                    <td>
                      <label
                        ><input type="radio" name="a" (change)="compareA.set(i)" [checked]="compareA() === i" />
                        A</label
                      >
                      <label
                        ><input type="radio" name="b" (change)="compareB.set(i)" [checked]="compareB() === i" />
                        B</label
                      >
                    </td>
                  </tr>
                }
              </tbody>
            </table>
            @if (comparison(); as rows) {
              <h3 i18n="@@organization.compare">Comparison</h3>
              <table data-test="comparison">
                <thead>
                  <tr>
                    <th i18n="@@organization.parameter">Parameter</th>
                    <th>A</th>
                    <th>B</th>
                  </tr>
                </thead>
                <tbody>
                  @for (r of rows; track r.key) {
                    <tr [class.differs]="r.differs">
                      <td>{{ r.label }}</td>
                      <td>{{ r.a }}</td>
                      <td>{{ r.b }}</td>
                    </tr>
                  }
                </tbody>
              </table>
            }
          }

          <cw-policy-editor
            [start]="editorStart()"
            [violations]="violations()"
            [minDate]="minDate()"
            [busy]="busy()"
            [submitLabel]="(policy.hasValue() ? policy.value() : undefined) ? saveVersionLabel : createLabel"
            (saved)="save($event)"
          />
          @if (impact(); as i) {
            <p-message severity="warn" data-test="version-impact" i18n="@@organization.versionImpact"
              >The past version touches {{ i.affectedEmployments }} employments and {{ i.closedPeriods }} closed periods
              (they will be marked changed after closing).</p-message
            >
            <p-button
              label="Save anyway"
              severity="warn"
              (onClick)="confirmVersion()"
              data-test="version-confirm"
              i18n-label="@@organization.saveAnyway"
            />
          }
        </section>
      </div>
    </div>
  `,
})
export class Organization {
  private readonly organization = inject(OrganizationApi);
  private readonly worktime = inject(WorktimeApi);
  private readonly session = inject(SessionStore);
  private readonly editor = viewChild(PolicyEditor);
  readonly today = new Date().toISOString().slice(0, 10);
  readonly saveVersionLabel = $localize`:@@policy.saveVersion:Save version`;
  readonly createLabel = $localize`:@@organization.createPolicy:Create policy`;
  readonly day = signal(this.today);
  readonly selectedId = signal<string | null>(null);
  readonly policyId = signal<string | null>(null);
  readonly newName = signal('');
  readonly base = signal<number | null>(null);
  readonly compareA = signal<number | null>(null);
  readonly compareB = signal<number | null>(null);
  readonly violations = signal<Violation[]>([]);
  readonly impact = signal<PolicyImpact | null>(null);
  readonly retry = signal<PendingAssignment | null>(null);
  readonly error = signal<string | null>(null);
  readonly busy = signal(false);
  private pendingVersion: { content: PolicyVersion; validFrom: string } | null = null;
  readonly minDate = computed(() =>
    hasAny(this.session.person()?.permissions ?? [], ['policy.edit_past']) ? null : this.today,
  );

  readonly departments = rxResource({ stream: () => this.organization.listDepartments() });
  readonly nodes = computed(() =>
    tree((this.departments.hasValue() ? this.departments.value() : undefined) ?? [], this.day()),
  );
  readonly selected = computed(
    () =>
      (this.departments.hasValue() ? this.departments.value() : undefined)?.find((d) => d.id === this.selectedId()) ??
      null,
  );
  readonly policies = rxResource({ stream: () => this.worktime.listPolicies() });
  readonly activePolicies = computed(() =>
    ((this.policies.hasValue() ? this.policies.value() : undefined) ?? []).filter((p) => p.status === 'active'),
  );
  readonly policy = rxResource({
    params: () => this.policyId() ?? undefined,
    stream: ({ params }) => this.worktime.getPolicy({ id: params }),
  });
  readonly unassigned = rxResource({
    params: () => this.selectedId() ?? undefined,
    stream: ({ params }) => unassignedIn(this.worktime, this.organization, params, this.today),
  });
  readonly editorStart = computed<PolicyVersion>(() => {
    const versions = (this.policy.hasValue() ? this.policy.value() : undefined)?.versions ?? [];
    const i = this.base() ?? versions.length - 1;
    return versions[i]?.content ?? defaultVersion;
  });
  readonly comparison = computed(() => {
    const versions = (this.policy.hasValue() ? this.policy.value() : undefined)?.versions ?? [];
    const a = versions[this.compareA() ?? -1];
    const b = versions[this.compareB() ?? -1];
    return a && b ? diff(a.content, b.content) : null;
  });

  nameOf(id: string | null): string {
    return id
      ? ((this.departments.hasValue() ? this.departments.value() : undefined)?.find((d) => d.id === id)?.name ?? id)
      : '—';
  }

  isRoot(d: Department): boolean {
    return parentOn(d, this.day()) === null;
  }

  pickPolicy(id: string): void {
    this.policyId.set(id || null);
    this.base.set(null);
    this.compareA.set(null);
    this.compareB.set(null);
    this.violations.set([]);
    this.impact.set(null);
    this.editor()?.reset();
  }

  rename(event: Event, d: Department): Promise<void> {
    event.preventDefault();
    const name = String(new FormData(event.target as HTMLFormElement).get('name')).trim();
    return this.run(async () => {
      await firstValueFrom(
        this.organization.setDepartmentName({ id: d.id, ifMatch: `"${d.version}"`, nameChange: { name } }),
      );
      this.departments.reload();
    });
  }

  move(event: Event, d: Department): Promise<void> {
    event.preventDefault();
    const data = new FormData(event.target as HTMLFormElement);
    return this.run(async () => {
      await firstValueFrom(
        this.organization.setDepartmentParent({
          id: d.id,
          ifMatch: `"${d.version}"`,
          parentChange: { from: String(data.get('from')), parentId: String(data.get('parent')) },
        }),
      );
      this.departments.reload();
    });
  }

  setZone(event: Event, d: Department): Promise<void> {
    event.preventDefault();
    const data = new FormData(event.target as HTMLFormElement);
    return this.run(async () => {
      await firstValueFrom(
        this.organization.setDepartmentTimeZone({
          id: d.id,
          ifMatch: `"${d.version}"`,
          timeZoneChange: { from: String(data.get('from')), timeZone: String(data.get('zone')).trim() },
        }),
      );
      this.departments.reload();
    });
  }

  createChild(event: Event, parent: Department): Promise<void> {
    event.preventDefault();
    const form = event.target as HTMLFormElement;
    const data = new FormData(form);
    const policyId = String(data.get('policy'));
    return this.run(async () => {
      const department = await firstValueFrom(
        this.organization.createDepartment({
          departmentCreate: {
            name: String(data.get('name')).trim(),
            startDate: String(data.get('startDate')),
            parentId: parent.id,
          },
        }),
      );
      form.reset();
      if (policyId) {
        await this.assignNew({ department, policyId });
      }
      this.departments.reload();
      this.selectedId.set(department.id);
    });
  }

  async assignNew(pending: PendingAssignment): Promise<void> {
    try {
      await firstValueFrom(
        this.worktime.assignDepartment({
          id: pending.department.id,
          assignPolicy: { from: pending.department.startDate, policyId: pending.policyId },
        }),
      );
      this.retry.set(null);
    } catch {
      this.retry.set(pending);
    }
  }

  save(version: { content: PolicyVersion; validFrom: string }): Promise<void> {
    return this.saveVersion(version, version.validFrom < this.today, null);
  }

  confirmVersion(): Promise<void> {
    return this.pendingVersion ? this.saveVersion(this.pendingVersion, false, this.impact()) : Promise.resolve();
  }

  archive(p: Policy): Promise<void> {
    return this.run(async () => {
      await firstValueFrom(this.worktime.archivePolicy({ id: p.id }));
      this.policy.reload();
      this.policies.reload();
    });
  }

  private saveVersion(
    version: { content: PolicyVersion; validFrom: string },
    dryRun: boolean,
    acknowledgedImpact: PolicyImpact | null,
  ): Promise<void> {
    const id = this.policyId();
    return this.run(async () => {
      this.violations.set([]);
      try {
        if (!id) {
          const created = await firstValueFrom(
            this.worktime.createPolicy({ newPolicy: { name: this.newName().trim(), firstVersion: version } }),
          );
          this.policies.reload();
          this.policyId.set(created.id);
          this.editor()?.reset();
          return;
        }
        const result = await firstValueFrom(
          this.worktime.addVersion({
            id,
            dryRun: dryRun || undefined,
            newVersion: { ...version, acknowledgedImpact },
          }),
        );
        if (dryRun) {
          this.pendingVersion = version;
          this.impact.set(result);
          return;
        }
        this.pendingVersion = null;
        this.impact.set(null);
        this.base.set(null);
        this.editor()?.reset();
        this.policy.reload();
      } catch (e) {
        this.violations.set(violationsOf(e));
        throw e;
      }
    });
  }

  private async run(action: () => Promise<void>): Promise<void> {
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
