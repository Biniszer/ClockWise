import { Route } from '@angular/router';

import { signedIn } from './core/auth/auth';
import { Callback } from './core/auth/callback';
import { Login } from './core/auth/login';

export const appRoutes: Route[] = [
  { path: 'login', component: Login },
  { path: 'callback', component: Callback },
  {
    path: '',
    canActivate: [signedIn],
    loadChildren: () => import('./features/my-day/my-day.routes').then((m) => m.myDayRoutes),
  },
  { path: '**', redirectTo: '' },
];
