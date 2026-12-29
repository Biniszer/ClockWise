-- name: InsertPerson :exec
INSERT INTO persons (id, first_name, last_name, email, employee_number, version)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: GetPerson :one
SELECT * FROM person_accounts WHERE id = $1;

-- name: LockPerson :one
SELECT id FROM persons WHERE id = $1 FOR UPDATE;

-- name: LockPersonByEmployeeNumber :one
SELECT id FROM persons WHERE employee_number = $1 FOR UPDATE;

-- name: UpdatePerson :exec
UPDATE persons SET first_name = $2, last_name = $3, email = $4, employee_number = $5, version = $6
WHERE id = $1;

-- name: ListPersons :many
SELECT * FROM person_accounts p
WHERE (sqlc.arg(visible_all)::bool
       OR p.id = sqlc.arg(actor)::uuid
       OR (sqlc.arg(include_unemployed)::bool AND NOT EXISTS (SELECT 1 FROM employments e WHERE e.person_id = p.id))
       OR EXISTS (
           SELECT 1 FROM employments e
           WHERE e.person_id = p.id
             AND e.start_date <= sqlc.arg(today)::date
             AND (e.end_date IS NULL OR e.end_date >= sqlc.arg(today)::date)
             AND (SELECT (d->>'value')::uuid FROM jsonb_array_elements(e.axes->'department') d
                  WHERE (d->>'from')::date <= sqlc.arg(today)::date
                  ORDER BY (d->>'from')::date DESC LIMIT 1) = ANY (sqlc.arg(departments)::uuid[])))
  AND (sqlc.narg(prefix)::text IS NULL
       OR lower(last_name) LIKE sqlc.narg(prefix)::text
       OR employee_number = sqlc.narg(exact)::text)
  AND (sqlc.narg(ids)::uuid[] IS NULL OR p.id = ANY (sqlc.narg(ids)::uuid[]))
  AND (lower(last_name), id) > (sqlc.arg(after_name)::text, sqlc.arg(after_id)::uuid)
ORDER BY lower(last_name), id
LIMIT sqlc.arg(max_rows);

-- name: InsertEmployment :exec
INSERT INTO employments (id, person_id, start_date, end_date, axes, version)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: GetEmployment :one
SELECT * FROM employments WHERE id = $1;

-- name: LockEmployment :one
SELECT * FROM employments WHERE id = $1 FOR UPDATE;

-- name: UpdateEmployment :exec
UPDATE employments SET start_date = $2, end_date = $3, axes = $4, version = $5 WHERE id = $1;

-- name: EmploymentsOfPerson :many
SELECT * FROM employments WHERE person_id = $1 ORDER BY id;

-- name: ListEmploymentsOfPerson :many
SELECT * FROM employments
WHERE person_id = $1 AND id > sqlc.arg(after_id)::uuid
ORDER BY id
LIMIT sqlc.arg(max_rows);

-- name: ListEmploymentsInDepartment :many
SELECT * FROM employments e
WHERE e.start_date <= sqlc.arg(on_date)::date
  AND (e.end_date IS NULL OR e.end_date >= sqlc.arg(on_date)::date)
  AND (SELECT d->>'value' FROM jsonb_array_elements(e.axes->'department') d
       WHERE (d->>'from')::date <= sqlc.arg(on_date)::date
       ORDER BY (d->>'from')::date DESC LIMIT 1) = sqlc.arg(department_id)::text
  AND e.id > sqlc.arg(after_id)::uuid
ORDER BY e.id
LIMIT sqlc.arg(max_rows);

-- name: ListAllEmployments :many
SELECT * FROM employments
WHERE (changed_at, id) > (sqlc.arg(after_changed_at)::timestamptz, sqlc.arg(after_id)::uuid)
ORDER BY changed_at, id
LIMIT sqlc.arg(max_rows);

-- name: LockDepartmentTree :exec
SELECT pg_advisory_xact_lock(3246541857212547073);

-- name: InsertDepartment :exec
INSERT INTO departments (id, name, start_date, axes, version) VALUES ($1, $2, $3, $4, $5);

