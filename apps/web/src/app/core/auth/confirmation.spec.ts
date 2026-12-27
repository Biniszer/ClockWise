import { HttpClient, provideHttpClient, withInterceptors } from '@angular/common/http';
import { HttpTestingController, provideHttpClientTesting } from '@angular/common/http/testing';
import { TestBed } from '@angular/core/testing';
import { ActivatedRoute, Router, convertToParamMap } from '@angular/router';
import { OidcSecurityService } from 'angular-auth-oidc-client';
import { of } from 'rxjs';

import { DefaultService as OrganizationApi } from '../../../api/organization';
import { SessionStore } from '../session.store';
import { Confirm } from './confirm';
import { Confirmation, authCheckUrl, codeChallenge, confirmationInterceptor } from './confirmation';

const request = { id: 'r1', operation: 'activation_code', status: 'awaiting_confirmation' };

function setup(query: Record<string, string> = {}) {
  const router = { url: '/people/p1', navigate: vi.fn(), navigateByUrl: vi.fn() };
  TestBed.configureTestingModule({
    providers: [
      provideHttpClient(withInterceptors([confirmationInterceptor])),
      provideHttpClientTesting(),
      { provide: Router, useValue: router },
      {
        provide: OidcSecurityService,
        useValue: { getConfiguration: () => of({ authority: 'https://idp', clientId: 'web' }) },
      },
      { provide: SessionStore, useValue: { person: () => ({ personId: 'me', login: 'ola' }) } },
      { provide: ActivatedRoute, useValue: { snapshot: { queryParamMap: convertToParamMap(query) } } },
      OrganizationApi,
    ],
  });
  return { router, http: TestBed.inject(HttpClient), backend: TestBed.inject(HttpTestingController) };
}

function text(root: HTMLElement, test: string): string | undefined {
  return root.querySelector(`[data-test=${test}]`)?.textContent?.trim();
}

describe('confirmation of a sensitive operation', () => {
  beforeEach(() => sessionStorage.clear());

  it('turns a challenge into a visit to the confirmation page and lets other answers through', () => {
    const { router, http, backend } = setup();
    const answers: unknown[] = [];
    http.post('/organization/v1/roles', {}).subscribe((x) => answers.push(x));
    backend
      .expectOne('/organization/v1/roles')
      .flush({ request, nonce: 'n1' }, { status: 202, statusText: 'Accepted' });
    expect(router.navigate).toHaveBeenCalledWith(['/confirm']);
    expect(TestBed.inject(Confirmation).pending()).toEqual({ request, nonce: 'n1', returnTo: '/people/p1' });
    http.post('/organization/v1/roles', {}).subscribe((x) => answers.push(x));
    backend.expectOne('/organization/v1/roles').flush({ request }, { status: 202, statusText: 'Accepted' });
    expect(answers).toEqual([{ request }]);
  });

  it('asks Zitadel for a new login with the nonce and PKCE', async () => {
    setup();
    const confirmation = TestBed.inject(Confirmation);
    const url = new URL(await confirmation.loginUrl({ request: request as never, nonce: 'n1', returnTo: '/' }));
    const saved = confirmation.pending();
    expect(url.origin + url.pathname).toBe('https://idp/oauth/v2/authorize');
    expect(Object.fromEntries(url.searchParams)).toMatchObject({
      prompt: 'login',
      nonce: 'n1',
      login_hint: 'ola',
      scope: 'openid',
      state: saved?.state,
      code_challenge: await codeChallenge(saved?.verifier ?? ''),
      code_challenge_method: 'S256',
    });
  });

  it('keeps its own state away from the check of the main session', () => {
    expect(authCheckUrl(new URL('https://cw/confirm?code=c&state=s'))).toBe('https://cw/confirm');
    expect(authCheckUrl(new URL('https://cw/callback?code=c&state=s'))).toBeUndefined();
  });

  it('matches the PKCE example of RFC 7636', async () => {
    expect(await codeChallenge('dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk')).toBe(
      'E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM',
    );
  });

  it('shows the code after the login and forgets the request', async () => {
    const { backend } = setup({ code: 'c1', state: 's1' });
    sessionStorage.setItem(
      'clockwise.confirmation',
      JSON.stringify({ request, nonce: 'n1', returnTo: '/people/p1', verifier: 'v', state: 's1' }),
    );
    const fixture = TestBed.createComponent(Confirm);
    await vi.waitFor(() => backend.expectOne('https://idp/oauth/v2/token').flush({ id_token: 'idt' }));
    await vi.waitFor(() => {
      const confirm = backend.expectOne((r) => r.url.endsWith('/v1/access-requests/r1/confirm'));
      expect(confirm.request.body).toEqual({ idToken: 'idt' });
      confirm.flush({ code: 'ABC', qr: 'cG5n', expiresAt: '2026-12-30T10:00:00Z', url: 'https://idp/x' });
    });
    await vi.waitFor(() => {
      fixture.detectChanges();
      expect(text(fixture.nativeElement, 'confirm-code')).toBe('ABC');
    });
    expect(sessionStorage.length).toBe(0);
  });

  it('refuses a return with another state', () => {
    const { backend } = setup({ code: 'c1', state: 'other' });
    sessionStorage.setItem(
      'clockwise.confirmation',
      JSON.stringify({ request, nonce: 'n1', returnTo: '/', verifier: 'v', state: 's1' }),
    );
    const fixture = TestBed.createComponent(Confirm);
    fixture.detectChanges();
    expect(text(fixture.nativeElement, 'confirm-failed')).toBeTruthy();
    backend.expectNone('https://idp/oauth/v2/token');
  });
});
