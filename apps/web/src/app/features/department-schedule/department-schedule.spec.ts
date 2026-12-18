import { TestBed } from '@angular/core/testing';
import { provideRouter } from '@angular/router';
import { NEVER, Subject, of, throwError } from 'rxjs';

import { DefaultService as OrganizationApi } from '../../../api/organization';
import { DayType, GridDay, DefaultService as SchedulesApi } from '../../../api/schedules';
import { ChangesService } from '../../core/changes';
import { ApiProblem } from '../../core/problems';
import { SessionStore } from '../../core/session.store';
import { DepartmentSchedule } from './department-schedule';
import { cellView, dayFrom, monthRange, parseShifts, templateDays } from './grid';

describe('department schedule grid', () => {
  it('reads shifts with breaks and rejects nonsense', () => {
    expect(parseShifts('06:00-14:00/15, 18:00 - 22:00')).toEqual([
      { start: '06:00', end: '14:00', breakMinutes: 15 },
      { start: '18:00', end: '22:00' },
    ]);
    expect(parseShifts('6-14')).toBeNull();
    expect(dayFrom(DayType.Work, '')).toBeNull();
    expect(dayFrom(DayType.DayOff, '')).toEqual({ dayType: 'day_off', shifts: [] });
  });

  it('shows the draft over the published day, absences, unavailability and a taken day', () => {
    const day = {
      date: '2026-12-21',
      absences: [{ state: 'submitted' }],
      unavailable: { date: '2026-12-21' },
      published: { dayType: 'work', shifts: [{ start: '06:00', end: '14:00' }], changed: true },
      draft: { dayType: 'work', shifts: [{ start: '08:00', end: '16:00', breakMinutes: 30 }] },
      warnings: [{ kind: 'collision', detail: { otherEmploymentId: 'e2' } }],
    } as unknown as GridDay;
    expect(cellView(day, 'off', 'holiday')).toEqual({
      text: '08:00-16:00/30',
      draft: true,
      changed: true,
      absent: 'submitted',
      unavailable: true,
      busy: true,
      warnings: 1,
    });
  });

  it('reads a cyclic template one day per line', () => {
    expect(templateDays('06:00-14:00/15\noff\n\n14:00-22:00')).toEqual([
      { dayType: 'work', shifts: [{ start: '06:00', end: '14:00', breakMinutes: 15 }] },
      { dayType: 'day_off', shifts: [] },
      { dayType: 'work', shifts: [{ start: '14:00', end: '22:00' }] },
    ]);
    expect(templateDays('noc')).toBeNull();
  });

  it('covers the whole month', () => {
    expect(monthRange('2026-02')).toMatchObject({ from: '2026-02-01', to: '2026-02-28' });
  });
});

describe('DepartmentSchedule publication', () => {
  function setup(publish: () => unknown) {
    TestBed.configureTestingModule({
      providers: [
        provideRouter([]),
        { provide: SessionStore, useValue: { person: () => ({ personId: 'me', permissions: ['schedule.publish'] }) } },
        { provide: ChangesService, useValue: { watch: () => NEVER } },
        { provide: OrganizationApi, useValue: { listDepartments: () => of([]) } },
        {
          provide: SchedulesApi,
          useValue: {
            getDepartmentSchedule: () => of({ employments: [], months: [] }),
            listTemplates: () => of({ templates: [] }),
            publish,
          },
        },
      ],
    });
    const page = TestBed.createComponent(DepartmentSchedule).componentInstance;
    page.department.set('d1');
    return page;
  }
  const warning = { kind: 'rest_daily', employmentId: 'e1', date: '2026-12-21', detail: {} };

  it('asks to confirm warnings, then publishes with them accepted', async () => {
    const publish = vi
      .fn()
      .mockReturnValueOnce(
        throwError(() => new ApiProblem(422, 'warnings_not_accepted', undefined, 'x', { warnings: [warning] })),
      )
      .mockReturnValueOnce(of({ published: [] }));
    const page = setup(publish);
    await page.publish(false);
    expect(page.publishWarnings()).toHaveLength(1);
    expect(page.collision()).toBe(false);
    await page.publish(true);
    expect(publish).toHaveBeenLastCalledWith(
      expect.objectContaining({ publicationRequest: expect.objectContaining({ acceptWarnings: true }) }),
    );
    expect(page.published()).toBe(true);
  });

  it('applies a template with the offset to the people of the selected cells', async () => {
    const applyTemplate = vi.fn(() => of({}));
    const page = setup(() => of({}));
    (TestBed.inject(SchedulesApi) as unknown as { applyTemplate: unknown }).applyTemplate = applyTemplate;
    page.month.set('2026-12');
    page.toggle('e1', '2099-12-01');
    page.toggle('e1', '2099-12-02');
    page.toggle('e2', '2099-12-01');
    await page.applyTemplate('t1', 3);
    expect(applyTemplate).toHaveBeenCalledWith({
      templateId: 't1',
      templateApplication: {
        from: '2026-12-01',
        to: '2026-12-31',
        cycleStart: '2026-12-01',
        employments: [
          { employmentId: 'e1', offset: 3 },
          { employmentId: 'e2', offset: 3 },
        ],
      },
    });
  });

  it('blocks on a collision', async () => {
    const page = setup(() =>
      throwError(
        () => new ApiProblem(409, 'collision', undefined, 'x', { warnings: [{ ...warning, kind: 'collision' }] }),
      ),
    );
    await page.publish(false);
    expect(page.collision()).toBe(true);
    expect(page.published()).toBe(false);
  });
});

describe('DepartmentSchedule live updates', () => {
  it('reloads on a change but not on the ready event of every new stream', async () => {
    globalThis.ResizeObserver ??= vi.fn(function () {
      return { observe: vi.fn(), unobserve: vi.fn(), disconnect: vi.fn() };
    }) as unknown as typeof ResizeObserver;
    const events = new Subject<{ event: string; personIds?: string[] }>();
    const getDepartmentSchedule = vi.fn(() =>
      of({
        employments: [{ employmentId: 'e1', personId: 'p1', firstName: 'A', lastName: 'B', summary: {}, days: [] }],
        months: [],
      }),
    );
    TestBed.configureTestingModule({
      providers: [
        provideRouter([]),
        { provide: SessionStore, useValue: { person: () => ({ personId: 'me', permissions: [] }) } },
        { provide: ChangesService, useValue: { watch: () => events } },
        { provide: OrganizationApi, useValue: { listDepartments: () => of([]) } },
        { provide: SchedulesApi, useValue: { getDepartmentSchedule, listTemplates: () => of({ templates: [] }) } },
      ],
    });
    const fixture = TestBed.createComponent(DepartmentSchedule);
    fixture.componentInstance.department.set('d1');
    await fixture.whenStable();
    const calls = getDepartmentSchedule.mock.calls.length;
    events.next({ event: 'ready', personIds: ['p1'] });
    await fixture.whenStable();
    expect(getDepartmentSchedule.mock.calls.length).toBe(calls);
    events.next({ event: 'changed' });
    await fixture.whenStable();
    expect(getDepartmentSchedule.mock.calls.length).toBe(calls + 1);
  });
});
