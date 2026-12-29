import { DatePipe } from '@angular/common';
import { ChangeDetectionStrategy, Component, inject, signal } from '@angular/core';
import { rxResource } from '@angular/core/rxjs-interop';
import { ButtonModule } from 'primeng/button';
import { MessageModule } from 'primeng/message';
import { Observable, catchError, firstValueFrom, forkJoin, map, of, switchMap } from 'rxjs';

import { AccessRequest, AccessRequestStatus, DefaultService as OrganizationApi } from '../../../api/organization';
import { InboxStore } from '../../core/inbox.store';
import { ApiProblem } from '../../core/problems';
import { SessionStore } from '../../core/session.store';
import { details, operationText, statusText } from '../../shared/access-text';

@Component({
  selector: 'cw-access',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [ButtonModule, DatePipe, MessageModule],
  styles: `
    :host {
      display: block;
      padding: 1rem;
    }
    table {
      border-collapse: collapse;
      width: 100%;
    }
    th,
    td {
      text-align: left;
      vertical-align: top;
      padding: 0.25rem 0.5rem;
      border-bottom: 1px solid var(--cw-track);
    }
    ul {
      margin: 0;
      padding-left: 1rem;
    }
  `,
  template: `
    <h1 i18n="@@access.title">Sensitive operations</h1>
    <p i18n="@@access.hint">
      Changes of accounts, roles and devices. If you do not recognise one that concerns you, tell an administrator at
      once and do not use the codes you received.
    </p>
    @if (error(); as e) {
      <p-message severity="error" data-test="error">{{ e }}</p-message>
    }
    @if (inbox.mail(); as mail) {
      @if (mail.administratorsWithoutEmail > 0) {
        <p-message severity="warn" data-test="mail-missing" i18n="@@access.mailMissing"
          >Administrators without an address for notifications: {{ mail.administratorsWithoutEmail }}. Set it on their
          cards.</p-message
        >
      }
      @if (mail.waiting > 0) {
        <p-message severity="warn" data-test="mail-waiting" i18n="@@access.mailWaiting"
          >Notifications waiting for the mail server: {{ mail.waiting }}. Last error: {{ mail.lastError }}</p-message
        >
      }
      @for (f of mail.failed; track $index) {
        <p-message severity="error" data-test="mail-failed" i18n="@@access.mailFailed"
          >{{ f.failedAt | date: 'dd.MM.yyyy HH:mm' }}: a notification to {{ f.address }} was not delivered:
          {{ f.error }}</p-message
        >
      }
    }
    <table data-test="access-requests">
      <thead>
        <tr>
          <th i18n="@@roles.when">When</th>
          <th i18n="@@roles.who">Who</th>
          <th i18n="@@roles.whom">For whom</th>
          <th i18n="@@roles.what">What</th>
          <th i18n="@@access.state">State</th>
          <th></th>
        </tr>
      </thead>
      <tbody>
        @for (r of (requests.hasValue() ? requests.value() : undefined) ?? []; track r.id) {
          <tr>
            <td>{{ r.createdAt | date: 'dd.MM.yyyy HH:mm' }}</td>
            <td>{{ nameOf(r.actorPersonId) }}</td>
            <td>{{ r.subjectPersonId ? nameOf(r.subjectPersonId) : '' }}</td>
            <td>
              {{ operationText(r.operation) }}
              <ul>
                @for (line of lines(r); track $index) {
                  <li>{{ line }}</li>
                }
              </ul>
            </td>
            <td>
              {{ statusText(r.status) }}
              @if (r.approverPersonId) {
                ({{ nameOf(r.approverPersonId) }})
              }
              @if (r.status === waiting) {
                <br /><span i18n="@@access.until">until</span> {{ r.expiresAt | date: 'dd.MM.yyyy HH:mm' }}
              }
            </td>
            <td>
              @if (r.approvable) {
                <p-button
                  label="Approve"
                  data-test="approve"
                  (onClick)="act(api.approveAccessRequest({ id: r.id }))"
                  i18n-label="@@access.approve"
                />
                <p-button
                  label="Reject"
                  severity="danger"
                  data-test="reject"
                  (onClick)="act(api.rejectAccessRequest({ id: r.id }))"
                  i18n-label="@@access.reject"
                />
              } @else if (r.status === waiting && r.actorPersonId === session.person()?.personId) {
                <p-button
                  label="Withdraw"
                  [text]="true"
                  data-test="withdraw"
                  (onClick)="act(api.withdrawAccessRequest({ id: r.id }))"
                  i18n-label="@@access.withdraw"
                />
              }
            </td>
          </tr>
        } @empty {
          <tr>
            <td colspan="6" i18n="@@access.empty">No operations.</td>
          </tr>
        }
      </tbody>
    </table>
  `,
})
export class Access {
  protected readonly api = inject(OrganizationApi);
  protected readonly session = inject(SessionStore);
  protected readonly inbox = inject(InboxStore);
  protected readonly waiting = AccessRequestStatus.AwaitingApproval;
  protected readonly operationText = operationText;
  protected readonly statusText = statusText;
  readonly error = signal<string | null>(null);
  private readonly persons = signal(new Map<string, string>());
  private readonly roles = signal(new Map<string, string>());
  private readonly departments = signal(new Map<string, string>());

  readonly requests = rxResource({
    stream: () =>
      this.api.listAccessRequests({ limit: 200 }).pipe(
        switchMap((page) => {
          this.inbox.accessSeen(page.items);
          return this.names(page.items).pipe(map(() => page.items));
        }),
      ),
  });

  private names(items: AccessRequest[]): Observable<unknown> {
    const ids = [
      ...new Set(
        items.flatMap((r) => [r.actorPersonId, r.approverPersonId, r.subjectPersonId].filter((x): x is string => !!x)),
      ),
    ].slice(0, 500);
    if (ids.length === 0) {
      return of(null);
    }
    return forkJoin([
      this.api.listPersons({ id: ids }).pipe(
        map((p) => this.persons.set(new Map(p.items.map((x) => [x.id, `${x.lastName} ${x.firstName}`])))),
        catchError(() => of(null)),
      ),
      this.api.listRoles({ limit: 200 }).pipe(
        map((p) => this.roles.set(new Map(p.items.map((x) => [x.id, x.name])))),
        catchError(() => of(null)),
      ),
      this.api.listDepartments().pipe(
        map((d) => this.departments.set(new Map(d.map((x) => [x.id, x.name])))),
        catchError(() => of(null)),
      ),
    ]);
  }

  nameOf(id: string): string {
    const me = this.session.person();
    return me?.personId === id ? `${me.lastName} ${me.firstName}` : (this.persons().get(id) ?? id.slice(0, 8));
  }

  lines(r: AccessRequest): string[] {
    return details(
      r,
      (id) => this.roles().get(id) ?? id.slice(0, 8),
      (id) => this.departments().get(id) ?? id.slice(0, 8),
    );
  }

  async act(call: Observable<unknown>): Promise<void> {
    this.error.set(null);
    try {
      await firstValueFrom(call, { defaultValue: null });
      this.requests.reload();
    } catch (e) {
      this.error.set(e instanceof ApiProblem ? e.message : String(e));
    }
  }
}
