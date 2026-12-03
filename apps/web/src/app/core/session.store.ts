import { inject } from '@angular/core';
import { patchState, signalStore, withMethods, withState } from '@ngrx/signals';
import { firstValueFrom } from 'rxjs';

import { DefaultService as OrganizationApi, Me } from '../../api/organization';
import { ApiProblem } from './problems';

export type AuthState = 'checking' | 'in' | 'out' | 'unavailable';
export type SessionStatus = 'idle' | 'loading' | 'ready' | 'unlinked' | 'error';

interface SessionState {
  auth: AuthState;
  status: SessionStatus;
  person: Me | null;
  error: string | null;
}

const initial: SessionState = { auth: 'checking', status: 'idle', person: null, error: null };

export const SessionStore = signalStore(
  { providedIn: 'root' },
  withState(initial),
  withMethods((store, api = inject(OrganizationApi)) => ({
    authChecked(auth: Exclude<AuthState, 'checking'>): void {
      patchState(store, { auth });
    },
    async load(): Promise<void> {
      patchState(store, { status: 'loading', error: null });
      try {
        const person = await firstValueFrom(api.getMe());
        patchState(store, { status: 'ready', person });
      } catch (error) {
        if (error instanceof ApiProblem && error.code === 'unknown_identity') {
          patchState(store, { status: 'unlinked', person: null });
          return;
        }
        patchState(store, {
          status: 'error',
          person: null,
          error: error instanceof Error ? error.message : String(error),
        });
      }
    },
  })),
);
