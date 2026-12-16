import { TestBed } from '@angular/core/testing';
import { ActivatedRoute, convertToParamMap, provideRouter } from '@angular/router';
import { NEVER, of } from 'rxjs';

import { DefaultService as OrganizationApi } from '../../../api/organization';
import { Calculation, DefaultService as WorktimeApi } from '../../../api/worktime';
import { ChangesService } from '../../core/changes';
import { SessionStore } from '../../core/session.store';
import { PersonRecord, weekOf } from './record';

describe('weekOf', () => {
  it('runs from Monday to Sunday', () => {
    expect(weekOf('2026-12-10')).toEqual([
      '2026-12-07',
      '2026-12-08',
      '2026-12-09',
      '2026-12-10',
      '2026-12-11',
      '2026-12-12',
      '2026-12-13',
    ]);
  });
});

describe('PersonRecord', () => {
  async function render(permissions: string[]) {
    const today = new Date().toISOString().slice(0, 10);
    const calculation: Calculation = {
      segments: [],
      days: [],
      periods: [],
      issues: [{ code: 'extra_in', date: today, attendanceEvent: 'a1', blocksClosing: true } as never],
    };
    const createCorrection = vi.fn(() => of({}));
    const decide = vi.fn(() => of({}));
    TestBed.configureTestingModule({
      providers: [
        provideRouter([]),
        { provide: ActivatedRoute, useValue: { paramMap: of(convertToParamMap({ personId: 'p2' })) } },
        { provide: ChangesService, useValue: { watch: () => NEVER } },
        { provide: SessionStore, useValue: { person: () => ({ personId: 'p1', permissions }) } },
        {
          provide: WorktimeApi,
          useValue: {
            calculation: () => of(calculation),
            originalEvents: () => of({ items: [] }),
            listCorrections: () => of({ items: [] }),
            listRequests: () =>
              of({
                items: [
                  {
                    id: 'r1',
                    personId: 'p2',
                    state: 'submitted',
                    version: 3,
                    reason: 'x',
                    op: { kind: 'confirm_attendance_event' },
                  },
                ],
              }),
            createCorrection,
            decide,
          },
        },
        {
          provide: OrganizationApi,
          useValue: { listPersons: () => of({ items: [{ id: 'p2', firstName: 'Anna', lastName: 'Nowak' }] }) },
        },
      ],
    });
    const fixture = TestBed.createComponent(PersonRecord);
    for (let i = 0; i < 3; i++) {
      fixture.detectChanges();
      await fixture.whenStable();
    }
    return { fixture, createCorrection, decide, html: fixture.nativeElement as HTMLElement };
  }

  it('corrects an issue directly with a reason', async () => {
    const { fixture, html, createCorrection } = await render([
      'attendance_event.correct',
      'correction_request.approve',
    ]);
    expect(html.querySelector('h1')?.textContent).toContain('Anna Nowak');
    (html.querySelector('[data-test=correct] button') as HTMLButtonElement).click();
    fixture.detectChanges();
    await fixture.whenStable();
    const reason = document.querySelector('textarea[name=reason]') as HTMLTextAreaElement;
    reason.value = 'podwójne wejście';
    reason.dispatchEvent(new Event('input'));
    fixture.detectChanges();
    (document.querySelector('form') as HTMLFormElement).dispatchEvent(new Event('submit'));
    await fixture.whenStable();
    expect(createCorrection).toHaveBeenCalledWith({
      id: 'p2',
      newCorrection: expect.objectContaining({
        op: { kind: 'cancel_attendance_event', attendanceEvent: 'a1' },
        reason: 'podwójne wejście',
      }),
    });
  });

  it('approves a pending request and hides actions without permission', async () => {
    const { html, decide } = await render(['correction_request.approve']);
    expect(html.querySelector('[data-test=correct]')).toBeNull();
    (html.querySelector('[data-test=approve] button') as HTMLButtonElement).click();
    expect(decide).toHaveBeenCalledWith({ id: 'r1', ifMatch: '"3"', decision: { decision: 'approve' } });
  });
});
