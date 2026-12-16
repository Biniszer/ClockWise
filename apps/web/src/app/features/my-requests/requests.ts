import { Issue, Op } from '../../../api/worktime';

export const kindTexts: Record<string, () => string> = {
  in: () => $localize`:@@kind.in:entry`,
  out: () => $localize`:@@kind.out:exit`,
  private_out: () => $localize`:@@kind.privateOut:private exit`,
  private_return: () => $localize`:@@kind.privateReturn:return from a private exit`,
  business_out: () => $localize`:@@kind.businessOut:business exit`,
  business_return: () => $localize`:@@kind.businessReturn:return from a business exit`,
  break_start: () => $localize`:@@kind.breakStart:break start`,
  break_end: () => $localize`:@@kind.breakEnd:break end`,
};

export const KINDS = Object.keys(kindTexts);

export function kindText(kind: string): string {
  return kindTexts[kind]?.() ?? kind;
}

export function clock(at: string, zone?: string): string {
  return new Date(at).toLocaleString('pl-PL', {
    timeZone: zone,
    hour: '2-digit',
    minute: '2-digit',
    day: '2-digit',
    month: '2-digit',
  });
}

export function describe(op: Op, zone?: string): string {
  switch (op.kind) {
    case 'add_attendance_event':
      return $localize`:@@op.add:Add ${kindText(op.attendanceEvent.kind)}:kind: at ${clock(op.attendanceEvent.at, zone)}:at:`;
    case 'cancel_attendance_event':
      return $localize`:@@op.cancel:Remove a punch`;
    case 'replace_attendance_event':
      return $localize`:@@op.replace:Change a punch to ${kindText(op.add.kind)}:kind: at ${clock(op.add.at, zone)}:at:`;
    case 'accept_suggestion':
      return $localize`:@@op.accept:Accept the proposed ${kindText(op.missing)}:kind:`;
    case 'confirm_attendance_event':
      return $localize`:@@op.confirm:Confirm a punch`;
    case 'assign_segment':
      return $localize`:@@op.assign:Assign a work period to an employment`;
    case 'approve_off_plan':
      return $localize`:@@op.offPlan:Approve time outside the plan ${clock(op.start, zone)}:start: – ${clock(op.end, zone)}:end:`;
    case 'set_overtime_destination':
      return op.destination === 'bank'
        ? $localize`:@@op.toBank:Overtime of ${op.date}:date: to the time bank`
        : $localize`:@@op.toPayout:Overtime of ${op.date}:date: paid out`;
    case 'accept_dst_warning':
      return $localize`:@@op.dst:Accept the clock change on the working day`;
    default:
      return $localize`:@@op.other:Other correction`;
  }
}

export function opForIssue(issue: Issue): Op | null {
  const code: string = issue.code;
  if (issue.suggestion?.key) {
    return {
      kind: 'accept_suggestion',
      anchor: issue.suggestion.key.anchor,
      missing: issue.suggestion.key.missing,
    } as Op;
  }
  if (code === 'uncertain_attendance_event' && issue.attendanceEvent) {
    return { kind: 'confirm_attendance_event', attendanceEvent: issue.attendanceEvent } as Op;
  }
  if ((code === 'extra_in' || code === 'extra_out') && issue.attendanceEvent) {
    return { kind: 'cancel_attendance_event', attendanceEvent: issue.attendanceEvent } as Op;
  }
  if (code === 'dst_working_day' && issue.workingDayStart && issue.employmentId) {
    return {
      kind: 'accept_dst_warning',
      employmentId: issue.employmentId,
      workingDayStart: issue.workingDayStart,
    } as Op;
  }
  return null;
}

export function atOn(day: string, time: string, zone: string): string {
  const [hours, minutes] = time.split(':').map(Number);
  const guess = new Date(`${day}T${time}:00Z`);
  const shown = new Date(guess.toLocaleString('en-US', { timeZone: zone }));
  const offset = shown.getTime() - new Date(guess.toLocaleString('en-US', { timeZone: 'UTC' })).getTime();
  const at = new Date(
    Date.UTC(Number(day.slice(0, 4)), Number(day.slice(5, 7)) - 1, Number(day.slice(8, 10)), hours, minutes) - offset,
  );
  return at.toISOString();
}