-- name: GetDepartment :one
SELECT * FROM departments WHERE id = $1;

-- name: UpdateDepartment :exec
UPDATE departments SET name = $2, axes = $3, version = $4 WHERE id = $1;

-- name: ListDepartments :many
SELECT * FROM departments ORDER BY start_date, id;

-- name: InsertRole :exec
INSERT INTO roles (id, name, permissions, version) VALUES ($1, $2, $3, $4);

-- name: GetRole :one
SELECT * FROM roles WHERE id = $1;

-- name: LockRole :one
SELECT * FROM roles WHERE id = $1 FOR UPDATE;

-- name: UpdateRole :exec
UPDATE roles SET name = $2, permissions = $3, version = $4 WHERE id = $1;

-- name: DeleteRole :exec
DELETE FROM roles WHERE id = $1;

-- name: RoleInUse :one
SELECT EXISTS (SELECT 1 FROM role_assignments WHERE role_id = $1);

-- name: ListRoles :many
SELECT * FROM roles
WHERE (changed_at, id) > (sqlc.arg(after_changed_at)::timestamptz, sqlc.arg(after_id)::uuid)
ORDER BY changed_at, id
LIMIT sqlc.arg(max_rows);

-- name: InsertRoleAssignment :exec
INSERT INTO role_assignments (id, employment_id, person_id, role_id, scope, version) VALUES ($1, $2, $3, $4, $5, $6);

-- name: GetRoleAssignment :one
SELECT * FROM role_assignments WHERE id = $1;

-- name: LockRoleAssignment :one
SELECT * FROM role_assignments WHERE id = $1 FOR UPDATE;

-- name: UpdateRoleAssignment :exec
UPDATE role_assignments SET scope = $2, version = $3 WHERE id = $1;

-- name: DeleteRoleAssignment :exec
DELETE FROM role_assignments WHERE id = $1;

-- name: RoleAssignmentIDsOfEmployment :many
SELECT id FROM role_assignments WHERE employment_id = $1 ORDER BY id;

-- name: ListRoleAssignments :many
SELECT * FROM role_assignments
WHERE (sqlc.narg(employment_id)::uuid IS NULL OR employment_id = sqlc.narg(employment_id)::uuid)
  AND (sqlc.narg(role_id)::uuid IS NULL OR role_id = sqlc.narg(role_id)::uuid)
  AND id > sqlc.arg(after_id)::uuid
ORDER BY id
LIMIT sqlc.arg(max_rows);

-- name: InsertHolidays :execrows
INSERT INTO holidays (year, days, version) VALUES ($1, $2, $3) ON CONFLICT (year) DO NOTHING;

-- name: LockHolidays :one
SELECT * FROM holidays WHERE year = $1 FOR UPDATE;

-- name: UpdateHolidays :exec
UPDATE holidays SET days = $2, version = $3 WHERE year = $1;

-- name: SetAccountState :exec
UPDATE accounts SET state = $2, error = $3, login = $4 WHERE person_id = $1;

-- name: EnsureAccount :exec
INSERT INTO accounts (person_id) SELECT id FROM persons WHERE id = $1 ON CONFLICT DO NOTHING;

-- name: LockAccount :one
SELECT person_id FROM accounts WHERE person_id = $1 FOR UPDATE;

-- name: LoginTaken :one
SELECT EXISTS (SELECT 1 FROM accounts WHERE login = sqlc.arg(login)::text AND person_id <> sqlc.arg(person_id)::uuid);

-- name: PersonBySubject :one
SELECT i.person_id, a.state = 'blocked' AS blocked
FROM identities i JOIN accounts a ON a.person_id = i.person_id
WHERE i.subject = $1 AND NOT EXISTS (SELECT 1 FROM person_deletions d WHERE d.person_id = i.person_id);

-- name: InsertIdentity :exec
INSERT INTO identities (subject, person_id) VALUES ($1, $2);

-- name: SubjectsOfPerson :many
SELECT subject FROM identities WHERE person_id = $1 ORDER BY subject;

