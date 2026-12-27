import { TestBed } from '@angular/core/testing';
import { of, throwError } from 'rxjs';

import { DefaultService as AbsencesApi } from '../../api/absences';
import { AccessRequest, DefaultService as OrganizationApi } from '../../api/organization';
import { DefaultService as SchedulesApi } from '../../api/schedules';
import { DefaultService as WorktimeApi } from '../../api/worktime';
import { InboxStore, badge, unseenAccess } from './inbox.store';
import { SessionStore } from './session.store';

function setup(permissions: string[]) {
  const session = { person: () => ({ personId: 'me', firstName: 'A', lastName: 'B', permissions }) };
  TestBed.configureTestingModule({
    providers: [
      { provide: SessionStore, useValue: session },
      {
        provide: WorktimeApi,
        useValue: {
          listRequests: () =>
            of({
              items: [
                { state: 'submitted', personId: 'x' },
                { state: 'submitted', personId: 'me' },
                { state: 'approved', personId: 'y' },
              ],
            }),
        },
      },
      {
        provide: OrganizationApi,
        useValue: {
          listAccessRequests: () => of({ items: [] }),
          getMailStatus: () => of({ enabled: false, waiting: 0, failed: [], administratorsWithoutEmail: 0 }),
        },
      },
      { provide: AbsencesApi, useValue: { listPending: () => of({ items: [{}, {}] }) } },
      {
        provide: SchedulesApi,
        useValue: {
          pendingSwaps: () => throwError(() => new Error('403')),
          getPersonSchedule: () =>
            of({
              swaps: [
                { state: 'requested', stale: false, partnerPersonId: 'me' },
                { state: 'requested', stale: true, partnerPersonId: 'me' },
                { state: 'requested', stale: false, partnerPersonId: 'x' },
              ],
            }),
        },
      },
    ],
  });
  return TestBed.inject(InboxStore);
}

describe('InboxStore', () => {
  it('sums the pending items the manager may decide, without own requests', async () => {
    const store = setup(['correction_request.approve', 'absence.approve', 'schedule.publish']);
    await store.refresh();
    expect([store.corrections(), store.absences(), store.swaps(), store.total()]).toEqual([1, 2, 0, 3]);
    expect(store.incoming()).toBe(1);
  });

  it('reads the state of mails only for administrators', async () => {
    const store = setup(['role.manage']);
    await store.refresh();
    expect(store.mail()?.enabled).toBe(false);
  });

  it('asks only the services the user may decide in', async () => {
    const store = setup(['absence.approve']);
    await store.refresh();
    expect(store.mail()).toBeNull();
    expect(store.total()).toBe(2);
  });

  it('counts requests to approve and new operations of others', () => {
    const r = (actorPersonId: string, createdAt: string, approvable = false) =>
      ({ actorPersonId, createdAt, approvable }) as AccessRequest;
    const items = [r('x', '2026-12-01'), r('x', '2026-12-03'), r('me', '2026-12-03'), r('x', '2026-12-01', true)];
    expect(unseenAccess(items, '2026-12-02', 'me')).toBe(2);
  });

  it('caps the badge', () => {
    expect([badge(0), badge(7), badge(99), badge(100)]).toEqual(['', '7', '99', '99+']);
  });
});
