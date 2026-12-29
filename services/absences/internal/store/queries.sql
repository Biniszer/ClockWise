-- name: UpsertPerson :exec
INSERT INTO persons_copy (id, first_name, last_name, version, employee_number) VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (id) DO UPDATE SET first_name = EXCLUDED.first_name, last_name = EXCLUDED.last_name, version = EXCLUDED.version,
    employee_number = EXCLUDED.employee_number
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
INSERT INTO departments_copy (id, parent, time_zone, version) VALUES ($1, $2, $3, $4)
ON CONFLICT (id) DO UPDATE SET parent = EXCLUDED.parent, time_zone = EXCLUDED.time_zone, version = EXCLUDED.version
WHERE departments_copy.version < EXCLUDED.version;

-- name: DeleteDepartment :exec
DELETE FROM departments_copy WHERE id = $1;

-- name: AllDepartments :many
SELECT * FROM departments_copy;

-- name: UpsertEmployment :exec
INSERT INTO employments_copy (id, person_id, start_date, end_date, department, fte, norm, version)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
ON CONFLICT (id) DO UPDATE SET person_id = EXCLUDED.person_id, start_date = EXCLUDED.start_date,
    end_date = EXCLUDED.end_date, department = EXCLUDED.department, fte = EXCLUDED.fte, norm = EXCLUDED.norm,
    version = EXCLUDED.version
WHERE employments_copy.version < EXCLUDED.version;

-- name: DeleteEmployment :exec
DELETE FROM employments_copy WHERE id = $1;

-- name: DeleteEmploymentsOfPerson :many
DELETE FROM employments_copy WHERE person_id = $1 RETURNING id;

-- name: GetEmployment :one
SELECT * FROM employments_copy WHERE id = $1;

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

-- name: UpsertHolidays :exec
INSERT INTO holidays_copy (year, dates, version) VALUES ($1, $2, $3)
ON CONFLICT (year) DO UPDATE SET dates = EXCLUDED.dates, version = EXCLUDED.version
WHERE holidays_copy.version < EXCLUDED.version;

-- name: DeleteHolidays :exec
DELETE FROM holidays_copy WHERE year = $1;

-- name: HolidaysBetween :many
SELECT * FROM holidays_copy WHERE year >= sqlc.arg(first_year)::int AND year <= sqlc.arg(last_year)::int;

-- name: UpsertPlan :exec
INSERT INTO plans_copy (employment_id, month, person_id, minutes, version) VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (employment_id, month) DO UPDATE SET person_id = EXCLUDED.person_id, minutes = EXCLUDED.minutes,
    version = EXCLUDED.version
WHERE plans_copy.version < EXCLUDED.version;

-- name: DeletePlan :exec
DELETE FROM plans_copy WHERE employment_id = $1 AND month = $2;

-- name: PlansOfEmployment :many
SELECT * FROM plans_copy WHERE employment_id = $1 AND month >= sqlc.arg(since)::date AND month <= sqlc.arg(until)::date;

-- name: ListTypes :many
SELECT * FROM absence_types ORDER BY name;

-- name: GetType :one
SELECT * FROM absence_types WHERE id = $1;

-- name: InsertType :exec
INSERT INTO absence_types (id, name, behaviour, employee_request, active, limit_kind, limit_params)
VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: UpdateType :execrows
UPDATE absence_types SET name = $2, behaviour = $3, employee_request = $4, active = $5, limit_kind = $6, limit_params = $7
WHERE id = $1;

-- name: SetEntitlement :exec
INSERT INTO leave_entitlements (employment_id, year, days, carried_over_minutes, used_outside_minutes, on_demand_used_outside)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (employment_id, year) DO UPDATE SET days = EXCLUDED.days, carried_over_minutes = EXCLUDED.carried_over_minutes,
    used_outside_minutes = EXCLUDED.used_outside_minutes, on_demand_used_outside = EXCLUDED.on_demand_used_outside;

-- name: EntitlementsOf :many
SELECT * FROM leave_entitlements WHERE employment_id = $1;

-- name: DeleteEntitlements :exec
DELETE FROM leave_entitlements WHERE employment_id = ANY(sqlc.arg(employments)::uuid[]);

-- name: InsertAbsence :exec
INSERT INTO absences (id, employment_id, person_id, type_id, from_date, to_date, start_time, end_time, for_date, unit, note,
    state, submitted_by, submitted_at, decided_by, decided_at, version)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, 1);

-- name: GetAbsenceForUpdate :one
SELECT * FROM absences WHERE id = $1 FOR UPDATE;

-- name: UpdateAbsence :exec
UPDATE absences SET state = $2, cancellation = $3, reason = $4, decided_by = $5, decided_at = $6, version = $7
WHERE id = $1;

-- name: AbsencesOfEmployment :many
SELECT * FROM absences WHERE employment_id = $1 AND to_date >= sqlc.arg(since)::date AND from_date <= sqlc.arg(until)::date;

-- name: AbsencesOfPerson :many
SELECT * FROM absences WHERE person_id = $1 AND to_date >= sqlc.arg(since)::date AND from_date <= sqlc.arg(until)::date
ORDER BY from_date, id;

-- name: PendingAbsences :many
SELECT * FROM absences WHERE state = 'submitted' OR cancellation = 'requested' ORDER BY submitted_at, id;

-- name: DeleteAbsencesOfEmployments :many
DELETE FROM absences WHERE employment_id = ANY(sqlc.arg(employments)::uuid[]) RETURNING id;

-- name: DeleteAuditOf :exec
DELETE FROM absence_audit WHERE absence_id = ANY(sqlc.arg(ids)::uuid[]);

-- name: InsertAudit :exec
INSERT INTO absence_audit (id, absence_id, actor_person_id, at, action, reason, warnings) VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: AbsencesAfter :many
SELECT * FROM absences WHERE (changed_at, id) > (sqlc.arg(after_changed_at)::timestamptz, sqlc.arg(after_id)::uuid)
ORDER BY changed_at, id LIMIT sqlc.arg(max_rows);

-- name: UpsertTimeBank :exec
INSERT INTO time_bank_copy (employment_id, person_id, balance_minutes, as_of, version) VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (employment_id) DO UPDATE SET person_id = EXCLUDED.person_id, balance_minutes = EXCLUDED.balance_minutes,
    as_of = EXCLUDED.as_of, version = EXCLUDED.version
WHERE time_bank_copy.version < EXCLUDED.version;

-- name: DeleteTimeBank :exec
DELETE FROM time_bank_copy WHERE employment_id = $1;

-- name: TimeBankOf :many
SELECT * FROM time_bank_copy WHERE employment_id = $1;

-- name: EmploymentByNumberAndStart :many
SELECT e.* FROM employments_copy e JOIN persons_copy p ON p.id = e.person_id
WHERE p.employee_number = sqlc.arg(employee_number)::text AND e.start_date = sqlc.arg(start_date)::date;

-- name: PersonByNumberExists :one
SELECT EXISTS (SELECT 1 FROM persons_copy WHERE employee_number = sqlc.arg(employee_number)::text);
