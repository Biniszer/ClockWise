-- name: InsertEvent :execrows
INSERT INTO attendance_events (id, person_id, kind, at, device_time, received_at, source, remote, device_id, badge_id, key_id, flags, version)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, 1)
ON CONFLICT (id, at) DO NOTHING;

-- name: GetEvent :one
SELECT * FROM attendance_events WHERE id = $1;

-- name: LockBadgeEventsFrom :many
SELECT * FROM attendance_events
WHERE badge_id = $1 AND at >= $2 AND NOT ('badge_revoked' = ANY (flags))
ORDER BY id FOR UPDATE;

-- name: LockOtherKioskEvents :many
SELECT * FROM attendance_events
WHERE person_id = $1 AND device_id IS NOT NULL AND device_id <> $2 AND at > $3 AND at < $4
ORDER BY id FOR UPDATE;

-- name: SetEventFlags :exec
UPDATE attendance_events SET flags = $2, version = $3 WHERE id = $1;

-- name: EventIDsOfPerson :many
SELECT id FROM attendance_events WHERE person_id = $1;

-- name: DeleteEventsOfPerson :exec
DELETE FROM attendance_events WHERE person_id = $1;

-- name: UpsertBadge :exec
INSERT INTO badges_copy (id, person_id, revoked_from, version) VALUES ($1, $2, $3, $4)
ON CONFLICT (id) DO UPDATE SET person_id = EXCLUDED.person_id, revoked_from = EXCLUDED.revoked_from, version = EXCLUDED.version
WHERE badges_copy.version < EXCLUDED.version;

-- name: GetBadge :one
SELECT * FROM badges_copy WHERE id = $1;

-- name: DeleteBadge :exec
DELETE FROM badges_copy WHERE id = $1;

-- name: DeleteBadgesOfPerson :exec
DELETE FROM badges_copy WHERE person_id = $1;

-- name: RevokedBadges :many
SELECT id, revoked_from FROM badges_copy WHERE revoked_from IS NOT NULL ORDER BY id;

-- name: UpsertBadgeKey :exec
INSERT INTO badge_keys_copy (id, public_key, status, version) VALUES ($1, $2, $3, $4)
ON CONFLICT (id) DO UPDATE SET public_key = EXCLUDED.public_key, status = EXCLUDED.status, version = EXCLUDED.version
WHERE badge_keys_copy.version < EXCLUDED.version;

-- name: GetBadgeKey :one
SELECT * FROM badge_keys_copy WHERE id = $1;

-- name: DeleteBadgeKey :exec
DELETE FROM badge_keys_copy WHERE id = $1;

-- name: UsableBadgeKeys :many
SELECT * FROM badge_keys_copy WHERE status IN ('active', 'retired') ORDER BY id;

-- name: UpsertDevice :exec
INSERT INTO devices_copy (id, status, retiring_from, version, name) VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (id) DO UPDATE SET status = EXCLUDED.status, retiring_from = EXCLUDED.retiring_from, version = EXCLUDED.version, name = EXCLUDED.name
WHERE devices_copy.version < EXCLUDED.version;

-- name: GetDevice :one
SELECT * FROM devices_copy WHERE id = $1;

-- name: DeleteDevice :exec
DELETE FROM devices_copy WHERE id = $1;

-- name: UpsertIdentities :exec
INSERT INTO identities_copy (person_id, subjects, version, blocked) VALUES ($1, $2, $3, $4)
ON CONFLICT (person_id) DO UPDATE SET subjects = EXCLUDED.subjects, version = EXCLUDED.version, blocked = EXCLUDED.blocked
WHERE identities_copy.version < EXCLUDED.version;

-- name: DeleteIdentities :exec
DELETE FROM identities_copy WHERE person_id = $1;

-- name: PersonBySubject :one
SELECT person_id, blocked FROM identities_copy WHERE subjects @> ARRAY[sqlc.arg(subject)::text] LIMIT 1;

-- name: EventsAfter :many
SELECT * FROM attendance_events
WHERE (changed_at, id) > (sqlc.arg(after_changed_at)::timestamptz, sqlc.arg(after_id)::uuid)
ORDER BY changed_at, id
LIMIT sqlc.arg(max_rows);

