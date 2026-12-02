import { Injectable, InjectionToken, inject } from '@angular/core';
import { OidcSecurityService } from 'angular-auth-oidc-client';
import { Observable, firstValueFrom } from 'rxjs';

export type Change = 'ready' | 'changed';

export interface PersonChanges {
  changes(personId: string): Observable<Change>;
}

export class SseParser {
  private buffer = '';
  private event = '';

  push(chunk: string): string[] {
    this.buffer += chunk;
    const events: string[] = [];
    for (;;) {
      const end = this.buffer.search(/\r|\n/);
      if (end < 0 || (this.buffer[end] === '\r' && end === this.buffer.length - 1)) {
        return events;
      }
      const line = this.buffer.slice(0, end);
      this.buffer = this.buffer.slice(this.buffer.startsWith('\r\n', end) ? end + 2 : end + 1);
      if (line === '') {
        if (this.event) {
          events.push(this.event);
        }
        this.event = '';
      } else if (line.startsWith('event:')) {
        this.event = line.slice('event:'.length).replace(/^ /, '');
      }
    }
  }
}

@Injectable({ providedIn: 'root' })
export class FetchPersonChanges implements PersonChanges {
  private readonly oidc = inject(OidcSecurityService);

  changes(personId: string): Observable<Change> {
    return new Observable<Change>((subscriber) => {
      const abort = new AbortController();
      const run = async () => {
        const token = await firstValueFrom(this.oidc.getAccessToken());
        const response = await fetch(`/worktime/v1/persons/${encodeURIComponent(personId)}/changes`, {
          headers: { Authorization: `Bearer ${token}`, Accept: 'text/event-stream' },
          signal: abort.signal,
        });
        if (!response.ok || !response.body) {
          throw new Error(`person changes: HTTP ${response.status}`);
        }
        const reader = response.body.pipeThrough(new TextDecoderStream()).getReader();
        const parser = new SseParser();
        for (;;) {
          const { value, done } = await reader.read();
          if (done) {
            break;
          }
          for (const event of parser.push(value)) {
            if (event === 'ready' || event === 'changed') {
              subscriber.next(event);
            }
          }
        }
        subscriber.complete();
      };
      run().catch((error: unknown) => {
        if (!abort.signal.aborted) {
          subscriber.error(error);
        }
      });
      return () => abort.abort();
    });
  }
}

export const PERSON_CHANGES = new InjectionToken<PersonChanges>('PERSON_CHANGES', {
  providedIn: 'root',
  factory: () => inject(FetchPersonChanges),
});
