import { Route } from '@angular/router';

import { signedIn } from './core/auth/auth';
import { Callback } from './core/auth/callback';
import { Confirm } from './core/auth/confirm';
import { Login } from './core/auth/login';
import { requirePermission } from './core/permissions';

export const appRoutes: Route[] = [
  { path: 'login', component: Login },
  { path: 'callback', component: Callback },
  { path: 'confirm', canActivate: [signedIn], component: Confirm },
  {
    path: 'access',
    canActivate: [signedIn],
    loadComponent: () => import('./features/access/access').then((m) => m.Access),
  },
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
    path: 'people',
    canActivate: [signedIn, requirePermission('person.manage', 'employment.manage', 'person.read')],
    loadComponent: () => import('./features/people/people').then((m) => m.People),
  },
  {
    path: 'people/import',
    canActivate: [signedIn, requirePermission('person.manage')],
    loadComponent: () => import('./features/people/import').then((m) => m.PeopleImport),
  },
  {
    path: 'people/:personId',
    canActivate: [signedIn, requirePermission('person.manage', 'employment.manage', 'person.read')],
    loadComponent: () => import('./features/people/person').then((m) => m.PersonCard),
  },
  {
    path: 'department-schedule',
    canActivate: [signedIn, requirePermission('schedule.edit', 'schedule.publish')],
    loadComponent: () => import('./features/department-schedule/department-schedule').then((m) => m.DepartmentSchedule),
  },
  {
    path: 'decisions',
    canActivate: [signedIn, requirePermission('correction_request.approve', 'absence.approve', 'schedule.publish')],
    loadComponent: () => import('./features/decisions/decisions').then((m) => m.Decisions),
  },
  {
    path: 'schedule',
    canActivate: [signedIn],
    loadComponent: () => import('./features/schedule/my-schedule').then((m) => m.MySchedule),
  },
  {
    path: 'people/:personId/schedule',
    canActivate: [signedIn, requirePermission('schedule.edit', 'schedule.publish')],
    loadComponent: () => import('./features/schedule/my-schedule').then((m) => m.MySchedule),
  },
  {
    path: 'absences',
    canActivate: [signedIn],
    loadComponent: () => import('./features/absences/my-absences').then((m) => m.MyAbsences),
  },
  {
    path: 'people/:personId/absences',
    canActivate: [signedIn, requirePermission('absence.approve', 'absence.enter')],
    loadComponent: () => import('./features/absences/my-absences').then((m) => m.MyAbsences),
  },
  {
    path: 'reports',
    canActivate: [signedIn, requirePermission('report.run', 'export.run')],
    loadComponent: () => import('./features/reports/reports').then((m) => m.Reports),
  },
  {
    path: 'closings',
    canActivate: [signedIn, requirePermission('period.close')],
    loadComponent: () => import('./features/periods/periods').then((m) => m.Periods),
  },
  {
    path: 'departments',
    canActivate: [signedIn, requirePermission('department.manage', 'policy.configure')],
    loadComponent: () => import('./features/organization/organization').then((m) => m.Organization),
  },
  {
    path: 'badges',
    canActivate: [signedIn, requirePermission('badge.manage', 'device.manage')],
    loadComponent: () => import('./features/badges/badges').then((m) => m.Badges),
  },
  {
    path: 'holidays',
    canActivate: [signedIn, requirePermission('holidays.configure')],
    loadComponent: () => import('./features/holidays/holidays').then((m) => m.Holidays),
  },
  {
    path: 'roles',
    canActivate: [signedIn, requirePermission('role.manage', 'role_assignment.manage')],
    loadComponent: () => import('./features/roles/roles').then((m) => m.Roles),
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
