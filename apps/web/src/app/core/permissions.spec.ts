import { signal } from '@angular/core';
import { TestBed } from '@angular/core/testing';
import { ActivatedRouteSnapshot, Router, RouterStateSnapshot, UrlTree } from '@angular/router';
import { Observable, firstValueFrom } from 'rxjs';

import { requirePermission } from './permissions';
import { SessionStore } from './session.store';

describe('requirePermission', () => {
  it('waits for the session before deciding, so a reload keeps the page', async () => {
    const auth = signal('checking');
    const status = signal('idle');
    const person = signal<{ permissions: string[] } | null>(null);
    TestBed.configureTestingModule({
      providers: [{ provide: SessionStore, useValue: { auth, status, person } }],
    });
    const result = TestBed.runInInjectionContext(() =>
      requirePermission('holidays.configure')({} as ActivatedRouteSnapshot, {} as RouterStateSnapshot),
    ) as Observable<boolean | UrlTree>;
    const decision = firstValueFrom(result);
    auth.set('in');
    status.set('loading');
    TestBed.tick();
    person.set({ permissions: ['holidays.configure'] });
    status.set('ready');
    TestBed.tick();
    expect(await decision).toBe(true);
  });

  it('sends people without the permission home', async () => {
    TestBed.configureTestingModule({
      providers: [
        {
          provide: SessionStore,
          useValue: { auth: signal('in'), status: signal('ready'), person: signal({ permissions: [] }) },
        },
      ],
    });
    const result = TestBed.runInInjectionContext(() =>
      requirePermission('holidays.configure')({} as ActivatedRouteSnapshot, {} as RouterStateSnapshot),
    ) as Observable<boolean | UrlTree>;
    const decision = await firstValueFrom(result);
    expect(TestBed.inject(Router).serializeUrl(decision as UrlTree)).toBe('/');
  });
});
