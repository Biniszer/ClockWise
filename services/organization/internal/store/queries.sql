-- name: InsertPerson :exec
INSERT INTO persons (id, first_name, last_name, email, employee_number, version)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: GetPerson :one
SELECT * FROM persons WHERE id = $1;

-- name: LockPerson :one
SELECT * FROM persons WHERE id = $1 FOR UPDATE;

-- name: UpdatePerson :exec
UPDATE persons SET first_name = $2, last_name = $3, email = $4, employee_number = $5, version = $6
WHERE id = $1;

-- name: ListPersons :many
SELECT * FROM persons
WHERE (sqlc.narg(prefix)::text IS NULL
       OR lower(last_name) LIKE sqlc.narg(prefix)::text
       OR employee_number = sqlc.narg(exact)::text)
  AND (sqlc.narg(after_name)::text IS NULL
       OR (lower(last_name), id) > (sqlc.narg(after_name)::text, sqlc.narg(after_id)::uuid))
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
WHERE person_id = $1 AND (sqlc.narg(after_id)::uuid IS NULL OR id > sqlc.narg(after_id)::uuid)
ORDER BY id
LIMIT sqlc.arg(max_rows);

-- name: ListEmploymentsInDepartment :many
SELECT * FROM employments e
WHERE e.start_date <= sqlc.arg(on_date)::date
  AND (e.end_date IS NULL OR e.end_date >= sqlc.arg(on_date)::date)
  AND (SELECT d->>'value' FROM jsonb_array_elements(e.axes->'department') d
       WHERE (d->>'from')::date <= sqlc.arg(on_date)::date
       ORDER BY (d->>'from')::date DESC LIMIT 1) = sqlc.arg(department_id)::text
  AND (sqlc.narg(after_id)::uuid IS NULL OR e.id > sqlc.narg(after_id)::uuid)
ORDER BY e.id
LIMIT sqlc.arg(max_rows);

-- name: ListAllEmployments :many
SELECT * FROM employments
WHERE sqlc.narg(after_id)::uuid IS NULL OR id > sqlc.narg(after_id)::uuid
ORDER BY id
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
WHERE sqlc.narg(after_id)::uuid IS NULL OR id > sqlc.narg(after_id)::uuid
ORDER BY id
LIMIT sqlc.arg(max_rows);

-- name: InsertRoleAssignment :exec
INSERT INTO role_assignments (id, employment_id, role_id, scope, version) VALUES ($1, $2, $3, $4, $5);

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
  AND (sqlc.narg(after_id)::uuid IS NULL OR id > sqlc.narg(after_id)::uuid)
ORDER BY id
LIMIT sqlc.arg(max_rows);

-- name: InsertHolidays :execrows
INSERT INTO holidays (year, days, version) VALUES ($1, $2, $3) ON CONFLICT (year) DO NOTHING;

-- name: LockHolidays :one
SELECT * FROM holidays WHERE year = $1 FOR UPDATE;

-- name: UpdateHolidays :exec
UPDATE holidays SET days = $2, version = $3 WHERE year = $1;

-- name: SetAccountState :exec
UPDATE persons SET account_state = $2, account_error = $3, version = $4 WHERE id = $1;

-- name: PersonBySubject :one
SELECT person_id FROM identities WHERE subject = $1;

-- name: InsertIdentity :exec
INSERT INTO identities (subject, person_id) VALUES ($1, $2);

-- name: SubjectsOfPerson :many
SELECT subject FROM identities WHERE person_id = $1 ORDER BY subject;

-- name: BumpIdentitiesVersion :one
UPDATE persons SET identities_version = identities_version + 1 WHERE id = $1 RETURNING identities_version;

-- name: InsertIdpJob :exec
INSERT INTO idp_jobs (id, person_id) VALUES ($1, $2);

-- name: HasIdpJob :one
SELECT EXISTS (SELECT 1 FROM idp_jobs WHERE person_id = $1);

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
