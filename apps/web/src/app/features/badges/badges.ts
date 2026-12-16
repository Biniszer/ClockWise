import { HttpResponse } from '@angular/common/http';
import { ChangeDetectionStrategy, Component, computed, inject, signal } from '@angular/core';
import { rxResource, toSignal } from '@angular/core/rxjs-interop';
import { ActivatedRoute } from '@angular/router';
import { ButtonModule } from 'primeng/button';
import { MessageModule } from 'primeng/message';
import { Observable, firstValueFrom, map, of } from 'rxjs';

import { DefaultService as AttendanceApi, DeviceContact } from '../../../api/attendance';
import {
  Badge,
  BadgeIssueCarrierEnum,
  BadgePrintLayoutEnum,
  Device,
  DefaultService as OrganizationApi,
  PairingCode,
  Person,
} from '../../../api/organization';
import { Can } from '../../core/permissions';
import { ApiProblem } from '../../core/problems';
import { download } from '../../shared/download';
import { tree } from '../../shared/tree';
import { DepartmentTree } from '../../shared/ui/department-tree';

const deviceTexts: Record<string, () => string> = {
  pending: () => $localize`:@@device.pending:waiting for pairing`,
  active: () => $localize`:@@device.active:active`,
  retiring: () => $localize`:@@device.retiring:retiring`,
  blocked: () => $localize`:@@device.blocked:blocked`,
};

const keyTexts: Record<string, () => string> = {
  active: () => $localize`:@@badgeKey.active:active`,
  retired: () => $localize`:@@badgeKey.retired:retired`,
  revoked: () => $localize`:@@badgeKey.revoked:revoked`,
};

export function silent(device: Device, contact: DeviceContact | undefined, hours: number, now: Date): boolean {
  if (device.status !== 'active' && device.status !== 'retiring') {
    return false;
  }
  return !contact || now.getTime() - Date.parse(contact.lastContactAt) > hours * 3_600_000;
}

export function valid(badge: Badge, now: Date): boolean {
  return !badge.revokedFrom || Date.parse(badge.revokedFrom) > now.getTime();
}

export function skippedOf(response: HttpResponse<Blob>): number {
  return Number(response.headers.get('X-Badges-Skipped') ?? 0);
}

export interface Contacts {
  silenceHours: number;
  byDevice: Map<string, DeviceContact>;
}

function contactsOf(api: AttendanceApi, devices: readonly Device[]): Observable<Contacts> {
  const ids = devices.map((d) => d.id);
  if (ids.length === 0) {
    return of({ silenceHours: 24, byDevice: new Map() });
  }
  return api
    .listDeviceContacts({ id: ids })
    .pipe(map((c) => ({ silenceHours: c.silenceHours, byDevice: new Map(c.items.map((i) => [i.deviceId, i])) })));
}

