import { Injectable, inject } from '@angular/core';
import { OidcSecurityService } from 'angular-auth-oidc-client';
import { Observable, Subject, firstValueFrom, share, timer } from 'rxjs';

export type Service = 'worktime' | 'absences' | 'schedules' | 'reports';
export type Change = 'ready' | 'changed';

export interface ChangeEvent {
  event: Change;
  personId?: string;
}

export const MAX_STREAMS = 3;

export class SseParser {
  private buffer = '';
  private event = '';
  private data = '';

  push(chunk: string): string[] {
    return this.messages(chunk).map((m) => m.event);
  }

  messages(chunk: string): { event: string; data: string }[] {
    this.buffer += chunk;
    const out: { event: string; data: string }[] = [];
    for (;;) {
      const end = this.buffer.search(/\r|\n/);
      if (end < 0 || (this.buffer[end] === '\r' && end === this.buffer.length - 1)) {
        return out;
      }
      const line = this.buffer.slice(0, end);
      this.buffer = this.buffer.slice(this.buffer.startsWith('\r\n', end) ? end + 2 : end + 1);
      if (line === '') {
        if (this.event) {
          out.push({ event: this.event, data: this.data });
        }
        this.event = '';
        this.data = '';
      } else if (line.startsWith('event:')) {
        this.event = line.slice('event:'.length).replace(/^ /, '');
      } else if (line.startsWith('data:')) {
        this.data += line.slice('data:'.length).replace(/^ /, '');
      }
    }
  }
}

export function streamUrl(service: Service, persons: readonly string[]): string {
  switch (service) {
    case 'worktime':
      return `/worktime/v1/changes?${persons.map((p) => `person=${encodeURIComponent(p)}`).join('&')}`;
    case 'reports':
      return '/reports/v1/changes';
    case 'absences':
    case 'schedules':
      return `/${service}/v1/changes?${persons.map((p) => `person=${encodeURIComponent(p)}`).join('&')}`;
  }
}

export function backoff(attempt: number): number {
  return Math.min(30_000, 1_000 * 2 ** attempt);
}

interface Open {
  stream: Observable<ChangeEvent>;
  close: Subject<void>;
}

@Injectable({ providedIn: 'root' })
export class ChangesService {
  private readonly oidc = inject(OidcSecurityService);
  private readonly open = new Map<string, Open>();

  watch(service: Service, persons: readonly string[]): Observable<ChangeEvent> {
    const url = streamUrl(service, [...persons].sort());
    const existing = this.open.get(url);
    if (existing) {
      this.open.delete(url);
      this.open.set(url, existing);
      return existing.stream;
    }
    while (this.open.size >= MAX_STREAMS) {
      const [oldest, entry] = this.open.entries().next().value as [string, Open];
      this.open.delete(oldest);
      entry.close.next();
    }
    const close = new Subject<void>();
    const stream = this.connect(url, close).pipe(
      share({
        resetOnRefCountZero: () => {
          this.open.delete(url);
          return timer(0);
        },
      }),
    );
    this.open.set(url, { stream, close });
    return stream;
  }

  streams(): number {
    return this.open.size;
  }

  private connect(url: string, close: Subject<void>): Observable<ChangeEvent> {
    return new Observable<ChangeEvent>((subscriber) => {
      const abort = new AbortController();
      const closed = close.subscribe(() => {
        abort.abort();
        subscriber.complete();
      });
      const run = async () => {
        let missed = false;
        for (let attempt = 0; !abort.signal.aborted; attempt++) {
          try {
            const token = await firstValueFrom(this.oidc.getAccessToken());
            const response = await fetch(url, {
              headers: { Authorization: `Bearer ${token}`, Accept: 'text/event-stream' },
              signal: abort.signal,
            });
            if (!response.ok || !response.body) {
              throw new Error(`changes: HTTP ${response.status}`);
            }
            attempt = 0;
            const reader = response.body.pipeThrough(new TextDecoderStream()).getReader();
            const parser = new SseParser();
            for (;;) {
              const { value, done } = await reader.read();
              if (done) {
                break;
              }
              for (const m of parser.messages(value)) {
                if (m.event === 'ready' || m.event === 'changed') {
                  const personId = m.event === 'changed' ? personOf(m.data) : undefined;
                  subscriber.next(personId ? { event: m.event, personId } : { event: m.event });
                }
                if (m.event === 'ready' && missed) {
                  subscriber.next({ event: 'changed' });
                }
              }
            }
          } catch {
            if (abort.signal.aborted) {
              return;
            }
          }
          missed = true;
          await new Promise((resolve) => setTimeout(resolve, backoff(attempt)));
        }
      };
      void run();
      return () => {
        closed.unsubscribe();
        abort.abort();
      };
    });
  }
}

function personOf(data: string): string | undefined {
  try {
    const parsed = JSON.parse(data) as { personId?: unknown };
    return typeof parsed.personId === 'string' ? parsed.personId : undefined;
  } catch {
    return undefined;
  }
}
