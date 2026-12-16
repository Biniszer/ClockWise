import { HttpInterceptorFn } from '@angular/common/http';
import { inject } from '@angular/core';
import { OidcSecurityService } from 'angular-auth-oidc-client';
import { switchMap, take } from 'rxjs';

const apis = ['/organization/', '/attendance/', '/worktime/', '/absences/', '/schedules/', '/reports/'];

export function isApi(url: string): boolean {
  return apis.some((prefix) => url.startsWith(prefix));
}

export const authorizationInterceptor: HttpInterceptorFn = (request, next) => {
  if (!isApi(request.url)) {
    return next(request);
  }
  return inject(OidcSecurityService)
    .getAccessToken()
    .pipe(
      take(1),
      switchMap((token) => next(token ? request.clone({ setHeaders: { Authorization: `Bearer ${token}` } }) : request)),
    );
};