@Component({
  selector: 'cw-badges',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [ButtonModule, Can, DepartmentTree, MessageModule],
  styles: `
    :host {
      display: block;
      padding: 1rem;
    }
    section {
      margin-bottom: 1.5rem;
    }
    .row {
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
    .warn {
      color: var(--p-orange-700, #c2410c);
    }
    .muted {
      color: var(--p-text-muted-color, #6b7280);
    }
    .tree {
      max-height: 16rem;
      overflow: auto;
    }
  `,
  template: `
    <h1 i18n="@@badges.title">Badges and devices</h1>
    @if (error(); as e) {
      <p-message severity="error" data-test="error">{{ e }}</p-message>
    }
    @if (notice(); as n) {
      <p-message severity="info" data-test="notice">{{ n }}</p-message>
    }

    <section *cwCan="['badge.manage']" data-test="badges">
      <h2 i18n="@@badges.people">Badges of people</h2>
      <div class="row">
        <input
          type="search"
          placeholder="Surname, employee number or login"
          i18n-placeholder="@@people.search"
          data-test="search"
          (input)="search($any($event.target).value)"
        />
      </div>
      <table data-test="found">
        <tbody>
          @for (p of (found.hasValue() ? found.value() : undefined) ?? []; track p.id) {
            <tr>
              <td>
                <label>
                  <input type="checkbox" [checked]="chosen().has(p.id)" (change)="choose(p)" data-test="choose" />
                  {{ p.lastName }} {{ p.firstName }}
                </label>
              </td>
              <td>{{ p.employeeNumber ?? '' }}</td>
              <td>
                <p-button
                  label="Badges"
                  [text]="true"
                  (onClick)="person.set(p.id)"
                  data-test="show"
                  i18n-label="@@badges.show"
                />
              </td>
            </tr>
          }
        </tbody>
      </table>

      @if (person(); as id) {
        <h3 i18n="@@badges.ofPerson">Badges</h3>
        <table data-test="person-badges">
          <thead>
            <tr>
              <th i18n="@@badges.carrier">Carrier</th>
              <th i18n="@@badges.issued">Issued</th>
              <th i18n="@@badges.key">Key</th>
              <th i18n="@@badges.state">State</th>
              <th></th>
            </tr>
          </thead>
          <tbody>
            @for (b of (badges.hasValue() ? badges.value() : undefined) ?? []; track b.id) {
              <tr>
                <td>{{ b.carrier }}</td>
                <td>{{ b.issuedAt }}</td>
                <td>{{ b.keyId.slice(0, 8) }}</td>
                <td>
                  @if (valid(b)) {
                    <span i18n="@@badges.valid">valid</span>
                  } @else {
                    <span class="muted" i18n="@@badges.revokedFrom">revoked from {{ b.revokedFrom }}</span>
                  }
                </td>
                <td>
                  @if (valid(b)) {
                    <p-button
                      label="Revoke"
                      severity="danger"
                      [text]="true"
                      (onClick)="revoke(b)"
                      data-test="revoke"
                      i18n-label="@@badges.revoke"
                    />
                    <p-button
                      label="Reissue"
                      [text]="true"
                      (onClick)="reissue(b)"
                      data-test="reissue"
                      i18n-label="@@badges.reissue"
                    />
                  }
                </td>
              </tr>
            } @empty {
              <tr>
                <td colspan="5" class="muted" i18n="@@badges.none">No badges.</td>
              </tr>
            }
          </tbody>
        </table>
        <p-button label="Issue badge" (onClick)="issue(id)" data-test="issue" i18n-label="@@badges.issue" />
      }

      <h2 i18n="@@badges.print">Print</h2>
      <div class="row">
        <label>
          <input type="radio" name="scope" [checked]="!byDepartment()" (change)="byDepartment.set(false)" />
          <span i18n="@@badges.printChosen">Chosen people ({{ chosen().size }})</span>
        </label>
        <label>
          <input
            type="radio"
            name="scope"
            [checked]="byDepartment()"
            (change)="byDepartment.set(true)"
            data-test="by-department"
          />
          <span i18n="@@badges.printDepartment">Department</span>
        </label>
        <select [value]="layout()" (change)="layout.set($any($event.target).value)" data-test="layout">
          <option value="a4" i18n="@@badges.layoutA4">A4 sheet</option>
          <option value="card" i18n="@@badges.layoutCard">Card printer</option>
        </select>
      </div>
      @if (byDepartment()) {
        <div class="tree">
          <cw-department-tree [nodes]="nodes()" [selected]="department()" (selectedChange)="department.set($event)" />
        </div>
        <label>
          <input type="checkbox" [checked]="subtree()" (change)="subtree.set(!subtree())" />
          <span i18n="@@badges.subtree">With subdepartments</span>
        </label>
      }
      <div class="row">
        <p-button
          label="Download PDF"
          icon="pi pi-print"
          [disabled]="!canPrint() || busy()"
          (onClick)="print()"
          data-test="print"
          i18n-label="@@badges.download"
        />
      </div>

      <h2 i18n="@@badges.keys">Signing keys</h2>
      <table data-test="keys">
        <thead>
          <tr>
            <th i18n="@@badges.key">Key</th>
            <th i18n="@@badges.state">State</th>
            <th i18n="@@badges.validBadges">Valid badges</th>
          </tr>
        </thead>
        <tbody>
          @for (k of (keys.hasValue() ? keys.value() : undefined) ?? []; track k.id) {
            <tr [class.warn]="k.status !== 'active' && k.validBadges > 0">
              <td>{{ k.id }}</td>
              <td>{{ keyText(k.status) }}</td>
              <td>{{ k.validBadges }}</td>
            </tr>
          }
        </tbody>
      </table>
    </section>

    <section *cwCan="['device.manage']" data-test="devices">
      <h2 i18n="@@devices.title">Devices</h2>
      <form class="row" (submit)="createDevice($event)">
        <input
          name="name"
          required
          placeholder="Device name"
          i18n-placeholder="@@devices.name"
          data-test="device-name"
        />
        <p-button type="submit" label="Add device" data-test="add-device" i18n-label="@@devices.add" />
      </form>
      @if (pairing(); as p) {
        <div class="row" data-test="pairing">
          <img [src]="'data:image/png;base64,' + p.code.qr" alt="Pairing QR code" i18n-alt="@@devices.pairingQr" />
          <div>
            <p>
              <strong>{{ p.name }}</strong>
            </p>
            <p>
              <span i18n="@@devices.code">Code:</span> <strong data-test="pairing-code">{{ p.code.code }}</strong>
            </p>
            <p i18n="@@devices.codeExpires">Valid until {{ p.code.expiresAt }}</p>
          </div>
        </div>
      }
      <table data-test="device-list">
        <thead>
          <tr>
            <th i18n="@@devices.name">Device name</th>
            <th i18n="@@badges.state">State</th>
            <th i18n="@@devices.lastContact">Last contact</th>
            <th></th>
          </tr>
        </thead>
        <tbody>
          @for (d of (devices.hasValue() ? devices.value() : undefined) ?? []; track d.id) {
            <tr>
              <td>{{ d.name }}</td>
              <td>
                {{ deviceText(d.status) }}
                @if (d.retiringUntil) {
                  <span class="muted" i18n="@@devices.until">until {{ d.retiringUntil }}</span>
                }
              </td>
              <td [class.warn]="isSilent(d)" [attr.data-test]="isSilent(d) ? 'silent' : null">
                {{ (contacts.hasValue() ? contacts.value() : undefined)?.byDevice?.get(d.id)?.lastContactAt ?? '—' }}
                @if (isSilent(d)) {
                  <span i18n="@@devices.silent"
                    >(no contact for over
                    {{ (contacts.hasValue() ? contacts.value() : undefined)?.silenceHours }} h)</span
                  >
                }
              </td>
              <td>
                @if (d.status === 'pending' || d.status === 'active') {
                  <p-button
                    label="Pairing code"
                    [text]="true"
                    (onClick)="pair(d)"
                    data-test="pair"
                    i18n-label="@@devices.pair"
                  />
                }
                @if (d.status === 'active') {
                  <input type="date" #until data-test="until" />
                  <p-button
                    label="Retire"
                    [text]="true"
                    (onClick)="retire(d, until.value)"
                    data-test="retire"
                    i18n-label="@@devices.retire"
                  />
                }
                @if (d.status !== 'blocked') {
                  <p-button
                    label="Block"
                    severity="danger"
                    [text]="true"
                    (onClick)="block(d)"
                    data-test="block"
                    i18n-label="@@devices.block"
                  />
                }
              </td>
            </tr>
          }
        </tbody>
      </table>
    </section>
  `,
})
export class Badges {
  private readonly organization = inject(OrganizationApi);
  private readonly attendance = inject(AttendanceApi);
  private readonly today = new Date().toISOString().slice(0, 10);
  private readonly query = toSignal(inject(ActivatedRoute).queryParamMap);
  private readonly q = signal('');
  private timer: ReturnType<typeof setTimeout> | undefined;
  readonly person = signal<string | null>(this.query()?.get('person') ?? null);
  readonly chosen = signal(new Map<string, Person>());
  readonly byDepartment = signal(false);
  readonly department = signal<string | null>(null);
  readonly subtree = signal(true);
  readonly layout = signal<BadgePrintLayoutEnum>(BadgePrintLayoutEnum.A4);
  readonly pairing = signal<{ name: string; code: PairingCode } | null>(null);
  readonly error = signal<string | null>(null);
  readonly notice = signal<string | null>(null);
  readonly busy = signal(false);
  readonly keyText = (s: string) => keyTexts[s]?.() ?? s;
  readonly deviceText = (s: string) => deviceTexts[s]?.() ?? s;

