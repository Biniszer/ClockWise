import { TestBed } from '@angular/core/testing';
import { ActivatedRoute, convertToParamMap, provideRouter } from '@angular/router';
import { NEVER, of, throwError } from 'rxjs';

import { Calculation, DefaultService as WorktimeApi } from '../../../api/worktime';
import { ChangesService } from '../../core/changes';
import { SessionStore } from '../../core/session.store';
import { MyPeriod } from './my-period';

const period = { employmentId: 'e1', start: '2026-03-01', end: '2026-03-31', partial: true, measures: {} };
const detail: Calculation = {
  segments: [],
  periods: [{ ...period, measures: { worked: 9600, period_norm: 10080, night: 60 } }],
  days: [{ employmentId: 'e1', date: '2026-03-02', measures: { day_norm: 480, worked: 500 } }],
  issues: [{ code: 'missing_out', date: '2026-03-02', blocksClosing: true, employmentId: 'e1' } as never],
};

async function render(history: unknown) {
  const calculation = vi.fn(({ from, to }: { from: string; to: string }) =>
    of(from === to ? { segments: [], days: [], issues: [], periods: [period] } : detail),
  );
  TestBed.configureTestingModule({
    providers: [
      provideRouter([]),
      { provide: ActivatedRoute, useValue: { paramMap: of(convertToParamMap({})) } },
      {
        provide: SessionStore,
        useValue: { person: () => ({ personId: 'p1', firstName: 'A', lastName: 'B', permissions: [] }) },
      },
      { provide: ChangesService, useValue: { watch: () => NEVER } },
      { provide: WorktimeApi, useValue: { calculation, settlementHistory: () => history } },
    ],
  });
  const fixture = TestBed.createComponent(MyPeriod);
  fixture.detectChanges();
  await fixture.whenStable();
  fixture.detectChanges();
  return { fixture, calculation, html: fixture.nativeElement as HTMLElement };
}

describe('MyPeriod', () => {
  it('shows the period of today with its calendar, summary, state and blocking problems', async () => {
    const { html, calculation } = await render(of({ period: { state: 'accepted' } }));
    expect(html.querySelector('[data-test=range]')?.textContent).toContain('2026-03-01 – 2026-03-31');
    expect(html.querySelectorAll('[data-test=calendar] .day:not(.outside)')).toHaveLength(31);
    expect(html.querySelector('[data-test=state]')?.textContent).toContain('Accepted');
    expect(html.querySelector('[data-test=blocks]')?.textContent).toContain('1');
    expect(html.querySelector('[data-test=summary]')?.textContent).toContain('160:00');
    expect(calculation).toHaveBeenCalledWith({ id: 'p1', from: '2026-03-01', to: '2026-03-31' });
  });

  it('hides the state when the settlement is not visible', async () => {
    const { html } = await render(throwError(() => new Error('403')));
    expect(html.querySelector('[data-test=state]')).toBeNull();
  });
});
