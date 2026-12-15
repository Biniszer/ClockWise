import { TestBed } from '@angular/core/testing';
import { of } from 'rxjs';

import { DefaultService as OrganizationApi } from '../../../api/organization';
import { DefaultService as WorktimeApi } from '../../../api/worktime';
import { SessionStore } from '../../core/session.store';
import { monthWeeks } from '../../shared/ui/year-calendar';
import { Holidays, changedDates, withDay } from './holidays';

describe('monthWeeks', () => {
  it('starts weeks on Monday', () => {
    const weeks = monthWeeks(2026, 12);
    expect(weeks[0]).toEqual([
      null,
      '2026-12-01',
      '2026-12-02',
      '2026-12-03',
      '2026-12-04',
      '2026-12-05',
      '2026-12-06',
    ]);
    expect(weeks.flat().filter(Boolean)).toHaveLength(31);
  });
});

describe('changedDates', () => {
  it('lists added, removed and renamed days', () => {
    const saved = [
      { date: '2026-01-01', name: 'Nowy Rok' },
      { date: '2026-01-06', name: 'Trzech Króli' },
    ];
    let draft = withDay(saved, '2026-01-06', null);
    draft = withDay(draft, '2026-01-01', 'Nowy Rok!');
    draft = withDay(draft, '2026-12-31', 'Sylwester');
    expect(changedDates(saved, draft)).toEqual(['2026-01-01', '2026-01-06', '2026-12-31']);
  });
});

describe('Holidays', () => {
  it('previews the impact of a past change before saving', async () => {
    const setHolidays = vi.fn(() => of({}));
    const holidayImpact = vi.fn(() => of({ affectedEmployments: 3, closedPeriods: 1 }));
    TestBed.configureTestingModule({
      providers: [
        { provide: SessionStore, useValue: { person: () => ({ personId: 'me', permissions: ['holiday.edit_past'] }) } },
        {
          provide: OrganizationApi,
          useValue: {
            getHolidays: () => of({ year: 2026, version: 4, days: [{ date: '2026-01-06', name: 'Trzech Króli' }] }),
            setHolidays,
          },
        },
        { provide: WorktimeApi, useValue: { holidayImpact } },
      ],
    });
    const fixture = TestBed.createComponent(Holidays);
    const page = fixture.componentInstance;
    page.year.set(2026);
    await fixture.whenStable();
    page.remove('2026-01-06');
    await page.save();
    expect(holidayImpact).toHaveBeenCalledWith({ date: ['2026-01-06'] });
    expect(setHolidays).not.toHaveBeenCalled();
    expect(page.impact()?.closedPeriods).toBe(1);
    await page.save(true);
    expect(setHolidays).toHaveBeenCalledWith({ year: 2026, ifMatch: '"4"', holidaysInput: { days: [] } });
  });
});