  readonly found = rxResource({
    params: () => this.q(),
    stream: ({ params }) =>
      params ? this.organization.listPersons({ q: params, limit: 50 }).pipe(map((p) => p.items)) : of([]),
  });
  readonly badges = rxResource({
    params: () => this.person() ?? undefined,
    stream: ({ params }) => this.organization.listBadges({ id: params }).pipe(map((b) => b.items)),
  });
  readonly keys = rxResource({ stream: () => this.organization.listBadgeKeys().pipe(map((k) => k.items)) });
  private readonly departments = rxResource({ stream: () => this.organization.listDepartments() });
  readonly nodes = computed(() =>
    tree((this.departments.hasValue() ? this.departments.value() : undefined) ?? [], this.today),
  );
  readonly devices = rxResource({
    stream: () => this.organization.listDevices({ limit: 500 }).pipe(map((p) => p.items)),
  });
  readonly contacts = rxResource({
    params: () => (this.devices.hasValue() ? this.devices.value() : undefined),
    stream: ({ params }) => contactsOf(this.attendance, params),
  });
  readonly canPrint = computed(() => (this.byDepartment() ? !!this.department() : this.chosen().size > 0));

  valid(b: Badge): boolean {
    return valid(b, new Date());
  }

  isSilent(d: Device): boolean {
    const c = this.contacts.hasValue() ? this.contacts.value() : undefined;
    return !!c && silent(d, c.byDevice.get(d.id), c.silenceHours, new Date());
  }

