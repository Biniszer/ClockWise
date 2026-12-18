import { computed, inject } from '@angular/core';
import { patchState, signalStore, withComputed, withMethods, withState } from '@ngrx/signals';
import { Observable, catchError, firstValueFrom, map, of } from 'rxjs';

import { DefaultService as AbsencesApi } from '../../api/absences';
import { DefaultService as SchedulesApi } from '../../api/schedules';
import { DefaultService as WorktimeApi } from '../../api/worktime';
import { hasAny } from './permissions';
import { SessionStore } from './session.store';

export const PAGE = 100;
export const REFRESH_MS = 5 * 60_000;

export function badge(total: number): string {
  return total === 0 ? '' : total > PAGE - 1 ? '99+' : String(total);
}

interface InboxState {
  corrections: number;
  absences: number;
  swaps: number;
  incoming: number;
}

export const InboxStore = signalStore(
  { providedIn: 'root' },
  withState<InboxState>({ corrections: 0, absences: 0, swaps: 0, incoming: 0 }),
  withComputed((store) => ({
    total: computed(() => store.corrections() + store.absences() + store.swaps()),
  })),
  withMethods(
    (
      store,
      session = inject(SessionStore),
      worktime = inject(WorktimeApi),
      absences = inject(AbsencesApi),
      schedules = inject(SchedulesApi),
    ) => {
      const count = (allowed: boolean, source: () => Observable<number>): Promise<number> =>
        allowed ? firstValueFrom(source().pipe(catchError(() => of(0)))) : Promise.resolve(0);
      return {
        async refresh(): Promise<void> {
          const me = session.person();
          const granted = me?.permissions ?? [];
          const today = new Date().toISOString().slice(0, 10);
          const until = new Date(Date.now() + 62 * 86_400_000).toISOString().slice(0, 10);
          const [corrections, pendingAbsences, swaps, incoming] = await Promise.all([
            count(hasAny(granted, ['correction_request.approve']), () =>
              worktime
                .listRequests({ limit: PAGE })
                .pipe(map((p) => p.items.filter((r) => r.state === 'submitted' && r.personId !== me?.personId).length)),
            ),
            count(hasAny(granted, ['absence.approve']), () => absences.listPending().pipe(map((p) => p.items.length))),
            count(hasAny(granted, ['schedule.publish']), () =>
              schedules.pendingSwaps().pipe(map((p) => p.swaps.length)),
            ),
            count(!!me, () =>
              schedules
                .getPersonSchedule({ personId: me?.personId ?? '', from: today, to: until })
                .pipe(
                  map(
                    (s) =>
                      s.swaps.filter((x) => x.state === 'requested' && !x.stale && x.partnerPersonId === me?.personId)
                        .length,
                  ),
                ),
            ),
          ]);
          patchState(store, { corrections, absences: pendingAbsences, swaps, incoming });
        },
      };
    },
  ),
);
