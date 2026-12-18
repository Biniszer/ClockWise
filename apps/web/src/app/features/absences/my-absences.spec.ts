import { TestBed } from '@angular/core/testing';
import { ActivatedRoute, convertToParamMap } from '@angular/router';
import { NEVER, of } from 'rxjs';

import { Absence, DefaultService as AbsencesApi } from '../../../api/absences';
import { ChangesService } from '../../core/changes';
import { SessionStore } from '../../core/session.store';
import { MyAbsences, blockText, canCancel, days } from './my-absences';

const absence = (state: string, from: string): Absence =>
  ({ id: 'a', state, from, to: from, minutes: 480 }) as unknown as Absence;

describe('my absences', () => {
  it('formats pool minutes as days and hours', () => {
    expect(days(480 * 26)).toBe('26d');
    expect(days(480 * 10 + 240)).toBe('10d 4:00');
  });

  it('offers cancellation only for approved future absences', () => {
    expect(canCancel(absence('approved', '2026-12-20'), '2026-12-16')).toBe(true);
    expect(canCancel(absence('approved', '2026-12-10'), '2026-12-16')).toBe(false);
    expect(canCancel(absence('submitted', '2026-12-20'), '2026-12-16')).toBe(false);
  });

  it('explains blocks', () => {
    expect(blockText('on_demand_exceeded')).toContain('4');
  });

  it('shows the unset pool and blocks a request the preview refuses', async () => {
    const previewAbsence = vi.fn(() => of({ minutes: 480, days: 1, warnings: [], blocks: ['on_demand_exceeded'] }));
    TestBed.configureTestingModule({
      providers: [
        { provide: SessionStore, useValue: { person: () => ({ personId: 'me', permissions: [] }) } },
        { provide: ActivatedRoute, useValue: { paramMap: of(convertToParamMap({})) } },
        { provide: ChangesService, useValue: { watch: () => NEVER } },
        {
          provide: AbsencesApi,
          useValue: {
            getPersonAbsences: () =>
              of({
                absences: [],
                balances: [
                  {
                    employmentId: 'e1',
                    year: 2026,
                    pool: {
                      entitlementSet: false,
                      entitledMinutes: 0,
                      carryOverMinutes: 0,
                      carryOverDeadline: '2026-09-30',
                      usedOutsideMinutes: 0,
                      usedMinutes: 0,
                      remainingMinutes: 0,
                    },
                    limits: [],
                    timeBank: { balanceMinutes: 90, plannedMinutes: 0 },
                  },
                ],
              }),
            listAbsenceTypes: () =>
              of({ types: [{ id: 't1', name: 'Na żądanie', active: true, employeeRequest: true }] }),
            previewAbsence,
          },
        },
      ],
    });
    const fixture = TestBed.createComponent(MyAbsences);
    await fixture.whenStable();
    fixture.detectChanges();
    const html = fixture.nativeElement as HTMLElement;
    expect(html.querySelector('[data-test=no-limit]')).not.toBeNull();
    (html.querySelector('[data-test=from]') as HTMLInputElement).value = '2026-12-21';
    await fixture.componentInstance.check();
    fixture.detectChanges();
    expect(previewAbsence).toHaveBeenCalledWith({
      absenceRequest: expect.objectContaining({
        employmentId: 'e1',
        typeId: 't1',
        from: '2026-12-21',
        to: '2026-12-21',
      }),
    });
    expect(html.querySelector('[data-test=block]')).not.toBeNull();
    expect((html.querySelector('[data-test=send] button') as HTMLButtonElement).disabled).toBe(true);
  });
});
