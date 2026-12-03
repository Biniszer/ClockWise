-- name: UpsertPerson :exec
INSERT INTO persons_copy (id, first_name, last_name, version) VALUES ($1, $2, $3, $4)
ON CONFLICT (id) DO UPDATE SET first_name = EXCLUDED.first_name, last_name = EXCLUDED.last_name, version = EXCLUDED.version
WHERE persons_copy.version < EXCLUDED.version;

-- name: DeletePerson :exec
DELETE FROM persons_copy WHERE id = $1;

-- name: PersonsByIDs :many
SELECT * FROM persons_copy WHERE id = ANY(sqlc.arg(ids)::uuid[]);

-- name: UpsertIdentities :exec
INSERT INTO identities_copy (person_id, subjects, version) VALUES ($1, $2, $3)
ON CONFLICT (person_id) DO UPDATE SET subjects = EXCLUDED.subjects, version = EXCLUDED.version
WHERE identities_copy.version < EXCLUDED.version;

-- name: DeleteIdentities :exec
DELETE FROM identities_copy WHERE person_id = $1;

-- name: PersonBySubject :many
SELECT person_id FROM identities_copy WHERE sqlc.arg(subject)::text = ANY(subjects);

-- name: UpsertDepartment :exec
INSERT INTO departments_copy (id, name, start_date, parent, time_zone, version) VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (id) DO UPDATE SET name = EXCLUDED.name, start_date = EXCLUDED.start_date, parent = EXCLUDED.parent,
    time_zone = EXCLUDED.time_zone, version = EXCLUDED.version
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

-- name: EmploymentsByIDs :many
SELECT * FROM employments_copy WHERE id = ANY(sqlc.arg(ids)::uuid[]);

-- name: EmploymentsOfPerson :many
SELECT * FROM employments_copy WHERE person_id = $1;

-- name: EmploymentsOfPersons :many
SELECT * FROM employments_copy WHERE person_id = ANY(sqlc.arg(persons)::uuid[]);

-- name: EmploymentsInDepartments :many
SELECT * FROM employments_copy e
WHERE e.start_date <= sqlc.arg(until)::date AND (e.end_date IS NULL OR e.end_date >= sqlc.arg(since)::date)
  AND EXISTS (SELECT 1 FROM jsonb_array_elements(e.department) d
              WHERE (d->>'value')::uuid = ANY(sqlc.arg(departments)::uuid[]));

-- name: UpsertRole :exec
INSERT INTO roles_copy (id, permissions, version) VALUES ($1, $2, $3)
ON CONFLICT (id) DO UPDATE SET permissions = EXCLUDED.permissions, version = EXCLUDED.version
WHERE roles_copy.version < EXCLUDED.version;

-- name: DeleteRole :exec
DELETE FROM roles_copy WHERE id = $1;

-- name: UpsertRoleAssignment :exec
INSERT INTO role_assignments_copy (id, employment_id, role_id, scope, version) VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (id) DO UPDATE SET employment_id = EXCLUDED.employment_id, role_id = EXCLUDED.role_id,
    scope = EXCLUDED.scope, version = EXCLUDED.version
WHERE role_assignments_copy.version < EXCLUDED.version;

-- name: DeleteRoleAssignment :exec
DELETE FROM role_assignments_copy WHERE id = $1;

-- name: GrantsOfPerson :many
SELECT a.employment_id, a.scope, r.permissions
FROM role_assignments_copy a
JOIN roles_copy r ON r.id = a.role_id
JOIN employments_copy e ON e.id = a.employment_id
WHERE e.person_id = $1;

-- name: PlanMonthsOfPersons :many
SELECT * FROM plan_months
WHERE person_id = ANY(sqlc.arg(persons)::uuid[]) AND month >= sqlc.arg(since)::date AND month <= sqlc.arg(until)::date;

-- name: UpsertPlanMonth :exec
INSERT INTO plan_months (employment_id, month, person_id, published, draft, version) VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (employment_id, month) DO UPDATE SET person_id = EXCLUDED.person_id, published = EXCLUDED.published,
    draft = EXCLUDED.draft, version = EXCLUDED.version;

-- name: DeletePlansOfPerson :many
DELETE FROM plan_months WHERE person_id = $1 RETURNING employment_id, month, version;

-- name: DeletePlansOfEmployment :many
DELETE FROM plan_months WHERE employment_id = $1 RETURNING employment_id, month, version;

-- name: DeleteAuditOfEmployments :exec
DELETE FROM plan_audit WHERE employment_id = ANY(sqlc.arg(employments)::uuid[]);

-- name: InsertAudit :exec
INSERT INTO plan_audit (id, employment_id, date, actor_person_id, at, kind, before, after, warnings)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9);

-- name: PlanMonthsAfter :many
SELECT * FROM plan_months
WHERE version > 0 AND (changed_at, employment_id, month) > (sqlc.arg(after_changed_at)::timestamptz,
    sqlc.arg(after_employment)::uuid, sqlc.arg(after_month)::date)
ORDER BY changed_at, employment_id, month
LIMIT sqlc.arg(max_rows);
