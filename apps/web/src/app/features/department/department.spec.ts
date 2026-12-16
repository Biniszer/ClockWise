import { TestBed } from '@angular/core/testing';
import { provideRouter } from '@angular/router';
import { NEVER, of } from 'rxjs';

import { DefaultService as OrganizationApi } from '../../../api/organization';
import { DefaultService as WorktimeApi, OverviewItem } from '../../../api/worktime';
import { ChangesService } from '../../core/changes';
import { Department, filterItems } from './department';

function item(personId: string, problems: Record<string, number>, state = 'at_work'): OverviewItem {
  return {
    employmentId: `e-${personId}`,
    personId,
    period: { start: '2026-12-01', end: '2026-12-31' },
    problems,
    oldestProblem: Object.keys(problems).length ? '2026-12-03' : null,
    pendingRequests: 0,
    today: { state, since: '2026-12-10T07:00:00Z' },
  } as OverviewItem;
}

const items = [item('p1', { missing_out: 2 }), item('p2', {}, 'late'), item('p3', { extra_in: 1 })];

describe('filterItems', () => {
  it('keeps only people with problems of the chosen kind', () => {
    expect(filterItems(items, true, '').map((i) => i.personId)).toEqual(['p1', 'p3']);
    expect(filterItems(items, true, 'extra_in').map((i) => i.personId)).toEqual(['p3']);
    expect(filterItems(items, false, '')).toHaveLength(3);
  });
});

describe('Department', () => {
  it('shows names from the organization and links to the record', async () => {
    const listPersons = vi.fn(() =>
      of({
        items: [
          { id: 'p1', firstName: 'Anna', lastName: 'Nowak' },
          { id: 'p3', firstName: 'Jan', lastName: 'Kos' },
        ],
      }),
    );
    TestBed.configureTestingModule({
      providers: [
        provideRouter([]),
        { provide: ChangesService, useValue: { watch: () => NEVER } },
        { provide: WorktimeApi, useValue: { departmentOverview: () => of({ items }) } },
        {
          provide: OrganizationApi,
          useValue: {
            listDepartments: () =>
              of([{ id: 'd1', name: 'Firma', startDate: '2020-01-01', parent: [], timeZone: [], version: 1 }]),
            listPersons,
          },
        },
      ],
    });
    const fixture = TestBed.createComponent(Department);
    for (let i = 0; i < 4; i++) {
      fixture.detectChanges();
      await fixture.whenStable();
    }
    const html = fixture.nativeElement as HTMLElement;
    const rows = html.querySelectorAll('[data-test=problems] tbody tr');
    expect(rows).toHaveLength(2);
    expect(rows[0].textContent).toContain('Nowak Anna');
    expect(rows[0].querySelector('a')?.getAttribute('href')).toBe('/people/p1/record');
    expect(listPersons).toHaveBeenCalledWith({ id: ['p1', 'p2', 'p3'] });
  });
});
