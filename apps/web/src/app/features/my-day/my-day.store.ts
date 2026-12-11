import { computed, inject } from '@angular/core';
import { patchState, signalStore, withComputed, withHooks, withMethods, withState } from '@ngrx/signals';
import { EMPTY, Subscription, defer, interval, merge, repeat, retry, tap, timer } from 'rxjs';

import { Calculation, DefaultService as WorktimeApi } from '../../../api/worktime';
import { CLOCK, Presence, dayMeasures, isoDay, issueCodes, presence } from './day';
import { PERSON_CHANGES } from './person-changes';

export const REFRESH_MS = 5 * 60_000;
export const MAX_RETRY_MS = 30_000;

export type StreamState = 'off' | 'connecting' | 'open' | 'retrying';

interface MyDayState {
  personId: string | null;
  day: string;
  calculation: Calculation | null;
  loading: boolean;
  error: string | null;
  stream: StreamState;
}

export function retryDelay(attempt: number): number {
  return Math.min(1000 * 2 ** (attempt - 1), MAX_RETRY_MS);
}

export const MyDayStore = signalStore(
  { providedIn: 'root' },
  withState<MyDayState>({ personId: null, day: '', calculation: null, loading: false, error: null, stream: 'off' }),
  withComputed((store, clock = inject(CLOCK)) => ({
    isToday: computed(() => store.day() === isoDay(clock())),
    measures: computed(() => {
      const c = store.calculation();
      return c ? dayMeasures(c, store.day()) : null;
    }),
    issues: computed(() => {
      const c = store.calculation();
      return c ? issueCodes(c, store.day()) : [];
    }),
    dayIssues: computed(() => store.calculation()?.issues.filter((i) => i.date === store.day()) ?? []),
    segments: computed(() => store.calculation()?.segments.filter((s) => s.workDate === store.day()) ?? []),
  })),
  withComputed((store) => ({
    presence: computed<Presence>(() => (store.isToday() ? presence(store.segments()) : { kind: 'off' })),
    noPolicy: computed(() => store.issues().includes('no_policy')),
    noEmployment: computed(() => {
      const c = store.calculation();
      const day = store.day();
      // a day without facts has no entry in `days`; an employment still has a settlement period covering it
      return (
        c !== null &&
        !c.days.some((d) => d.date === day) &&
        !c.periods.some((p) => p.start <= day && day <= p.end) &&
        !store.issues().includes('no_policy')
      );
    }),
  })),
  withMethods((store, api = inject(WorktimeApi), changes = inject(PERSON_CHANGES), clock = inject(CLOCK)) => {
    let loading: Subscription | undefined;
    let watching: Subscription | undefined;

    const load = () => {
      const id = store.personId();
      if (!id) {
        return;
      }
      loading?.unsubscribe();
      patchState(store, { loading: true });
      loading = api.calculation({ id, from: store.day(), to: store.day() }).subscribe({
        next: (calculation) => patchState(store, { calculation, loading: false, error: null }),
        error: (error: unknown) =>
          patchState(store, { loading: false, error: error instanceof Error ? error.message : String(error) }),
      });
    };

    const watch = () => {
      watching?.unsubscribe();
      const id = store.personId();
      if (!id) {
        return;
      }
      const live = store.day() === isoDay(clock());
      const stream = live
        ? defer(() => {
            patchState(store, { stream: 'connecting' });
            return changes.changes(id);
          }).pipe(
            tap({
              next: () => patchState(store, { stream: 'open' }),
              error: () => patchState(store, { stream: 'retrying' }),
            }),
            retry({ delay: (_, attempt) => timer(retryDelay(attempt)), resetOnSuccess: true }),
            repeat(),
          )
        : EMPTY;
      patchState(store, { stream: live ? 'connecting' : 'off' });
      watching = merge(stream, interval(REFRESH_MS)).subscribe(() => load());
      load();
    };

    const close = () => {
      watching?.unsubscribe();
      loading?.unsubscribe();
      patchState(store, { stream: 'off', personId: null });
    };

    return {
      load,
      close,
      open(personId: string, day = isoDay(clock())): void {
        patchState(store, { personId, day, calculation: null, error: null });
        watch();
      },
      setDay(day: string): void {
        if (day === store.day()) {
          return;
        }
        patchState(store, { day, calculation: null, error: null });
        watch();
      },
    };
  }),
  withHooks({ onDestroy: (store) => store.close() }),
);