-- name: BumpIdentitiesVersion :one
UPDATE accounts SET identities_version = identities_version + 1 WHERE person_id = $1 RETURNING identities_version;

-- name: InsertIdpJob :exec
INSERT INTO idp_jobs (id, person_id) VALUES ($1, sqlc.arg(person_id)::uuid);

-- name: HasIdpJob :one
SELECT EXISTS (SELECT 1 FROM idp_jobs WHERE person_id = sqlc.arg(person_id)::uuid AND kind = 'create_account');

-- name: InsertSyncBlockJob :exec
INSERT INTO idp_jobs (id, person_id, kind) VALUES ($1, sqlc.arg(person_id)::uuid, 'sync_block');

-- name: HasSyncBlockJob :one
SELECT EXISTS (SELECT 1 FROM idp_jobs WHERE person_id = sqlc.arg(person_id)::uuid AND kind = 'sync_block');

-- name: InvitedSubjects :many
SELECT i.person_id, i.subject FROM identities i JOIN accounts a ON a.person_id = i.person_id
WHERE a.state = 'invited' ORDER BY i.person_id, i.subject;

-- name: ClaimIdpJob :one
SELECT * FROM idp_jobs WHERE next_attempt_at <= now()
ORDER BY next_attempt_at
LIMIT 1
FOR UPDATE SKIP LOCKED;

-- name: RetryIdpJob :exec
UPDATE idp_jobs SET attempts = attempts + 1, next_attempt_at = $2, last_error = $3 WHERE id = $1;

-- name: DeleteIdpJob :exec
DELETE FROM idp_jobs WHERE id = $1;

-- name: AdministratorExists :one
SELECT EXISTS (
    SELECT 1 FROM role_assignments a JOIN roles r ON r.id = a.role_id
    WHERE 'role_assignment.manage' = ANY (r.permissions)
);

-- name: GrantsOfPerson :many
SELECT a.employment_id, a.role_id, a.scope, r.permissions
FROM role_assignments a
JOIN roles r ON r.id = a.role_id
JOIN employments e ON e.id = a.employment_id AND e.person_id = a.person_id
WHERE a.person_id = $1;

-- name: DuePersons :many
SELECT * FROM person_accounts p
WHERE NOT EXISTS (
        SELECT 1 FROM employments e
        WHERE e.person_id = p.id AND (e.end_date IS NULL OR e.end_date >= sqlc.arg(cutoff)::date))
  AND (EXISTS (SELECT 1 FROM employments e WHERE e.person_id = p.id) OR p.created_at < sqlc.arg(cutoff)::date)
  AND p.id > sqlc.arg(after_id)::uuid
ORDER BY p.id
LIMIT sqlc.arg(max_rows);

-- name: AssignmentIDsOfPerson :many
SELECT id FROM role_assignments WHERE person_id = $1 ORDER BY id;

-- name: EmploymentIDsOfPerson :many
SELECT id FROM employments WHERE person_id = $1 ORDER BY id;

-- name: DeleteAssignmentsOfPerson :exec
DELETE FROM role_assignments WHERE person_id = $1;

-- name: DeleteEmploymentsOfPerson :exec
DELETE FROM employments WHERE person_id = $1;

-- name: DeleteIdentitiesOfPerson :exec
DELETE FROM identities WHERE person_id = $1;

-- name: DeleteIdpJobsOfPerson :exec
DELETE FROM idp_jobs WHERE person_id = sqlc.arg(person_id)::uuid AND kind <> 'delete_account';

-- name: DeleteAccountOfPerson :exec
DELETE FROM accounts WHERE person_id = $1;

-- name: DeletePerson :exec
DELETE FROM persons WHERE id = $1;

-- name: InsertPersonDeletion :exec
INSERT INTO person_deletions (person_id) VALUES ($1);

-- name: DeletionsWithAccess :many
SELECT person_id FROM person_deletions d
WHERE EXISTS (SELECT 1 FROM accounts a WHERE a.person_id = d.person_id)
   OR EXISTS (SELECT 1 FROM role_assignments a WHERE a.person_id = d.person_id)
   OR EXISTS (SELECT 1 FROM assignment_audit a WHERE a.subject_person_id = d.person_id)
