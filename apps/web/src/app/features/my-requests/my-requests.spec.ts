import { TestBed } from '@angular/core/testing';
import { NEVER, of } from 'rxjs';

import { DefaultService as WorktimeApi } from '../../../api/worktime';
import { ChangesService } from '../../core/changes';
import { SessionStore } from '../../core/session.store';
import { MyRequests } from './my-requests';

const own = {
  id: 'r1',
  personId: 'p1',
  op: { kind: 'cancel_attendance_event', attendanceEvent: 'e1' },
  reason: 'pomyłka',
  state: 'submitted',
  version: 1,
  createdAt: '2026-03-02T10:00:00Z',
};
const rejected = { ...own, id: 'r2', state: 'rejected', rejectionReason: 'termin zajęty', version: 2 };
const foreign = { ...own, id: 'r3', personId: 'p2' };

async function render() {
  const decide = vi.fn(() => of({}));
  const listRequests = vi.fn(() => of({ items: [own, rejected, foreign] }));
  TestBed.configureTestingModule({
    providers: [
      {
        provide: SessionStore,
        useValue: { person: () => ({ personId: 'p1', firstName: 'A', lastName: 'B', permissions: [] }) },
      },
      { provide: ChangesService, useValue: { watch: () => NEVER } },
      { provide: WorktimeApi, useValue: { listRequests, decide } },
    ],
  });
  const fixture = TestBed.createComponent(MyRequests);
  fixture.detectChanges();
  await fixture.whenStable();
  fixture.detectChanges();
  return { fixture, decide, listRequests, html: fixture.nativeElement as HTMLElement };
}

describe('MyRequests', () => {
  it('lists own requests with the rejection reason', async () => {
    const { html } = await render();
    expect(html.querySelectorAll('[data-test=request]')).toHaveLength(2);
    expect(html.querySelector('[data-test=rejection]')?.textContent).toContain('termin zajęty');
    expect(html.textContent).toContain('Remove a punch');
  });

  it('withdraws a submitted request with its version', async () => {
    const { html, decide, listRequests } = await render();
    (html.querySelector('[data-test=request] p-button button') as HTMLButtonElement).click();
    await Promise.resolve();
    expect(decide).toHaveBeenCalledWith({ id: 'r1', ifMatch: '"1"', decision: { decision: 'withdraw' } });
    await new Promise((r) => setTimeout(r));
    expect(listRequests).toHaveBeenCalledTimes(2);
  });
});
