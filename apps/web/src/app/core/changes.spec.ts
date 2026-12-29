import { TestBed } from '@angular/core/testing';
import { OidcSecurityService } from 'angular-auth-oidc-client';
import { of } from 'rxjs';

import { ChangesService, MAX_STREAMS, SseParser, backoff, streamUrl } from './changes';

describe('ChangesService', () => {
  beforeEach(() => {
    vi.stubGlobal(
      'fetch',
      vi.fn(() => new Promise(() => undefined)),
    );
    TestBed.configureTestingModule({
      providers: [{ provide: OidcSecurityService, useValue: { getAccessToken: () => of('t') } }],
    });
  });

  afterEach(() => vi.unstubAllGlobals());

  it('keeps at most three streams and closes the oldest', () => {
    const service = TestBed.inject(ChangesService);
    const completed: string[] = [];
    for (const person of ['a', 'b', 'c', 'd']) {
      service.watch('worktime', [person]).subscribe({ complete: () => completed.push(person) });
    }
    expect(service.streams()).toBe(MAX_STREAMS);
    expect(completed).toEqual(['a']);
  });

  it('shares one stream for the same people', () => {
    const service = TestBed.inject(ChangesService);
    service.watch('absences', ['b', 'a']).subscribe();
    service.watch('absences', ['a', 'b']).subscribe();
    expect(service.streams()).toBe(1);
  });

  it('reports a change after a reconnect, because events in the gap are lost', async () => {
    vi.useFakeTimers();
    const ready = () => Promise.resolve(new Response('event: ready\ndata: {}\n\n'));
    vi.stubGlobal(
      'fetch',
      vi
        .fn(() => new Promise(() => undefined))
        .mockImplementationOnce(ready)
        .mockImplementationOnce(ready),
    );
    const seen: string[] = [];
    TestBed.inject(ChangesService)
      .watch('reports', [])
      .subscribe((e) => seen.push(e.event));
    await vi.advanceTimersByTimeAsync(500);
    expect(seen).toEqual(['ready']);
    await vi.advanceTimersByTimeAsync(1_000);
    expect(seen).toEqual(['ready', 'ready', 'changed']);
    vi.useRealTimers();
  });

  it('builds the stream address of each service', () => {
    expect(streamUrl('worktime', ['p', 'q'])).toBe('/worktime/v1/changes?person=p&person=q');
    expect(streamUrl('schedules', ['a', 'b'])).toBe('/schedules/v1/changes?person=a&person=b');
    expect(streamUrl('reports', [])).toBe('/reports/v1/changes');
  });

  it('backs off up to thirty seconds', () => {
    expect([0, 1, 4, 10].map(backoff)).toEqual([1_000, 2_000, 16_000, 30_000]);
  });

  it('reads the person of a change', () => {
    const parser = new SseParser();
    expect(parser.messages('event: changed\ndata: {"personId":"p1"}\n\n')).toEqual([
      { event: 'changed', data: '{"personId":"p1"}' },
    ]);
  });
});