ORDER BY person_id;

-- name: DeletionsWithoutAccess :many
SELECT person_id FROM person_deletions d
WHERE NOT EXISTS (SELECT 1 FROM accounts a WHERE a.person_id = d.person_id)
  AND NOT EXISTS (SELECT 1 FROM role_assignments a WHERE a.person_id = d.person_id)
  AND NOT EXISTS (SELECT 1 FROM assignment_audit a WHERE a.subject_person_id = d.person_id)
ORDER BY person_id;

-- name: InsertDeleteAccountJob :exec
INSERT INTO idp_jobs (id, person_id, kind, subject) VALUES ($1, sqlc.arg(person_id)::uuid, 'delete_account', $2);

-- name: GetBadgeKey :one
SELECT * FROM badge_keys WHERE id = $1;

-- name: LockBadgeKey :one
SELECT * FROM badge_keys WHERE id = $1 FOR UPDATE;

-- name: LockActiveBadgeKey :one
SELECT * FROM badge_keys WHERE status = 'active' FOR UPDATE;

-- name: ActiveBadgeKeyID :one
SELECT id FROM badge_keys WHERE status = 'active';

-- name: InsertBadgeKey :exec
INSERT INTO badge_keys (id, public_key, status, version) VALUES ($1, $2, $3, $4);

-- name: UpdateBadgeKey :exec
UPDATE badge_keys SET status = $2, version = $3 WHERE id = $1;

-- name: BadgeKeyStatuses :many
SELECT id, status FROM badge_keys;

-- name: InsertBadge :exec
INSERT INTO badges (id, person_id, carrier, key_id, issued_at, version) VALUES ($1, $2, $3, $4, $5, $6);

-- name: GetBadge :one
SELECT * FROM badges WHERE id = $1;

-- name: LockBadge :one
SELECT * FROM badges WHERE id = $1 FOR UPDATE;

-- name: LockActiveBadge :one
SELECT * FROM badges WHERE person_id = $1 AND carrier = $2 AND revoked_from IS NULL FOR UPDATE;

-- name: GetActiveBadge :one
SELECT * FROM badges WHERE person_id = $1 AND carrier = $2 AND revoked_from IS NULL;

-- name: RevokeBadge :exec
UPDATE badges SET revoked_from = $2, version = $3 WHERE id = $1;

-- name: BadgesOfPerson :many
SELECT * FROM badges WHERE person_id = $1 ORDER BY id;

-- name: BadgeIDsOfPerson :many
SELECT id FROM badges WHERE person_id = $1;

-- name: DeleteBadgesOfPerson :exec
DELETE FROM badges WHERE person_id = $1;

-- name: InsertDevice :exec
INSERT INTO devices (id, name, status, retiring_until, version) VALUES ($1, $2, $3, $4, $5);

-- name: GetDevice :one
SELECT * FROM devices WHERE id = $1;

-- name: LockDevice :one
SELECT * FROM devices WHERE id = $1 FOR UPDATE;

-- name: UpdateDevice :exec
UPDATE devices SET name = $2, status = $3, retiring_from = $4, retiring_until = $5, version = $6 WHERE id = $1;

-- name: ListDevices :many
SELECT * FROM devices
WHERE (changed_at, id) > (sqlc.arg(after_changed_at)::timestamptz, sqlc.arg(after_id)::uuid)
ORDER BY changed_at, id
LIMIT sqlc.arg(max_rows);

-- name: LockExpiredDevices :many
SELECT * FROM devices WHERE status = 'retiring' AND retiring_until <= $1 ORDER BY id FOR UPDATE SKIP LOCKED;

-- name: UpsertPairingCode :exec
INSERT INTO pairing_codes (code_hash, device_id, expires_at) VALUES ($1, $2, $3)
ON CONFLICT (device_id) DO UPDATE SET code_hash = EXCLUDED.code_hash, expires_at = EXCLUDED.expires_at;

