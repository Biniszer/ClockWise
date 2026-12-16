import { Route } from '@angular/router';

import { signedIn } from './core/auth/auth';
import { Callback } from './core/auth/callback';
import { Login } from './core/auth/login';
import { requirePermission } from './core/permissions';

export const appRoutes: Route[] = [
  { path: 'login', component: Login },
  { path: 'callback', component: Callback },
  {
    path: 'period',
    canActivate: [signedIn],
    loadComponent: () => import('./features/my-period/my-period').then((m) => m.MyPeriod),
  },
  {
    path: 'requests',
    canActivate: [signedIn],
    loadComponent: () => import('./features/my-requests/my-requests').then((m) => m.MyRequests),
  },
  {
    path: 'people/:personId/period',
    canActivate: [signedIn, requirePermission('measures.read')],
    loadComponent: () => import('./features/my-period/my-period').then((m) => m.MyPeriod),
  },
  {
    path: '',
    canActivate: [signedIn],
    loadChildren: () => import('./features/my-day/my-day.routes').then((m) => m.myDayRoutes),
  },
  { path: '**', redirectTo: '' },
];
