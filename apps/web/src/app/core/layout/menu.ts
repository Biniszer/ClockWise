export type Section = 'employee' | 'manager' | 'hr';

export interface MenuItem {
  screen: number;
  path: string;
  label: string;
  section: Section;
  permissions: readonly string[];
  ready: boolean;
}

export const menu: readonly MenuItem[] = [
  { screen: 2, path: '/', label: $localize`:@@menu.myDay:My day`, section: 'employee', permissions: [], ready: true },
  {
    screen: 3,
    path: '/period',
    label: $localize`:@@menu.myPeriod:My period`,
    section: 'employee',
    permissions: [],
    ready: true,
  },
  {
    screen: 4,
    path: '/requests',
    label: $localize`:@@menu.myRequests:My correction requests`,
    section: 'employee',
    permissions: [],
    ready: true,
  },
  {
    screen: 5,
    path: '/schedule',
    label: $localize`:@@menu.mySchedule:My schedule`,
    section: 'employee',
    permissions: [],
    ready: true,
  },
  {
    screen: 6,
    path: '/absences',
    label: $localize`:@@menu.myAbsences:My absences`,
    section: 'employee',
    permissions: [],
    ready: true,
  },
  {
    screen: 22,
    path: '/access',
    label: $localize`:@@menu.access:Sensitive operations`,
    section: 'employee',
    permissions: [],
    ready: true,
  },
  {
    screen: 7,
    path: '/department',
    label: $localize`:@@menu.department:Department`,
    section: 'manager',
    permissions: ['measures.read'],
    ready: true,
  },
  {
    screen: 9,
    path: '/decisions',
    label: $localize`:@@menu.inbox:Requests to decide`,
    section: 'manager',
    permissions: ['correction_request.approve', 'absence.approve', 'schedule.publish'],
    ready: true,
  },
  {
    screen: 10,
    path: '/department-schedule',
    label: $localize`:@@menu.schedules:Department schedules`,
    section: 'manager',
    permissions: ['schedule.edit', 'schedule.publish'],
    ready: true,
  },
  {
    screen: 11,
    path: '/settlement',
    label: $localize`:@@menu.settlement:Settlement approval`,
    section: 'manager',
    permissions: ['settlement.approve', 'period.close'],
    ready: true,
  },
  {
    screen: 12,
    path: '/people',
    label: $localize`:@@menu.people:People and employments`,
    section: 'hr',
    permissions: ['person.manage', 'employment.manage', 'person.read'],
    ready: true,
  },
  {
    screen: 13,
    path: '/departments',
    label: $localize`:@@menu.departments:Departments and policies`,
    section: 'hr',
    permissions: ['department.manage', 'policy.configure'],
    ready: true,
  },
  {
    screen: 14,
    path: '/roles',
    label: $localize`:@@menu.roles:Roles and grants`,
    section: 'hr',
    permissions: ['role.manage', 'role_assignment.manage'],
    ready: true,
  },
  {
    screen: 15,
    path: '/badges',
    label: $localize`:@@menu.badges:Badges and devices`,
    section: 'hr',
    permissions: ['badge.manage', 'device.manage'],
    ready: true,
  },
  {
    screen: 16,
    path: '/holidays',
    label: $localize`:@@menu.holidays:Holidays`,
    section: 'hr',
    permissions: ['holidays.configure'],
    ready: true,
  },
  {
    screen: 17,
    path: '/closings',
    label: $localize`:@@menu.closings:Periods and closings`,
    section: 'hr',
    permissions: ['period.close'],
    ready: true,
  },
  {
    screen: 18,
    path: '/reports',
    label: $localize`:@@menu.reports:Reports`,
    section: 'hr',
    permissions: ['report.run', 'export.run'],
    ready: true,
  },
];

export const sectionLabels: Record<Section, string> = {
  employee: $localize`:@@menu.section.employee:Me`,
  manager: $localize`:@@menu.section.manager:Manager`,
  hr: $localize`:@@menu.section.hr:HR`,
};

export function visibleMenu(granted: readonly string[]): { section: Section; items: MenuItem[] }[] {
  const items = menu.filter(
    (i) => i.ready && (i.permissions.length === 0 || i.permissions.some((p) => granted.includes(p))),
  );
  return (['employee', 'manager', 'hr'] as const)
    .map((section) => ({ section, items: items.filter((i) => i.section === section) }))
    .filter((s) => s.items.length > 0);
}