-- name: LockPairingCode :one
SELECT * FROM pairing_codes WHERE code_hash = $1 FOR UPDATE;

-- name: DeletePairingCode :exec
DELETE FROM pairing_codes WHERE device_id = $1;

-- name: SetDeviceAccount :exec
UPDATE devices SET status = $2, subject = $3, idp_key_id = $4, version = $5 WHERE id = $1;

-- name: InsertDeactivateDeviceJob :exec
INSERT INTO idp_jobs (id, kind, subject) VALUES ($1, 'deactivate_device', $2);

-- name: PersonsAfter :many
SELECT * FROM persons
WHERE (changed_at, id) > (sqlc.arg(after_changed_at)::timestamptz, sqlc.arg(after_id)::uuid)
ORDER BY changed_at, id
LIMIT sqlc.arg(max_rows);

-- name: EmploymentsAfter :many
SELECT * FROM employments
WHERE (changed_at, id) > (sqlc.arg(after_changed_at)::timestamptz, sqlc.arg(after_id)::uuid)
ORDER BY changed_at, id
LIMIT sqlc.arg(max_rows);

-- name: DepartmentsAfter :many
SELECT * FROM departments
WHERE (changed_at, id) > (sqlc.arg(after_changed_at)::timestamptz, sqlc.arg(after_id)::uuid)
ORDER BY changed_at, id
LIMIT sqlc.arg(max_rows);

-- name: RolesAfter :many
SELECT * FROM roles
WHERE (changed_at, id) > (sqlc.arg(after_changed_at)::timestamptz, sqlc.arg(after_id)::uuid)
ORDER BY changed_at, id
LIMIT sqlc.arg(max_rows);

-- name: RoleAssignmentsAfter :many
SELECT * FROM role_assignments
WHERE (changed_at, id) > (sqlc.arg(after_changed_at)::timestamptz, sqlc.arg(after_id)::uuid)
ORDER BY changed_at, id
LIMIT sqlc.arg(max_rows);

-- name: BadgesAfter :many
SELECT * FROM badges
WHERE (changed_at, id) > (sqlc.arg(after_changed_at)::timestamptz, sqlc.arg(after_id)::uuid)
ORDER BY changed_at, id
LIMIT sqlc.arg(max_rows);

-- name: BadgeKeysAfter :many
SELECT * FROM badge_keys
WHERE (changed_at, id) > (sqlc.arg(after_changed_at)::timestamptz, sqlc.arg(after_id)::uuid)
ORDER BY changed_at, id
LIMIT sqlc.arg(max_rows);

-- name: DevicesAfter :many
SELECT * FROM devices
WHERE (changed_at, id) > (sqlc.arg(after_changed_at)::timestamptz, sqlc.arg(after_id)::uuid)
ORDER BY changed_at, id
LIMIT sqlc.arg(max_rows);

-- name: HolidaysAfter :many
SELECT * FROM holidays
WHERE (changed_at, year) > (sqlc.arg(after_changed_at)::timestamptz, sqlc.arg(after_year)::int)
ORDER BY changed_at, year
LIMIT sqlc.arg(max_rows);

-- name: IdentitiesAfter :many
SELECT a.person_id, a.changed_at, a.identities_version, a.state = 'blocked' AS blocked, array_agg(i.subject ORDER BY i.subject)::text[] AS subjects
FROM accounts a JOIN identities i ON i.person_id = a.person_id
WHERE (a.changed_at, a.person_id) > (sqlc.arg(after_changed_at)::timestamptz, sqlc.arg(after_id)::uuid)
GROUP BY a.person_id
ORDER BY a.changed_at, a.person_id
LIMIT sqlc.arg(max_rows);

-- name: AllGrants :many
SELECT a.id, a.employment_id, a.role_id, a.scope, r.permissions, e.person_id, e.start_date, e.end_date
FROM role_assignments a
JOIN roles r ON r.id = a.role_id
JOIN employments e ON e.id = a.employment_id AND e.person_id = a.person_id
ORDER BY a.id;

