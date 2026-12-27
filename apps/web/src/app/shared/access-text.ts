import { AccessOperation, AccessRequest, AccessRequestStatus } from '../../api/organization';

const operations: Record<AccessOperation, () => string> = {
  account_request: () => $localize`:@@access.op.accountRequest:Create an account`,
  accounts_request: () => $localize`:@@access.op.accountsRequest:Create accounts for many people`,
  account_unblock: () => $localize`:@@access.op.accountUnblock:Unblock an account`,
  account_block: () => $localize`:@@access.op.accountBlock:Block the account of an administrator`,
  account_email: () => $localize`:@@access.op.accountEmail:Change the address for notifications`,
  activation_code: () => $localize`:@@access.op.activationCode:Issue an activation code`,
  login_reset: () => $localize`:@@access.op.loginReset:Reset the login`,
  assignment_create: () => $localize`:@@access.op.assignmentCreate:Grant a role`,
  assignment_scope: () => $localize`:@@access.op.assignmentScope:Change the scope of a role`,
  assignment_delete: () => $localize`:@@access.op.assignmentDelete:Remove an administrator role`,
  role_update: () => $localize`:@@access.op.roleUpdate:Change the permissions of a role`,
  pairing_code: () => $localize`:@@access.op.pairingCode:Issue a pairing code for a device`,
};

const statuses: Record<AccessRequestStatus, () => string> = {
  awaiting_confirmation: () => $localize`:@@access.status.awaitingConfirmation:not confirmed`,
  awaiting_approval: () => $localize`:@@access.status.awaitingApproval:waiting for a second administrator`,
  done: () => $localize`:@@access.status.done:done`,
  failed: () => $localize`:@@access.status.failed:failed`,
  rejected: () => $localize`:@@access.status.rejected:rejected`,
  withdrawn: () => $localize`:@@access.status.withdrawn:withdrawn`,
  expired: () => $localize`:@@access.status.expired:expired`,
};

export const operationText = (operation: AccessOperation): string => operations[operation]?.() ?? operation;
export const statusText = (status: AccessRequestStatus): string => statuses[status]?.() ?? status;

interface State {
  roleId?: string;
  scope?: { kind: string; departments?: { departmentId: string; includeSubtree: boolean }[] };
  name?: string;
  login?: string;
  email?: string | null;
  count?: number;
  permissions?: string[];
}

export function details(
  r: AccessRequest,
  roleName: (id: string) => string,
  departmentName: (id: string) => string,
): string[] {
  const [before, after] = [(r.before ?? {}) as State, (r.after ?? {}) as State];
  const scope = (s: State['scope']) =>
    s?.kind === 'organization'
      ? $localize`:@@roles.scope.organization:organization`
      : s?.kind === 'departments'
        ? (s.departments ?? []).map((d) => departmentName(d.departmentId) + (d.includeSubtree ? ' +' : '')).join(', ')
        : $localize`:@@roles.scope.self:own data`;
  const out: string[] = [];
  const role = after.roleId ?? before.roleId;
  if (role) {
    const scopes = [before.scope, after.scope].filter((s) => !!s).map(scope);
    out.push(`${roleName(role)}: ${scopes.join(' → ')}`);
  }
  const name = after.name ?? before.name;
  if (name) {
    out.push(name);
  }
  const login = after.login ?? before.login;
  if (login) {
    out.push(login);
  }
  if ((before.email ?? null) !== (after.email ?? null)) {
    out.push(`${before.email ?? '—'} → ${after.email ?? '—'}`);
  }
  if (after.count !== undefined) {
    out.push($localize`:@@access.count:people: ${after.count}:count:`);
  }
  if (before.permissions && after.permissions) {
    const [old, next] = [before.permissions, after.permissions];
    out.push(...next.filter((p) => !old.includes(p)).map((p) => `+ ${p}`));
    out.push(...old.filter((p) => !next.includes(p)).map((p) => `− ${p}`));
  }
  return out;
}
