-- name: UpsertPerson :exec
INSERT INTO persons_copy (id, first_name, last_name, employee_number, version) VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (id) DO UPDATE SET first_name = EXCLUDED.first_name, last_name = EXCLUDED.last_name,
    employee_number = EXCLUDED.employee_number, version = EXCLUDED.version
WHERE persons_copy.version < EXCLUDED.version;

-- name: DeletePerson :exec
DELETE FROM persons_copy WHERE id = $1;

-- name: UpsertIdentities :exec
INSERT INTO identities_copy (person_id, subjects, version) VALUES ($1, $2, $3)
ON CONFLICT (person_id) DO UPDATE SET subjects = EXCLUDED.subjects, version = EXCLUDED.version
WHERE identities_copy.version < EXCLUDED.version;

-- name: DeleteIdentities :exec
DELETE FROM identities_copy WHERE person_id = $1;

-- name: PersonBySubject :many
SELECT person_id FROM identities_copy WHERE sqlc.arg(subject)::text = ANY(subjects);

-- name: UpsertDepartment :exec
INSERT INTO departments_copy (id, name, parent, version) VALUES ($1, $2, $3, $4)
ON CONFLICT (id) DO UPDATE SET name = EXCLUDED.name, parent = EXCLUDED.parent, version = EXCLUDED.version
WHERE departments_copy.version < EXCLUDED.version;

-- name: DeleteDepartment :exec
DELETE FROM departments_copy WHERE id = $1;

-- name: UpsertEmployment :exec
INSERT INTO employments_copy (id, person_id, start_date, end_date, department, fte, version)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (id) DO UPDATE SET person_id = EXCLUDED.person_id, start_date = EXCLUDED.start_date,
    end_date = EXCLUDED.end_date, department = EXCLUDED.department, fte = EXCLUDED.fte, version = EXCLUDED.version
WHERE employments_copy.version < EXCLUDED.version;

-- name: DeleteEmployment :exec
DELETE FROM employments_copy WHERE id = $1;

-- name: DeleteEmploymentsOfPerson :many
DELETE FROM employments_copy WHERE person_id = $1 RETURNING id;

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

-- name: UpsertAbsence :exec
INSERT INTO absences_copy (id, employment_id, behaviour, from_date, to_date, version) VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (id) DO UPDATE SET employment_id = EXCLUDED.employment_id, behaviour = EXCLUDED.behaviour,
    from_date = EXCLUDED.from_date, to_date = EXCLUDED.to_date, version = EXCLUDED.version
WHERE absences_copy.version < EXCLUDED.version;

-- name: DeleteAbsence :exec
DELETE FROM absences_copy WHERE id = $1 AND version < sqlc.arg(version)::bigint;

-- name: DropAbsence :exec
DELETE FROM absences_copy WHERE id = $1;

-- name: DeleteAbsencesOfEmployments :exec
DELETE FROM absences_copy WHERE employment_id = ANY(sqlc.arg(employments)::uuid[]);
