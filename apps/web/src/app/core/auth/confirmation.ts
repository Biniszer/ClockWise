import { HttpClient, HttpInterceptorFn, HttpParams, HttpResponse } from '@angular/common/http';
import { Injectable, inject } from '@angular/core';
import { Router } from '@angular/router';
import { OidcSecurityService } from 'angular-auth-oidc-client';
import { NEVER, firstValueFrom, mergeMap, of } from 'rxjs';

import { AccessChallenge, AccessRequest, DefaultService as OrganizationApi } from '../../../api/organization';
import { SessionStore } from '../session.store';

const KEY = 'clockwise.confirmation';

export interface PendingConfirmation {
  request: AccessRequest;
  nonce: string;
  returnTo: string;
  verifier?: string;
  state?: string;
}

export function authCheckUrl({ origin, pathname }: Pick<Location, 'origin' | 'pathname'>): string | undefined {
  return pathname === '/confirm' ? origin + pathname : undefined;
}

export function isChallenge(body: unknown): body is AccessChallenge & { nonce: string } {
  return typeof body === 'object' && body !== null && 'request' in body && 'nonce' in body;
}

function base64url(bytes: Uint8Array): string {
  return btoa(String.fromCharCode(...bytes))
    .replaceAll('+', '-')
    .replaceAll('/', '_')
    .replaceAll('=', '');
}

const random = () => base64url(crypto.getRandomValues(new Uint8Array(32)));

export async function codeChallenge(verifier: string): Promise<string> {
  return base64url(new Uint8Array(await crypto.subtle.digest('SHA-256', new TextEncoder().encode(verifier))));
}

@Injectable({ providedIn: 'root' })
export class Confirmation {
  private readonly router = inject(Router);
  private readonly oidc = inject(OidcSecurityService);
  private readonly http = inject(HttpClient);
  private readonly organization = inject(OrganizationApi);
  private readonly session = inject(SessionStore);

  ask(challenge: AccessChallenge & { nonce: string }): void {
    this.save({ request: challenge.request, nonce: challenge.nonce, returnTo: this.router.url });
    void this.router.navigate(['/confirm']);
  }

  pending(): PendingConfirmation | null {
    const raw = sessionStorage.getItem(KEY);
    return raw ? (JSON.parse(raw) as PendingConfirmation) : null;
  }

  clear(): void {
    sessionStorage.removeItem(KEY);
  }

  async loginUrl(pending: PendingConfirmation): Promise<string> {
    const { authority, clientId } = await this.client();
    const [verifier, state] = [random(), random()];
    this.save({ ...pending, verifier, state });
    const query = new URLSearchParams({
      client_id: clientId,
      redirect_uri: `${location.origin}/confirm`,
      response_type: 'code',
      scope: 'openid',
      prompt: 'login',
      nonce: pending.nonce,
      state,
      code_challenge: await codeChallenge(verifier),
      code_challenge_method: 'S256',
    });
    const login = this.session.person()?.login;
    if (login) {
      query.set('login_hint', login);
    }
    return `${authority}/oauth/v2/authorize?${query}`;
  }

  async finish(pending: PendingConfirmation, code: string): Promise<HttpResponse<unknown>> {
    const { authority, clientId } = await this.client();
    const tokens = await firstValueFrom(
      this.http.post<{ id_token: string }>(
        `${authority}/oauth/v2/token`,
        new HttpParams({
          fromObject: {
            grant_type: 'authorization_code',
            code,
            client_id: clientId,
            redirect_uri: `${location.origin}/confirm`,
            code_verifier: pending.verifier ?? '',
          },
        }),
      ),
    );
    return firstValueFrom(
      this.organization.confirmAccessRequest(
        { id: pending.request.id, accessConfirmation: { idToken: tokens.id_token } },
        'response',
      ),
    );
  }

  private async client(): Promise<{ authority: string; clientId: string }> {
    const c = await firstValueFrom(this.oidc.getConfiguration());
    return { authority: c?.authority ?? '', clientId: c?.clientId ?? '' };
  }

  private save(pending: PendingConfirmation): void {
    sessionStorage.setItem(KEY, JSON.stringify(pending));
  }
}

export const confirmationInterceptor: HttpInterceptorFn = (request, next) => {
  if (!request.url.startsWith('/organization/')) {
    return next(request);
  }
  const confirmation = inject(Confirmation);
  return next(request).pipe(
    mergeMap((event) => {
      if (event instanceof HttpResponse && event.status === 202 && isChallenge(event.body)) {
        confirmation.ask(event.body);
        return NEVER;
      }
      return of(event);
    }),
  );
};
