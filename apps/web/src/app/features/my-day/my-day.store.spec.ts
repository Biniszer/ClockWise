import { TestBed } from '@angular/core/testing';
import { Observable, Subject, of } from 'rxjs';

import { Calculation, DefaultService as WorktimeApi } from '../../../api/worktime';
import { CLOCK } from './day';
import { MyDayStore, retryDelay } from './my-day.store';
import { Change, PERSON_CHANGES } from './person-changes';

const empty: Calculation = { days: [], issues: [], periods: [], segments: [] };

function setup() {
  const streams: Subject<Change>[] = [];
  const calculation = vi.fn(() => of(empty));
  const changes = vi.fn((): Observable<Change> => {
    const s = new Subject<Change>();
    streams.push(s);
    return s;
  });
  TestBed.configureTestingModule({
    providers: [
      { provide: WorktimeApi, useValue: { calculation } },
      { provide: PERSON_CHANGES, useValue: { changes } },
      { provide: CLOCK, useValue: () => new Date(2026, 11, 2, 8, 15, 30) },
    ],
  });
  return { store: TestBed.inject(MyDayStore), streams, calculation, changes };
}

describe('WB-03 MyDayStore', () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => vi.useRealTimers());

  it('loads on open, on ready and on every change', () => {
    const { store, streams, calculation } = setup();
    store.open('p1');
    expect(calculation).toHaveBeenCalledTimes(1);
    expect(calculation).toHaveBeenLastCalledWith({ id: 'p1', from: '2026-12-02', to: '2026-12-02' });
    streams[0].next('ready');
    streams[0].next('changed');
    expect(calculation).toHaveBeenCalledTimes(3);
    expect(store.stream()).toBe('open');
  });

  it('opens no stream for a day other than today but still refreshes every 5 minutes', () => {
    const { store, changes, calculation } = setup();
    store.open('p1', '2026-12-01');
    expect(changes).not.toHaveBeenCalled();
    expect(store.stream()).toBe('off');
    vi.advanceTimersByTime(5 * 60_000);
    expect(calculation).toHaveBeenCalledTimes(2);
  });

  it('reconnects after 1, 2, 4 … 30 s and loads again on ready', () => {
    const { store, streams, calculation } = setup();
    store.open('p1');
    const waits = [1000, 2000, 4000, 8000, 16000, 30000, 30000];
    for (const [i, wait] of waits.entries()) {
      streams[i].error(new Error('lost'));
      expect(store.stream()).toBe('retrying');
      vi.advanceTimersByTime(wait - 1);
      expect(streams).toHaveLength(i + 1);
      vi.advanceTimersByTime(1);
      expect(streams).toHaveLength(i + 2);
    }
    const before = calculation.mock.calls.length;
    streams.at(-1)?.next('ready');
    expect(calculation).toHaveBeenCalledTimes(before + 1);
    streams.at(-1)?.error(new Error('lost again'));
    vi.advanceTimersByTime(1000);
    expect(streams).toHaveLength(waits.length + 2);
  });

  it('reconnects at once when the server closes the stream', () => {
    const { store, streams } = setup();
    store.open('p1');
    streams[0].complete();
    expect(streams).toHaveLength(2);
  });

  it('computes the backoff', () => {
    expect([1, 2, 3, 4, 5, 6, 7].map(retryDelay)).toEqual([1000, 2000, 4000, 8000, 16000, 30000, 30000]);
  });
});