-- name: UpsertPerson :exec
INSERT INTO persons_copy (id, first_name, last_name, version) VALUES ($1, $2, $3, $4)
ON CONFLICT (id) DO UPDATE SET first_name = EXCLUDED.first_name, last_name = EXCLUDED.last_name, version = EXCLUDED.version
WHERE persons_copy.version < EXCLUDED.version;

-- name: DeletePersonCopy :exec
DELETE FROM persons_copy WHERE id = $1;

-- name: UpsertDepartment :exec
INSERT INTO departments_copy (id, parent, version) VALUES ($1, $2, $3)
ON CONFLICT (id) DO UPDATE SET parent = EXCLUDED.parent, version = EXCLUDED.version
WHERE departments_copy.version < EXCLUDED.version;

-- name: DeleteDepartment :exec
DELETE FROM departments_copy WHERE id = $1;

-- name: AllDepartments :many
SELECT * FROM departments_copy;

-- name: UpsertEmployment :exec
INSERT INTO employments_copy (id, person_id, start_date, end_date, department, version) VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (id) DO UPDATE SET person_id = EXCLUDED.person_id, start_date = EXCLUDED.start_date,
    end_date = EXCLUDED.end_date, department = EXCLUDED.department, version = EXCLUDED.version
WHERE employments_copy.version < EXCLUDED.version;

-- name: DeleteEmployment :exec
DELETE FROM employments_copy WHERE id = $1;

-- name: DeleteEmploymentsOfPerson :exec
DELETE FROM employments_copy WHERE person_id = $1;

-- name: EmploymentsOfPersons :many
SELECT * FROM employments_copy WHERE person_id = ANY(sqlc.arg(persons)::uuid[]);

-- name: UpsertRole :exec
INSERT INTO roles_copy (id, permissions, version) VALUES ($1, $2, $3)
ON CONFLICT (id) DO UPDATE SET permissions = EXCLUDED.permissions, version = EXCLUDED.version
WHERE roles_copy.version < EXCLUDED.version;

-- name: DeleteRole :exec
DELETE FROM roles_copy WHERE id = $1;

-- name: UpsertRoleAssignment :exec
INSERT INTO role_assignments_copy (id, employment_id, person_id, role_id, scope, version) VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (id) DO UPDATE SET employment_id = EXCLUDED.employment_id, person_id = EXCLUDED.person_id, role_id = EXCLUDED.role_id,
    scope = EXCLUDED.scope, version = EXCLUDED.version
WHERE role_assignments_copy.version < EXCLUDED.version;

-- name: DeleteRoleAssignment :exec
DELETE FROM role_assignments_copy WHERE id = $1;

-- name: GrantsOfPerson :many
SELECT a.employment_id, a.scope, r.permissions
FROM role_assignments_copy a
JOIN roles_copy r ON r.id = a.role_id
JOIN employments_copy e ON e.id = a.employment_id
WHERE e.person_id = $1 AND a.person_id = e.person_id;

-- name: MultiDeviceEvents :many
SELECT a.id, a.person_id, a.kind, a.at, a.device_id, p.first_name, p.last_name
FROM attendance_events a LEFT JOIN persons_copy p ON p.id = a.person_id
WHERE 'multi_device' = ANY (a.flags) AND a.at >= sqlc.arg(since)::timestamptz AND a.at < sqlc.arg(until)::timestamptz
    AND (sqlc.narg(after_at)::timestamptz IS NULL OR (a.at, a.id) > (sqlc.narg(after_at)::timestamptz, sqlc.narg(after_id)::uuid))
ORDER BY a.at, a.id LIMIT sqlc.arg(page_size);

-- name: TouchDevice :exec
INSERT INTO device_contacts (device_id, last_contact_at, last_batch_at)
VALUES ($1, sqlc.arg(at)::timestamptz, CASE WHEN sqlc.arg(batch)::bool THEN sqlc.arg(at)::timestamptz END)
ON CONFLICT (device_id) DO UPDATE SET
    last_contact_at = GREATEST(device_contacts.last_contact_at, EXCLUDED.last_contact_at),
    last_batch_at = GREATEST(device_contacts.last_batch_at, EXCLUDED.last_batch_at);

-- name: DeviceContacts :many
SELECT * FROM device_contacts WHERE device_id = ANY(sqlc.arg(ids)::uuid[]) ORDER BY device_id;
