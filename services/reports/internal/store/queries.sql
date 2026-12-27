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
INSERT INTO role_assignments_copy (id, employment_id, person_id, role_id, scope, version) VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (id) DO UPDATE SET employment_id = EXCLUDED.employment_id, person_id = EXCLUDED.person_id, role_id = EXCLUDED.role_id,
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

-- name: AllDepartments :many
SELECT * FROM departments_copy;

-- name: EmploymentsOfPerson :many
SELECT * FROM employments_copy WHERE person_id = $1;

-- name: GrantsOfPerson :many
SELECT a.employment_id, a.scope, r.permissions
FROM role_assignments_copy a
JOIN roles_copy r ON r.id = a.role_id
JOIN employments_copy e ON e.id = a.employment_id
WHERE e.person_id = $1 AND a.person_id = e.person_id;

-- name: InsertTemplate :one
INSERT INTO templates (id, owner_id, name, shared, definition) VALUES ($1, $2, $3, $4, $5) RETURNING *;

-- name: GetTemplate :one
SELECT * FROM templates WHERE id = $1;

-- name: VisibleTemplates :many
SELECT * FROM templates WHERE owner_id = $1 OR shared ORDER BY name, id;

-- name: UpdateTemplate :one
UPDATE templates SET name = $2, shared = $3, definition = $4, version = version + 1
WHERE id = $1 AND version = sqlc.arg(expected)::bigint RETURNING *;

-- name: DeleteTemplate :execrows
DELETE FROM templates WHERE id = $1 AND version = sqlc.arg(expected)::bigint;

-- name: ReportEmployments :many
SELECT e.*, p.last_name, p.first_name
FROM employments_copy e JOIN persons_copy p ON p.id = e.person_id
WHERE e.start_date <= sqlc.arg(to_date)::date AND (e.end_date IS NULL OR e.end_date >= sqlc.arg(from_date)::date)
ORDER BY p.last_name, p.first_name, e.id;

-- name: InsertJob :exec
INSERT INTO report_jobs (id, ordered_by, template_id, template_name, definition, from_date, to_date, preview, item_count,
    expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10);

-- name: GetJob :one
SELECT * FROM report_jobs WHERE id = $1;

-- name: JobsOf :many
SELECT * FROM report_jobs WHERE ordered_by = $1 AND (sqlc.narg(before)::uuid IS NULL OR id < sqlc.narg(before)::uuid)
ORDER BY id DESC LIMIT sqlc.arg(page_size);

-- name: RecordOutcome :one
UPDATE report_jobs SET state = sqlc.arg(state)::text, result_path = $2, error = $3
WHERE id = $1 AND state = 'queued' RETURNING ordered_by;

-- name: ClaimBuild :one
SELECT * FROM report_jobs WHERE state = 'running' AND table_path IS NULL
ORDER BY ordered_at FOR UPDATE SKIP LOCKED LIMIT 1;

-- name: FinishBuild :exec
UPDATE report_jobs SET state = 'done', table_path = $2, pages = $3, row_count = $4 WHERE id = $1;

-- name: FailBuild :exec
UPDATE report_jobs SET state = 'failed', error = $2 WHERE id = $1;

-- name: ExpiredJobs :many
SELECT * FROM report_jobs WHERE expires_at < sqlc.arg(now)::timestamptz LIMIT 100;

-- name: DeleteJob :exec
DELETE FROM report_jobs WHERE id = $1;

-- name: AllPersons :many
SELECT * FROM persons_copy;

-- name: AllEmployments :many
SELECT * FROM employments_copy;

-- name: AbsencesBetween :many
SELECT * FROM absences_copy WHERE from_date <= sqlc.arg(to_date)::date AND to_date >= sqlc.arg(from_date)::date;

-- name: UpsertClosing :exec
INSERT INTO closings_copy (employment_id, period_from, period_to, person_id, state, measures, bank_balance, bank_payout,
    closed_at, version)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
ON CONFLICT (employment_id, period_from) DO UPDATE SET period_to = EXCLUDED.period_to, person_id = EXCLUDED.person_id,
    state = EXCLUDED.state, measures = EXCLUDED.measures, bank_balance = EXCLUDED.bank_balance,
    bank_payout = EXCLUDED.bank_payout, closed_at = EXCLUDED.closed_at, version = EXCLUDED.version
WHERE closings_copy.version < EXCLUDED.version;

-- name: DeleteClosing :exec
DELETE FROM closings_copy WHERE employment_id = $1 AND period_from = $2;

-- name: InsertExportTemplate :one
INSERT INTO export_templates (id, name, definition) VALUES ($1, $2, $3) RETURNING *;

-- name: GetExportTemplate :one
SELECT * FROM export_templates WHERE id = $1;

-- name: AllExportTemplates :many
SELECT * FROM export_templates ORDER BY name, id;

-- name: UpdateExportTemplate :one
UPDATE export_templates SET name = $2, definition = $3, version = version + 1
WHERE id = $1 AND version = sqlc.arg(expected)::bigint RETURNING *;

-- name: DeleteExportTemplate :execrows
DELETE FROM export_templates WHERE id = $1 AND version = sqlc.arg(expected)::bigint;

-- name: LatestExport :many
SELECT * FROM exports WHERE template_id = $1 AND period_containing = $2 AND filters = $3
ORDER BY created_at DESC LIMIT 1;

-- name: InsertExport :one
INSERT INTO exports (id, template_id, template_name, definition, period_containing, filters, author_id, created_at, path,
    item_count, corrects, closings)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12) RETURNING *;

-- name: GetExport :one
SELECT * FROM exports WHERE id = $1;

-- name: ListExports :many
SELECT * FROM exports WHERE (sqlc.narg(before)::uuid IS NULL OR id < sqlc.narg(before)::uuid)
ORDER BY id DESC LIMIT sqlc.arg(page_size);
