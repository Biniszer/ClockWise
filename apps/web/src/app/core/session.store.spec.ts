import { TestBed } from '@angular/core/testing';
import { of, throwError } from 'rxjs';

import { DefaultService as OrganizationApi } from '../../api/organization';
import { ApiProblem } from './problems';
import { SessionStore } from './session.store';

function store(getMe: () => unknown) {
  TestBed.configureTestingModule({ providers: [{ provide: OrganizationApi, useValue: { getMe } }] });
  return TestBed.inject(SessionStore);
}

describe('WB-01 SessionStore', () => {
  it('keeps the person and permissions from /v1/me', async () => {
    const me = { personId: 'p1', firstName: 'Anna', lastName: 'Nowak', permissions: ['measures.read'] };
    const session = store(() => of(me));
    await session.load();
    expect(session.status()).toBe('ready');
    expect(session.person()).toEqual(me);
  });

  it('marks an account without a person as unlinked', async () => {
    const session = store(() => throwError(() => new ApiProblem(403, 'unknown_identity', undefined, 'x')));
    await session.load();
    expect(session.status()).toBe('unlinked');
    expect(session.person()).toBeNull();
  });

  it('keeps a network error with its message so the user can retry', async () => {
    const session = store(() => throwError(() => new ApiProblem(0, 'offline', undefined, 'No connection')));
    await session.load();
    expect(session.status()).toBe('error');
    expect(session.error()).toBe('No connection');
    TestBed.resetTestingModule();
  });
});
