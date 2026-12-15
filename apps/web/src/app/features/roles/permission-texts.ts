export const permissionTexts: Record<string, () => string> = {
  'attendance_event.correct': () =>
    $localize`:@@permission.attendance_event.correct:Correct time records within scope.`,
  'attendance_event.correct_own': () => $localize`:@@permission.attendance_event.correct_own:Correct own time records.`,
  'correction_request.approve': () =>
    $localize`:@@permission.correction_request.approve:Approve and reject correction requests.`,
  'settlement.approve': () =>
    $localize`:@@permission.settlement.approve:Approve settlements within scope, never one's own; without blockers and without an HR requirement the period is closed.`,
  'period.close': () =>
    $localize`:@@permission.period.close:Close a period, also without manager approval; request HR verification.`,
  'period.reopen': () => $localize`:@@permission.period.reopen:Reopen a closed period and carry over the difference.`,
  'policy.configure': () => $localize`:@@permission.policy.configure:Manage policies and their versions.`,
  'policy.edit_past': () =>
    $localize`:@@permission.policy.edit_past:Add policy versions and assignments dated in the past, after seeing the affected employments and closed periods.`,
  'time_bank.assign': () => $localize`:@@permission.time_bank.assign:Switch overtime between time bank and payout.`,
  'off_plan.approve': () =>
    $localize`:@@permission.off_plan.approve:Approve time outside the plan as overtime or make-up.`,
  'measures.read': () => $localize`:@@permission.measures.read:Read calculated measures of persons within scope.`,
  'schedule.edit': () => $localize`:@@permission.schedule.edit:Edit schedule drafts within scope.`,
  'schedule.publish': () => $localize`:@@permission.schedule.publish:Publish schedules.`,
  'schedule.edit_past': () =>
    $localize`:@@permission.schedule.edit_past:Change the plan of a day that has already passed.`,
  'schedule.template.manage': () => $localize`:@@permission.schedule.template.manage:Manage schedule templates.`,
  'holidays.configure': () => $localize`:@@permission.holidays.configure:Manage the holiday calendar.`,
  'holiday.edit_past': () =>
    $localize`:@@permission.holiday.edit_past:Change a day of the holiday calendar that has already passed.`,
  'person.manage': () => $localize`:@@permission.person.manage:Create and edit persons within scope.`,
  'employment.manage': () =>
    $localize`:@@permission.employment.manage:Create employments and change their dates and timelines within scope.`,
  'department.manage': () =>
    $localize`:@@permission.department.manage:Create departments and change the department tree.`,
  'role.manage': () => $localize`:@@permission.role.manage:Create, edit and delete roles.`,
  'role_assignment.manage': () =>
    $localize`:@@permission.role_assignment.manage:Grant, change and revoke role assignments.`,
  'person.read': () => $localize`:@@permission.person.read:Read persons and employments within scope.`,
  'badge.manage': () => $localize`:@@permission.badge.manage:Issue and revoke badges of persons within scope.`,
  'device.manage': () => $localize`:@@permission.device.manage:Register, pair, retire and block devices.`,
  'person.delete': () => $localize`:@@permission.person.delete:Delete persons after the retention period.`,
  'absence.approve': () => $localize`:@@permission.absence.approve:Approve and reject absence requests.`,
  'absence.enter': () => $localize`:@@permission.absence.enter:Enter an absence directly as approved.`,
  'absence.type.configure': () => $localize`:@@permission.absence.type.configure:Manage absence types.`,
  'leave_entitlement.manage': () => $localize`:@@permission.leave_entitlement.manage:Manage leave entitlements.`,
  'report.run': () =>
    $localize`:@@permission.report.run:Run reports within scope; also opens the multi_device anomaly report in attendance (D-069).`,
  'report.template.manage': () => $localize`:@@permission.report.template.manage:Manage report templates.`,
  'export.run': () => $localize`:@@permission.export.run:Run payroll exports and corrective exports.`,
  'export.template.manage': () => $localize`:@@permission.export.template.manage:Manage export templates.`,
};

export function permissionText(name: string): string {
  return permissionTexts[name]?.() ?? name;
}
