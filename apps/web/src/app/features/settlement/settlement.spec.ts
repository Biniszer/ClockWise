import { TestBed } from '@angular/core/testing';
import { provideRouter } from '@angular/router';
import { NEVER, of } from 'rxjs';

import { DefaultService as OrganizationApi } from '../../../api/organization';
import { PeriodView, DefaultService as WorktimeApi } from '../../../api/worktime';
import { ChangesService } from '../../core/changes';
import { SessionStore } from '../../core/session.store';
import { Settlement, bulkApprovable, defaultDay } from './settlement';

function view(personId: string, extra: Partial<PeriodView> = {}): PeriodView {
  return {
    employmentId: `e-${personId}`,
    personId,
    periodStart: '2026-11-01',
    periodEnd: '2026-11-30',
    state: 'open',
    blocking: [],
    warnings: [],
    hrRequired: [],
    measures: { worked: 9600 },
    overdue: false,
    partial: false,
    ...extra,
  } as PeriodView;
}

const items = [
  view('p2'),
  view('p3', { warnings: ['rest'] as never }),
  view('p4', { blocking: [{ code: 'missing_out', date: '2026-11-03', issue: 'i1' }] }),
  view('me'),
];

describe('bulkApprovable', () => {
  it('skips warnings, blocks and the own settlement', () => {
    expect(items.filter((v) => bulkApprovable(v, 'me')).map((v) => v.personId)).toEqual(['p2']);
  });

  it('defaults to the period before the current one', () => {
    expect(defaultDay([view('p2', { periodStart: '2026-12-01' })], '2026-12-10')).toBe('2026-11-30');
  });
});

describe('Settlement', () => {
  it('approves the selected settlements without warnings', async () => {
    const approve = vi.fn(() =>
      of({ results: [{ employmentId: 'e-p2', periodStart: '2026-11-01', approved: true, blocking: [] }] }),
    );
    const departmentSettlements = vi.fn(() => of({ items, counts: {} }));
    TestBed.configureTestingModule({
      providers: [
        provideRouter([]),
        { provide: ChangesService, useValue: { watch: () => NEVER } },
        { provide: SessionStore, useValue: { person: () => ({ personId: 'me', permissions: [] }) } },
        { provide: WorktimeApi, useValue: { departmentSettlements, approve } },
        {
          provide: OrganizationApi,
          useValue: {
            listDepartments: () =>
              of([{ id: 'd1', name: 'Firma', startDate: '2020-01-01', parent: [], timeZone: [], version: 1 }]),
            listPersons: () => of({ items: [] }),
          },
        },
      ],
    });
    const fixture = TestBed.createComponent(Settlement);
    for (let i = 0; i < 4; i++) {
      fixture.detectChanges();
      await fixture.whenStable();
    }
    const html = fixture.nativeElement as HTMLElement;
    const picks = html.querySelectorAll<HTMLInputElement>('[data-test=pick]');
    expect(picks).toHaveLength(1);
    expect(html.querySelectorAll('[data-test=approve]')).toHaveLength(2);
    picks[0].click();
    fixture.detectChanges();
    (html.querySelector('[data-test=bulk] button') as HTMLButtonElement).click();
    await fixture.whenStable();
    expect(approve).toHaveBeenCalledWith({
      newApprovals: {
        items: [{ employmentId: 'e-p2', periodStart: '2026-11-01' }],
        acceptWarnings: false,
        toHr: false,
        comment: null,
      },
    });
  });
});
