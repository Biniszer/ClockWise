-- name: UpsertPerson :exec
INSERT INTO persons_copy (id, first_name, last_name, version) VALUES ($1, $2, $3, $4)
ON CONFLICT (id) DO UPDATE SET first_name = EXCLUDED.first_name, last_name = EXCLUDED.last_name, version = EXCLUDED.version
WHERE persons_copy.version < EXCLUDED.version;

-- name: DeletePerson :exec
DELETE FROM persons_copy WHERE id = $1;

-- name: PersonsByIDs :many
SELECT * FROM persons_copy WHERE id = ANY(sqlc.arg(ids)::uuid[]);

-- name: UpsertIdentities :exec
INSERT INTO identities_copy (person_id, subjects, version, blocked) VALUES ($1, $2, $3, $4)
ON CONFLICT (person_id) DO UPDATE SET subjects = EXCLUDED.subjects, version = EXCLUDED.version, blocked = EXCLUDED.blocked
WHERE identities_copy.version < EXCLUDED.version;

-- name: DeleteIdentities :exec
DELETE FROM identities_copy WHERE person_id = $1;

-- name: PersonBySubject :many
SELECT person_id, blocked FROM identities_copy WHERE sqlc.arg(subject)::text = ANY(subjects);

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

-- name: UpsertHolidays :exec
INSERT INTO holidays_copy (year, dates, version) VALUES ($1, $2, $3)
ON CONFLICT (year) DO UPDATE SET dates = EXCLUDED.dates, version = EXCLUDED.version
WHERE holidays_copy.version < EXCLUDED.version;

-- name: DeleteHolidays :exec
DELETE FROM holidays_copy WHERE year = $1;

-- name: HolidaysBetween :many
SELECT * FROM holidays_copy WHERE year >= sqlc.arg(first_year)::int AND year <= sqlc.arg(last_year)::int;

-- name: UpsertAbsence :exec
INSERT INTO absences_copy (id, employment_id, person_id, type_id, behaviour, state, from_date, to_date, starts_at, ends_at, version)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
ON CONFLICT (id) DO UPDATE SET employment_id = EXCLUDED.employment_id, person_id = EXCLUDED.person_id, type_id = EXCLUDED.type_id,
    behaviour = EXCLUDED.behaviour, state = EXCLUDED.state, from_date = EXCLUDED.from_date, to_date = EXCLUDED.to_date,
    starts_at = EXCLUDED.starts_at, ends_at = EXCLUDED.ends_at, version = EXCLUDED.version
WHERE absences_copy.version < EXCLUDED.version;

-- name: DeleteAbsence :exec
DELETE FROM absences_copy WHERE id = $1;

-- name: AbsencesOfPersons :many
SELECT * FROM absences_copy
WHERE person_id = ANY(sqlc.arg(persons)::uuid[]) AND to_date >= sqlc.arg(since)::date AND from_date <= sqlc.arg(until)::date;

-- name: UpsertNorm :exec
INSERT INTO period_norms_copy (employment_id, from_date, to_date, person_id, norm_minutes, version) VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (employment_id, from_date) DO UPDATE SET to_date = EXCLUDED.to_date, person_id = EXCLUDED.person_id,
    norm_minutes = EXCLUDED.norm_minutes, version = EXCLUDED.version
WHERE period_norms_copy.version < EXCLUDED.version;

-- name: DeleteNorm :exec
DELETE FROM period_norms_copy WHERE employment_id = $1 AND from_date = $2;

-- name: NormsOverlapping :many
SELECT * FROM period_norms_copy
WHERE employment_id = ANY(sqlc.arg(employments)::uuid[]) AND to_date >= sqlc.arg(since)::date AND from_date <= sqlc.arg(until)::date;

-- name: UpsertAvailability :exec
INSERT INTO availability (person_id, date, start_time, end_time, note) VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (person_id, date) DO UPDATE SET start_time = EXCLUDED.start_time, end_time = EXCLUDED.end_time, note = EXCLUDED.note;

-- name: DeleteAvailability :exec
DELETE FROM availability WHERE person_id = $1 AND date = $2;

-- name: DeleteAvailabilityOfPerson :exec
DELETE FROM availability WHERE person_id = $1;

-- name: AvailabilityOfPersons :many
SELECT * FROM availability WHERE person_id = ANY(sqlc.arg(persons)::uuid[]) AND date >= sqlc.arg(since)::date AND date <= sqlc.arg(until)::date
ORDER BY date;

-- name: ListTemplates :many
SELECT * FROM templates ORDER BY name;

-- name: GetTemplate :one
SELECT * FROM templates WHERE id = $1;

-- name: InsertTemplate :exec
INSERT INTO templates (id, name, days, created_by) VALUES ($1, $2, $3, $4);

-- name: UpdateTemplate :execrows
UPDATE templates SET name = $2, days = $3 WHERE id = $1;

-- name: DeleteTemplate :execrows
DELETE FROM templates WHERE id = $1;

-- name: InsertSwap :exec
INSERT INTO swaps (id, kind, requester_employment, requester_person, requester_date, partner_employment, partner_person, partner_date,
    state, plans_version, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'requested', $9, $10);

-- name: GetSwapForUpdate :one
SELECT * FROM swaps WHERE id = $1 FOR UPDATE;

-- name: UpdateSwap :exec
UPDATE swaps SET state = $2, reason = $3, decided_at = $4, decided_by = $5 WHERE id = $1;

-- name: OpenSwaps :many
SELECT * FROM swaps WHERE state IN ('requested', 'accepted') ORDER BY created_at, id;

-- name: SwapsOfPerson :many
SELECT * FROM swaps WHERE requester_person = $1 OR partner_person = $1 ORDER BY created_at DESC, id LIMIT 200;

-- name: DeleteSwapsOfPerson :exec
DELETE FROM swaps WHERE requester_person = $1 OR partner_person = $1;

-- name: MonthVersion :one
SELECT coalesce((SELECT version FROM plan_months WHERE employment_id = $1 AND month = $2), 0)::bigint;