  search(value: string): void {
    clearTimeout(this.timer);
    this.timer = setTimeout(() => this.q.set(value.trim()), 300);
  }

  choose(p: Person): void {
    const next = new Map(this.chosen());
    if (!next.delete(p.id)) {
      next.set(p.id, p);
    }
    this.chosen.set(next);
  }

  issue(person: string): Promise<void> {
    return this.run(async () => {
      await firstValueFrom(
        this.organization.issueBadge({ id: person, badgeIssue: { carrier: BadgeIssueCarrierEnum.Plastic } }),
      );
      this.badges.reload();
    });
  }

  revoke(b: Badge): Promise<void> {
    return this.run(async () => {
      await firstValueFrom(this.organization.revokeBadge({ id: b.id, ifMatch: `"${b.version}"`, badgeRevoke: {} }));
      this.badges.reload();
    });
  }

  reissue(b: Badge): Promise<void> {
    return this.run(async () => {
      await firstValueFrom(this.organization.revokeBadge({ id: b.id, ifMatch: `"${b.version}"`, badgeRevoke: {} }));
      await firstValueFrom(
        this.organization.issueBadge({ id: b.personId, badgeIssue: { carrier: BadgeIssueCarrierEnum.Plastic } }),
      );
      this.badges.reload();
    });
  }

  print(): Promise<void> {
    return this.run(async () => {
      const department = this.department();
      const badgePrint =
        this.byDepartment() && department
          ? { departmentId: department, includeSubtree: this.subtree(), layout: this.layout() }
          : { personIds: [...this.chosen().keys()], layout: this.layout() };
      const response = await firstValueFrom(this.organization.printBadges({ badgePrint }, 'response'));
      download(response.body ?? new Blob(), 'badges.pdf');
      const skipped = skippedOf(response);
      this.notice.set(
        skipped > 0 ? $localize`:@@badges.skipped:Skipped ${skipped}:count: people without a valid badge.` : null,
      );
    });
  }

  createDevice(event: Event): Promise<void> {
    event.preventDefault();
    const form = event.target as HTMLFormElement;
    const name = String(new FormData(form).get('name') ?? '').trim();
    return this.run(async () => {
      const d = await firstValueFrom(this.organization.createDevice({ nameChange: { name } }));
      form.reset();
      this.devices.reload();
      await this.pairNow(d);
    });
  }

  pair(d: Device): Promise<void> {
    return this.run(() => this.pairNow(d));
  }

  retire(d: Device, until: string): Promise<void> {
    return this.run(async () => {
      await firstValueFrom(
        this.organization.retireDevice({
          id: d.id,
          ifMatch: `"${d.version}"`,
          deviceRetire: until ? { until: new Date(until).toISOString() } : {},
        }),
      );
      this.devices.reload();
    });
  }

  block(d: Device): Promise<void> {
    return this.run(async () => {
      await firstValueFrom(this.organization.blockDevice({ id: d.id, ifMatch: `"${d.version}"` }));
      this.devices.reload();
    });
  }

  private async pairNow(d: Device): Promise<void> {
    const code = await firstValueFrom(this.organization.createPairingCode({ id: d.id }));
    this.pairing.set({ name: d.name, code });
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
