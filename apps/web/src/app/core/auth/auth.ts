import { HttpClient } from '@angular/common/http';
import { inject } from '@angular/core';
import { toObservable } from '@angular/core/rxjs-interop';
import { CanActivateFn, Router } from '@angular/router';
import { OpenIdConfiguration, StsConfigHttpLoader } from 'angular-auth-oidc-client';
import { filter, map, take } from 'rxjs';

import { SessionStore } from '../session.store';

interface OidcFile {
  authority: string;
  clientId: string;
  projectId: string;
}

export function oidcConfiguration(file: OidcFile, origin: string): OpenIdConfiguration {
  return {
    authority: file.authority,
    clientId: file.clientId,
    redirectUrl: `${origin}/callback`,
    postLogoutRedirectUri: `${origin}/`,
    scope: `openid profile offline_access urn:zitadel:iam:org:project:id:${file.projectId}:aud`,
    responseType: 'code',
    silentRenew: true,
    useRefreshToken: true,
    renewTimeBeforeTokenExpiresInSeconds: 30,
    ignoreNonceAfterRefresh: true,
  };
}

export const oidcLoader = (http: HttpClient) =>
  new StsConfigHttpLoader(http.get<OidcFile>('/oidc.json').pipe(map((f) => oidcConfiguration(f, location.origin))));

export const signedIn: CanActivateFn = () => {
  const router = inject(Router);
  return toObservable(inject(SessionStore).auth).pipe(
    filter((auth) => auth !== 'checking'),
    take(1),
    map((auth) => (auth === 'in' ? true : router.createUrlTree(['/login']))),
  );
};