-- name: InsertAudit :exec
INSERT INTO assignment_audit (id, actor_person_id, approver_person_id, kind, target_id, subject_person_id, before, after)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8);

-- name: ListAudit :many
SELECT * FROM assignment_audit
WHERE (sqlc.narg(person_id)::uuid IS NULL OR subject_person_id = sqlc.narg(person_id)::uuid)
  AND (sqlc.arg(before_id)::uuid = '00000000-0000-0000-0000-000000000000' OR id < sqlc.arg(before_id)::uuid)
ORDER BY id DESC
LIMIT sqlc.arg(max_rows);

-- name: DeleteAuditAboutPerson :exec
DELETE FROM assignment_audit WHERE subject_person_id = sqlc.arg(person_id)::uuid;

-- name: BadgeKeyOverview :many
SELECT k.id, k.status,
    count(b.id) FILTER (WHERE b.revoked_from IS NULL OR b.revoked_from > now())::bigint AS valid_badges
FROM badge_keys k LEFT JOIN badges b ON b.key_id = k.id
GROUP BY k.id, k.status
ORDER BY k.status, k.id;

-- name: HasDeleteAccountJob :one
SELECT EXISTS (SELECT 1 FROM idp_jobs WHERE person_id = sqlc.arg(person_id)::uuid AND kind = 'delete_account');

-- name: PostponeIdpJob :exec
UPDATE idp_jobs SET next_attempt_at = $2 WHERE id = $1;

-- name: CountActiveAdministrators :one
SELECT count(DISTINCT a.person_id)
FROM role_assignments a
JOIN roles r ON r.id = a.role_id
JOIN accounts c ON c.person_id = a.person_id
WHERE r.permissions && sqlc.arg(permissions)::text[] AND a.scope ->> 'kind' = 'organization' AND c.state = 'active';

-- name: HoldsOrganizationWide :one
SELECT EXISTS (
    SELECT 1 FROM role_assignments a JOIN roles r ON r.id = a.role_id
    WHERE a.person_id = sqlc.arg(person_id) AND a.scope ->> 'kind' = 'organization' AND r.permissions && sqlc.arg(permissions)::text[]
);

-- name: InsertAccessRequest :exec
INSERT INTO access_requests (id, operation, actor_person_id, subject_person_id, subject_excluded, target_id, before, after, method, path, if_match, body, created_at, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14);

-- name: GetAccessRequest :one
SELECT * FROM access_requests WHERE id = $1;

-- name: LockAccessRequest :one
SELECT * FROM access_requests WHERE id = $1 FOR UPDATE;

-- name: AwaitApproval :exec
UPDATE access_requests SET status = 'awaiting_approval', expires_at = $2 WHERE id = $1;

-- name: SettleAccessRequest :exec
UPDATE access_requests SET status = $2, approver_person_id = $3, settled_at = $4, body = NULL WHERE id = $1;

-- name: ListAccessRequests :many
SELECT * FROM access_requests
WHERE status <> 'awaiting_confirmation'
  AND (sqlc.arg(everyone)::boolean OR actor_person_id = sqlc.arg(viewer) OR subject_person_id = sqlc.arg(viewer)::uuid)
  AND (sqlc.narg(status)::text IS NULL OR status = sqlc.narg(status)::text)
  AND (sqlc.arg(before_id)::uuid = '00000000-0000-0000-0000-000000000000' OR id < sqlc.arg(before_id)::uuid)
ORDER BY id DESC
LIMIT sqlc.arg(max_rows);

-- name: ExpiredAccessRequests :many
SELECT * FROM access_requests WHERE status = 'awaiting_approval' AND expires_at <= $1 ORDER BY id FOR UPDATE SKIP LOCKED;

-- name: DeleteUnconfirmedAccessRequests :exec
DELETE FROM access_requests WHERE status = 'awaiting_confirmation' AND expires_at <= $1;

-- name: DeleteAccessRequestsAboutPerson :exec
DELETE FROM access_requests WHERE subject_person_id = sqlc.arg(person_id)::uuid;

