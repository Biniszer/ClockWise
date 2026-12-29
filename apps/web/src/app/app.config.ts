import { HttpClient, provideHttpClient, withInterceptors } from '@angular/common/http';
import { ApplicationConfig, ErrorHandler, inject, provideBrowserGlobalErrorListeners } from '@angular/core';
import { provideRouter } from '@angular/router';
import Aura from '@primeuix/themes/aura';
import { StsConfigLoader, provideAuth } from 'angular-auth-oidc-client';
import { providePrimeNG } from 'primeng/config';

import { appRoutes } from './app.routes';
import { oidcLoader } from './core/auth/auth';
import { authorizationInterceptor } from './core/auth/authorization';
import { confirmationInterceptor } from './core/auth/confirmation';
import { UnexpectedErrors } from './core/errors';
import { problemsInterceptor } from './core/problems';

export const appConfig = (license?: string): ApplicationConfig => ({
  providers: [
    provideBrowserGlobalErrorListeners(),
    provideRouter(appRoutes),
    provideHttpClient(withInterceptors([authorizationInterceptor, confirmationInterceptor, problemsInterceptor])),
    provideAuth({ loader: { provide: StsConfigLoader, useFactory: () => oidcLoader(inject(HttpClient)) } }),
    providePrimeNG({ license, theme: { preset: Aura, options: { darkModeSelector: 'system' } } }),
    { provide: ErrorHandler, useExisting: UnexpectedErrors },
  ],
});
