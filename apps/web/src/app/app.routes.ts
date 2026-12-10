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
    path: 'department',
    canActivate: [signedIn, requirePermission('measures.read')],
    loadComponent: () => import('./features/department/department').then((m) => m.Department),
  },
  {
    path: 'people/:personId/record',
    canActivate: [signedIn, requirePermission('measures.read')],
    loadComponent: () => import('./features/person-record/record').then((m) => m.PersonRecord),
  },
  {
    path: 'settlement',
    canActivate: [signedIn, requirePermission('settlement.approve', 'period.close')],
    loadComponent: () => import('./features/settlement/settlement').then((m) => m.Settlement),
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