-- name: InsertAccessConfirmation :exec
INSERT INTO access_confirmations (nonce_hash, request_id, person_id, created_at, expires_at) VALUES ($1, $2, $3, $4, $5);

-- name: GetAccessConfirmation :one
SELECT * FROM access_confirmations WHERE nonce_hash = $1 AND request_id = $2 AND person_id = $3;

-- name: UseAccessConfirmation :execrows
DELETE FROM access_confirmations WHERE nonce_hash = $1;

-- name: SetAccountEmail :exec
UPDATE accounts SET email = $2 WHERE person_id = $1;

-- name: SetCodeExpiry :exec
UPDATE accounts SET code_expires_at = sqlc.narg(code_expires_at) WHERE person_id = $1;

-- name: ExpiredCodes :many
SELECT person_id FROM accounts WHERE code_expires_at <= sqlc.arg(now)::timestamptz ORDER BY person_id;

-- name: PersonByLogin :one
SELECT id FROM person_accounts WHERE login = sqlc.arg(login)::text;

-- name: AdministratorsWithoutEmail :one
SELECT count(DISTINCT a.person_id)
FROM role_assignments a
JOIN roles r ON r.id = a.role_id
LEFT JOIN accounts c ON c.person_id = a.person_id
WHERE r.permissions && sqlc.arg(permissions)::text[] AND a.scope ->> 'kind' = 'organization' AND c.email IS NULL;

-- name: MailRecipients :many
SELECT c.person_id, c.email::text AS email FROM accounts c
WHERE c.email IS NOT NULL AND (
    c.person_id = ANY (sqlc.arg(persons)::uuid[])
    OR c.state <> 'blocked' AND EXISTS (
        SELECT 1 FROM role_assignments a JOIN roles r ON r.id = a.role_id
        WHERE a.person_id = c.person_id AND a.scope ->> 'kind' = 'organization' AND r.permissions && sqlc.arg(permissions)::text[]))
ORDER BY c.person_id;

-- name: InsertAccessMail :exec
INSERT INTO access_mails (id, person_id, address, subject, body, created_at, next_attempt_at) VALUES ($1, $2, $3, $4, $5, $6, $6);

-- name: ClaimAccessMail :one
SELECT * FROM access_mails WHERE failed_at IS NULL AND next_attempt_at <= sqlc.arg(now)::timestamptz
ORDER BY next_attempt_at, id
LIMIT 1
FOR UPDATE SKIP LOCKED;

-- name: RetryAccessMail :exec
UPDATE access_mails SET attempts = attempts + 1, next_attempt_at = $2, last_error = $3 WHERE id = $1;

-- name: FailAccessMail :exec
UPDATE access_mails SET attempts = attempts + 1, failed_at = $2, last_error = $3, subject = '', body = '' WHERE id = $1;

-- name: DeleteAccessMail :exec
DELETE FROM access_mails WHERE id = $1;

-- name: DeleteFailedAccessMails :exec
DELETE FROM access_mails WHERE failed_at < sqlc.arg(before)::timestamptz;

-- name: DeleteAccessMailsOfPerson :exec
DELETE FROM access_mails WHERE person_id = $1;

-- name: FailedAccessMails :many
SELECT person_id, address, failed_at::timestamptz AS failed_at, coalesce(last_error, '')::text AS last_error FROM access_mails
WHERE failed_at IS NOT NULL ORDER BY failed_at DESC LIMIT 100;

-- name: DelayedAccessMails :one
SELECT count(*) AS waiting, coalesce(max(last_error), '')::text AS last_error FROM access_mails WHERE failed_at IS NULL AND attempts > 0;

-- name: LastMailSetting :one
SELECT coalesce((SELECT (after ->> 'enabled')::boolean FROM assignment_audit WHERE kind = 'mail' AND after ? 'enabled' ORDER BY id DESC LIMIT 1), true)::boolean;

-- name: LockExpiredCode :one
SELECT person_id FROM accounts WHERE person_id = $1 AND code_expires_at <= sqlc.arg(now)::timestamptz FOR UPDATE SKIP LOCKED;
