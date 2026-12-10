import { Injectable, InjectionToken, inject } from '@angular/core';
import { Observable, map } from 'rxjs';

import { Change, ChangesService } from '../../core/changes';

export type { Change } from '../../core/changes';
export { SseParser } from '../../core/changes';

export interface PersonChanges {
  changes(personId: string): Observable<Change>;
}

@Injectable({ providedIn: 'root' })
export class FetchPersonChanges implements PersonChanges {
  private readonly streams = inject(ChangesService);

  changes(personId: string): Observable<Change> {
    return this.streams.watch('worktime', [personId]).pipe(map((e) => e.event));
  }
}

export const PERSON_CHANGES = new InjectionToken<PersonChanges>('PERSON_CHANGES', {
  providedIn: 'root',
  factory: () => inject(FetchPersonChanges),
});
