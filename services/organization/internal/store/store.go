package store

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Biniszer/clockwise/libs/go/infra/events"
	"github.com/Biniszer/clockwise/services/organization/gen/db"
	"github.com/Biniszer/clockwise/services/organization/internal/organization"
)

type Store struct {
	pool           *pgxpool.Pool
	catalog        []string
	now            func() time.Time
	retentionYears int
	badgeKeys      BadgeKeys
	mail           bool
	instance       string
}

const DefaultRetentionYears = 10

func New(pool *pgxpool.Pool, catalog []string, now func() time.Time) *Store {
	return &Store{pool: pool, catalog: catalog, now: now, retentionYears: DefaultRetentionYears}
}

func (s *Store) WithRetention(years int) *Store {
	s.retentionYears = years
	return s
}

type Page struct {
	Limit  int
	Cursor string
}

func (s *Store) inTxWith(ctx context.Context, fn func(tx pgx.Tx) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

func (s *Store) inTx(ctx context.Context, fn func(q *db.Queries, publish func(events.Event, error) error) error) error {
	if op := sensitive(ctx); op != nil {
		return s.inConfirmedTx(ctx, op, fn)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	publish := func(e events.Event, err error) error {
		if err != nil {
			return err
		}
		return enqueue(ctx, tx, e)
	}
	if err := fn(db.New(tx), publish); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

func notFound(what string, id any, err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%s %v: %w", what, id, organization.ErrNotFound)
	}
	return fmt.Errorf("load %s %v: %w", what, id, err)
}

func checkVersion(current, expected int64) error {
	if current != expected {
		return organization.ErrVersionConflict
	}
	return nil
}

func uniqueViolation(err error, constraint string) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505" && pg.ConstraintName == constraint
}

func newID() uuid.UUID { return uuid.Must(uuid.NewV7()) }

func encodeCursor(parts ...string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strings.Join(parts, "\x00")))
}

func decodeCursor(cursor string, n int) ([]string, error) {
	if cursor == "" {
		return nil, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	parts := strings.Split(string(raw), "\x00")
	if err != nil || len(parts) != n {
		return nil, &organization.InvalidError{Reason: "invalid cursor"}
	}
	return parts, nil
}

func afterID(cursor string) (uuid.UUID, error) {
	parts, err := decodeCursor(cursor, 1)
	if err != nil || parts == nil {
		return uuid.Nil, err
	}
	id, err := uuid.Parse(parts[0])
	if err != nil {
		return uuid.Nil, &organization.InvalidError{Reason: "invalid cursor"}
	}
	return id, nil
}

func next[T any](items []T, limit int, cursor func(T) string) ([]T, string) {
	if len(items) <= limit {
		return items, ""
	}
	items = items[:limit]
	return items, cursor(items[len(items)-1])
}

func dateOf(t time.Time) organization.Date { return organization.DateOf(t) }

func optDate(t *time.Time) organization.Opt[organization.Date] {
	if t == nil {
		return organization.Opt[organization.Date]{}
	}
	return organization.Some(organization.DateOf(*t))
}

func timePtr(d organization.Opt[organization.Date]) *time.Time {
	if !d.Valid {
		return nil
	}
	t := d.Value.Time()
	return &t
}

func lockPerson(ctx context.Context, q *db.Queries, id uuid.UUID) (organization.Person, error) {
	if _, err := q.LockPerson(ctx, id); err != nil {
		return organization.Person{}, notFound("person", id, err)
	}
	row, err := q.GetPerson(ctx, id)
	if err != nil {
		return organization.Person{}, notFound("person", id, err)
	}
	return person(row), nil
}

func person(row db.PersonAccount) organization.Person {
	return organization.Person{
		ID: row.ID,
		PersonData: organization.PersonData{
			FirstName:      row.FirstName,
			LastName:       row.LastName,
			Email:          organization.OptOf(row.Email),
			EmployeeNumber: organization.OptOf(row.EmployeeNumber),
		},
		Login:        organization.OptOf(row.Login),
		Account:      organization.AccountState(row.AccountState),
		AccountError: organization.OptOf(row.AccountError),
		AccountEmail: organization.OptOf(row.AccountEmail),
		Version:      row.Version,
	}
}

func (s *Store) CreatePerson(ctx context.Context, data organization.PersonData) (organization.Person, error) {
	data, err := organization.CheckPersonData(data)
	if err != nil {
		return organization.Person{}, err
	}
	p := organization.Person{ID: newID(), PersonData: data, Account: organization.AccountNone, Version: 1}
	err = s.inTx(ctx, func(q *db.Queries, publish func(events.Event, error) error) error {
		err := q.InsertPerson(ctx, db.InsertPersonParams{
			ID: p.ID, FirstName: p.FirstName, LastName: p.LastName,
			Email: p.Email.Ptr(), EmployeeNumber: p.EmployeeNumber.Ptr(), Version: p.Version,
		})
		if uniqueViolation(err, "persons_employee_number_key") {
			return organization.ErrEmployeeNumberTaken
		}
		if err != nil {
			return fmt.Errorf("insert person: %w", err)
		}
		return publish(personEvent(p))
	})
	return p, err
}

func (s *Store) GetPerson(ctx context.Context, id uuid.UUID) (organization.Person, error) {
	row, err := db.New(s.pool).GetPerson(ctx, id)
	if err != nil {
		return organization.Person{}, notFound("person", id, err)
	}
	return person(row), nil
}

func (s *Store) UpdatePerson(ctx context.Context, id uuid.UUID, version int64, data organization.PersonData) (organization.Person, error) {
	data, err := organization.CheckPersonData(data)
	if err != nil {
		return organization.Person{}, err
	}
	var p organization.Person
	err = s.inTx(ctx, func(q *db.Queries, publish func(events.Event, error) error) error {
		var err error
		if p, err = lockPerson(ctx, q, id); err != nil {
			return err
		}
		if err := checkVersion(p.Version, version); err != nil {
			return err
		}
		p.PersonData, p.Version = data, p.Version+1
		err = q.UpdatePerson(ctx, db.UpdatePersonParams{
			ID: id, FirstName: p.FirstName, LastName: p.LastName,
			Email: p.Email.Ptr(), EmployeeNumber: p.EmployeeNumber.Ptr(), Version: p.Version,
		})
		if uniqueViolation(err, "persons_employee_number_key") {
			return organization.ErrEmployeeNumberTaken
		}
		if err != nil {
			return fmt.Errorf("update person: %w", err)
		}
		return publish(personEvent(p))
	})
	return p, err
}

func (s *Store) ListPersons(ctx context.Context, v Visibility, query string, ids []uuid.UUID, page Page) ([]organization.Person, string, error) {
	params := db.ListPersonsParams{Ids: ids,
		VisibleAll: v.All, Actor: v.Actor, IncludeUnemployed: v.IncludeUnemployed, Today: v.Today, Departments: v.Departments,
		MaxRows: int32(page.Limit + 1), //nolint:gosec
	}
	if query = strings.TrimSpace(query); query != "" {
		prefix := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(strings.ToLower(query)) + "%"
		params.Prefix, params.Exact = &prefix, &query
	}
	parts, err := decodeCursor(page.Cursor, 2)
	if err != nil {
		return nil, "", err
	}
	if parts != nil {
		id, err := uuid.Parse(parts[1])
		if err != nil {
			return nil, "", &organization.InvalidError{Reason: "invalid cursor"}
		}
		params.AfterName, params.AfterID = parts[0], id
	}
	rows, err := db.New(s.pool).ListPersons(ctx, params)
	if err != nil {
		return nil, "", fmt.Errorf("list persons: %w", err)
	}
	persons := make([]organization.Person, 0, len(rows))
	for _, r := range rows {
		persons = append(persons, person(r))
	}
	items, cursor := next(persons, page.Limit, func(p organization.Person) string {
		return encodeCursor(strings.ToLower(p.LastName), p.ID.String())
	})
	return items, cursor, nil
}

func employment(row db.Employment) (organization.Employment, error) {
	e := organization.Employment{
		ID: row.ID, PersonID: row.PersonID, Start: dateOf(row.StartDate), End: optDate(row.EndDate), Version: row.Version,
	}
	if err := json.Unmarshal(row.Axes, &e.Axes); err != nil {
		return organization.Employment{}, fmt.Errorf("decode employment %s: %w", row.ID, err)
	}
	return e, nil
}

func employments(rows []db.Employment) ([]organization.Employment, error) {
	out := make([]organization.Employment, 0, len(rows))
	for _, r := range rows {
		e, err := employment(r)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, nil
}

type EmploymentInput struct {
	PersonID     uuid.UUID
	Start        organization.Date
	End          organization.Opt[organization.Date]
	DepartmentID uuid.UUID
	Fte          organization.Fte
	Norm         organization.Opt[organization.Norm]
	Threshold    organization.Opt[int]
}

func (s *Store) CreateEmployment(ctx context.Context, in EmploymentInput) (organization.Employment, []organization.Warning, error) {
	norm := organization.DefaultNorm
	if in.Norm.Valid {
		norm = in.Norm.Value
	}
	e, err := organization.NewEmployment(newID(), in.PersonID, in.Start, in.End, in.DepartmentID, in.Fte, norm, in.Threshold)
	if err != nil {
		return organization.Employment{}, nil, err
	}
	var warnings []organization.Warning
	err = s.inTx(ctx, func(q *db.Queries, publish func(events.Event, error) error) error {
		if _, err := lockPerson(ctx, q, in.PersonID); err != nil {
			return err
		}
		if err := departmentsStarted(ctx, q, e); err != nil {
			return err
		}
		axes, err := json.Marshal(e.Axes)
		if err != nil {
			return fmt.Errorf("encode employment: %w", err)
		}
		if err := q.InsertEmployment(ctx, db.InsertEmploymentParams{
			ID: e.ID, PersonID: e.PersonID, StartDate: e.Start.Time(), EndDate: timePtr(e.End), Axes: axes, Version: e.Version,
		}); err != nil {
			return fmt.Errorf("insert employment: %w", err)
		}
		if warnings, err = fteWarnings(ctx, q, e.PersonID); err != nil {
			return err
		}
		return publish(employmentEvent(e))
	})
	return e, warnings, err
}

func departmentsStarted(ctx context.Context, q *db.Queries, e organization.Employment) error {
	for _, entry := range e.Axes.Department {
		d, err := q.GetDepartment(ctx, entry.Value)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && dateOf(d.StartDate) > entry.From) {
			return &organization.RuleError{
				Code:   organization.CodeDepartmentNotStarted,
				Detail: fmt.Sprintf("department %s does not exist on %s", entry.Value, entry.From),
			}
		}
		if err != nil {
			return fmt.Errorf("load department %s: %w", entry.Value, err)
		}
	}
	return nil
}

func fteWarnings(ctx context.Context, q *db.Queries, personID uuid.UUID) ([]organization.Warning, error) {
	rows, err := q.EmploymentsOfPerson(ctx, personID)
	if err != nil {
		return nil, fmt.Errorf("load employments of %s: %w", personID, err)
	}
	all, err := employments(rows)
	if err != nil {
		return nil, err
	}
	if w, ok := organization.FteSumWarning(all); ok {
		return []organization.Warning{w}, nil
	}
	return []organization.Warning{}, nil
}

func (s *Store) GetEmployment(ctx context.Context, id uuid.UUID) (organization.Employment, error) {
	row, err := db.New(s.pool).GetEmployment(ctx, id)
	if err != nil {
		return organization.Employment{}, notFound("employment", id, err)
	}
	return employment(row)
}

func (s *Store) UpdateEmployment(ctx context.Context, id uuid.UUID, version int64, change func(*organization.Employment) error) (organization.Employment, []organization.Warning, error) {
	var (
		e        organization.Employment
		warnings []organization.Warning
	)
	err := s.inTx(ctx, func(q *db.Queries, publish func(events.Event, error) error) error {
		row, err := q.LockEmployment(ctx, id)
		if err != nil {
			return notFound("employment", id, err)
		}
		if err := checkVersion(row.Version, version); err != nil {
			return err
		}
		if e, err = employment(row); err != nil {
			return err
		}
		before := e.Axes.Department
		if err := change(&e); err != nil {
			return err
		}
		if err := departmentsStarted(ctx, q, e); err != nil {
			return err
		}
		e.Version++
		axes, err := json.Marshal(e.Axes)
		if err != nil {
			return fmt.Errorf("encode employment: %w", err)
		}
		if err := q.UpdateEmployment(ctx, db.UpdateEmploymentParams{
			ID: e.ID, StartDate: e.Start.Time(), EndDate: timePtr(e.End), Axes: axes, Version: e.Version,
		}); err != nil {
			return fmt.Errorf("update employment: %w", err)
		}
		if warnings, err = fteWarnings(ctx, q, e.PersonID); err != nil {
			return err
		}
		if !slices.Equal(before, e.Axes.Department) {
			ids, err := q.RoleAssignmentIDsOfEmployment(ctx, e.ID)
			if err != nil {
				return fmt.Errorf("load role assignments of %s: %w", e.ID, err)
			}
			if len(ids) > 0 {
				warnings = append(warnings, organization.Warning{Code: organization.WarningRoleAssignmentsToReview, RoleAssignmentIDs: ids})
			}
		}
		return publish(employmentEvent(e))
	})
	return e, warnings, err
}

type EmploymentFilter struct {
	PersonID     *uuid.UUID
	DepartmentID *uuid.UUID
	On           organization.Date
}

func (s *Store) ListEmployments(ctx context.Context, f EmploymentFilter, page Page) ([]organization.Employment, string, error) {
	after, err := afterID(page.Cursor)
	if err != nil {
		return nil, "", err
	}
	q, limit := db.New(s.pool), int32(page.Limit+1) //nolint:gosec
	var rows []db.Employment
	switch {
	case f.PersonID != nil:
		rows, err = q.ListEmploymentsOfPerson(ctx, db.ListEmploymentsOfPersonParams{PersonID: *f.PersonID, AfterID: after, MaxRows: limit})
	case f.DepartmentID != nil:
		rows, err = q.ListEmploymentsInDepartment(ctx, db.ListEmploymentsInDepartmentParams{
			OnDate: f.On.Time(), DepartmentID: f.DepartmentID.String(), AfterID: after, MaxRows: limit,
		})
	default:
		rows, err = q.ListAllEmployments(ctx, db.ListAllEmploymentsParams{AfterID: after, MaxRows: limit})
	}
	if err != nil {
		return nil, "", fmt.Errorf("list employments: %w", err)
	}
	all, err := employments(rows)
	if err != nil {
		return nil, "", err
	}
	items, cursor := next(all, page.Limit, func(e organization.Employment) string { return encodeCursor(e.ID.String()) })
	return items, cursor, nil
}

func department(row db.Department) (organization.Department, error) {
	d := organization.Department{ID: row.ID, Name: row.Name, Start: dateOf(row.StartDate), Version: row.Version}
	if err := json.Unmarshal(row.Axes, &d.Axes); err != nil {
		return organization.Department{}, fmt.Errorf("decode department %s: %w", row.ID, err)
	}
	return d, nil
}

func allDepartments(ctx context.Context, q *db.Queries) ([]organization.Department, error) {
	rows, err := q.ListDepartments(ctx)
	if err != nil {
		return nil, fmt.Errorf("list departments: %w", err)
	}
	out := make([]organization.Department, 0, len(rows))
	for _, r := range rows {
		d, err := department(r)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, nil
}

func (s *Store) CreateDepartment(ctx context.Context, name string, start organization.Date, parent organization.Opt[uuid.UUID], tz organization.Opt[string]) (organization.Department, error) {
	d, err := organization.NewDepartment(newID(), strings.TrimSpace(name), start, parent, tz)
	if err != nil {
		return organization.Department{}, err
	}
	err = s.inTx(ctx, func(q *db.Queries, publish func(events.Event, error) error) error {
		if err := q.LockDepartmentTree(ctx); err != nil {
			return fmt.Errorf("lock department tree: %w", err)
		}
		all, err := allDepartments(ctx, q)
		if err != nil {
			return err
		}
		if err := organization.ValidateTree(append(all, d)); err != nil {
			return err
		}
		axes, err := json.Marshal(d.Axes)
		if err != nil {
			return fmt.Errorf("encode department: %w", err)
		}
		if err := q.InsertDepartment(ctx, db.InsertDepartmentParams{
			ID: d.ID, Name: d.Name, StartDate: d.Start.Time(), Axes: axes, Version: d.Version,
		}); err != nil {
			return fmt.Errorf("insert department: %w", err)
		}
		return publish(departmentEvent(d))
	})
	return d, err
}

func (s *Store) GetDepartment(ctx context.Context, id uuid.UUID) (organization.Department, error) {
	row, err := db.New(s.pool).GetDepartment(ctx, id)
	if err != nil {
		return organization.Department{}, notFound("department", id, err)
	}
	return department(row)
}

func (s *Store) ListDepartments(ctx context.Context) ([]organization.Department, error) {
	return allDepartments(ctx, db.New(s.pool))
}

func (s *Store) UpdateDepartment(ctx context.Context, id uuid.UUID, version int64, change func(*organization.Department) error) (organization.Department, error) {
	var d organization.Department
	err := s.inTx(ctx, func(q *db.Queries, publish func(events.Event, error) error) error {
		if err := q.LockDepartmentTree(ctx); err != nil {
			return fmt.Errorf("lock department tree: %w", err)
		}
		all, err := allDepartments(ctx, q)
		if err != nil {
			return err
		}
		i := -1
		for j := range all {
			if all[j].ID == id {
				i = j
			}
		}
		if i < 0 {
			return fmt.Errorf("department %s: %w", id, organization.ErrNotFound)
		}
		if err := checkVersion(all[i].Version, version); err != nil {
			return err
		}
		if err := change(&all[i]); err != nil {
			return err
		}
		if err := organization.ValidateTree(all); err != nil {
			return err
		}
		d = all[i]
		d.Version++
		axes, err := json.Marshal(d.Axes)
		if err != nil {
			return fmt.Errorf("encode department: %w", err)
		}
		if err := q.UpdateDepartment(ctx, db.UpdateDepartmentParams{ID: d.ID, Name: d.Name, Axes: axes, Version: d.Version}); err != nil {
			return fmt.Errorf("update department: %w", err)
		}
		return publish(departmentEvent(d))
	})
	return d, err
}

func role(row db.Role) organization.Role {
	return organization.Role{ID: row.ID, Name: row.Name, Permissions: row.Permissions, Version: row.Version}
}

func (s *Store) CreateRole(ctx context.Context, name string, permissions []string) (organization.Role, error) {
	r, err := organization.NewRole(newID(), strings.TrimSpace(name), permissions, s.catalog)
	if err != nil {
		return organization.Role{}, err
	}
	err = s.inTx(ctx, func(q *db.Queries, publish func(events.Event, error) error) error {
		err := q.InsertRole(ctx, db.InsertRoleParams{ID: r.ID, Name: r.Name, Permissions: r.Permissions, Version: r.Version})
		if uniqueViolation(err, "roles_name_key") {
			return organization.ErrRoleNameTaken
		}
		if err != nil {
			return fmt.Errorf("insert role: %w", err)
		}
		if err := audit(ctx, q, "role", r.ID, nil, nil, roleState(r)); err != nil {
			return err
		}
		return publish(RoleEvent(r))
	})
	return r, err
}

func (s *Store) GetRole(ctx context.Context, id uuid.UUID) (organization.Role, error) {
	row, err := db.New(s.pool).GetRole(ctx, id)
	if err != nil {
		return organization.Role{}, notFound("role", id, err)
	}
	return role(row), nil
}

func (s *Store) UpdateRole(ctx context.Context, id uuid.UUID, version int64, name string, permissions []string) (organization.Role, error) {
	var r organization.Role
	err := s.inTx(ctx, func(q *db.Queries, publish func(events.Event, error) error) error {
		row, err := q.LockRole(ctx, id)
		if err != nil {
			return notFound("role", id, err)
		}
		if err := checkVersion(row.Version, version); err != nil {
			return err
		}
		r = role(row)
		previous := roleState(r)
		if err := r.Set(strings.TrimSpace(name), permissions, s.catalog); err != nil {
			return err
		}
		r.Version++
		err = q.UpdateRole(ctx, db.UpdateRoleParams{ID: r.ID, Name: r.Name, Permissions: r.Permissions, Version: r.Version})
		if uniqueViolation(err, "roles_name_key") {
			return organization.ErrRoleNameTaken
		}
		if err != nil {
			return fmt.Errorf("update role: %w", err)
		}
		if err := audit(ctx, q, "role", r.ID, nil, previous, roleState(r)); err != nil {
			return err
		}
		return publish(RoleEvent(r))
	})
	return r, err
}

func (s *Store) DeleteRole(ctx context.Context, id uuid.UUID, version int64) error {
	return s.inTx(ctx, func(q *db.Queries, publish func(events.Event, error) error) error {
		row, err := q.LockRole(ctx, id)
		if err != nil {
			return notFound("role", id, err)
		}
		if err := checkVersion(row.Version, version); err != nil {
			return err
		}
		used, err := q.RoleInUse(ctx, id)
		if err != nil {
			return fmt.Errorf("check role %s use: %w", id, err)
		}
		if used {
			return organization.ErrRoleInUse
		}
		if err := q.DeleteRole(ctx, id); err != nil {
			return fmt.Errorf("delete role: %w", err)
		}
		if err := audit(ctx, q, "role", id, nil, roleState(role(row)), nil); err != nil {
			return err
		}
		return publish(roleTombstone(id))
	})
}

func (s *Store) ListRoles(ctx context.Context, page Page) ([]organization.Role, string, error) {
	after, err := afterID(page.Cursor)
	if err != nil {
		return nil, "", err
	}
	rows, err := db.New(s.pool).ListRoles(ctx, db.ListRolesParams{AfterID: after, MaxRows: int32(page.Limit + 1)}) //nolint:gosec
	if err != nil {
		return nil, "", fmt.Errorf("list roles: %w", err)
	}
	roles := make([]organization.Role, 0, len(rows))
	for _, r := range rows {
		roles = append(roles, role(r))
	}
	items, cursor := next(roles, page.Limit, func(r organization.Role) string { return encodeCursor(r.ID.String()) })
	return items, cursor, nil
}

func roleAssignment(row db.RoleAssignment) (organization.RoleAssignment, error) {
	a := organization.RoleAssignment{ID: row.ID, EmploymentID: row.EmploymentID, PersonID: row.PersonID, RoleID: row.RoleID, Version: row.Version}
	if err := json.Unmarshal(row.Scope, &a.Scope); err != nil {
		return organization.RoleAssignment{}, fmt.Errorf("decode role assignment %s: %w", row.ID, err)
	}
	return a, nil
}

func scopeDepartmentsExist(ctx context.Context, q *db.Queries, scope organization.Scope) error {
	for _, d := range scope.Departments {
		if _, err := q.GetDepartment(ctx, d.DepartmentID); errors.Is(err, pgx.ErrNoRows) {
			return &organization.InvalidError{Reason: fmt.Sprintf("unknown department %s", d.DepartmentID)}
		} else if err != nil {
			return fmt.Errorf("load department %s: %w", d.DepartmentID, err)
		}
	}
	return nil
}

func (s *Store) CreateRoleAssignment(ctx context.Context, employmentID, roleID uuid.UUID, scope *organization.Scope) (organization.RoleAssignment, error) {
	a := organization.RoleAssignment{ID: newID(), EmploymentID: employmentID, RoleID: roleID, Version: 1}
	err := s.inTx(ctx, func(q *db.Queries, publish func(events.Event, error) error) error {
		row, err := q.GetEmployment(ctx, employmentID)
		if err != nil {
			return notFound("employment", employmentID, err)
		}
		if _, err := q.GetPerson(ctx, row.PersonID); err != nil {
			return notFound("person", row.PersonID, err)
		}
		a.PersonID = row.PersonID
		if _, err := q.LockRole(ctx, roleID); err != nil {
			return notFound("role", roleID, err)
		}
		if scope != nil {
			a.Scope = *scope
		} else {
			e, err := employment(row)
			if err != nil {
				return err
			}
			a.Scope = organization.DefaultScope(e, organization.DateOf(s.now()))
		}
		if err := scopeDepartmentsExist(ctx, q, a.Scope); err != nil {
			return err
		}
		raw, err := json.Marshal(a.Scope)
		if err != nil {
			return fmt.Errorf("encode scope: %w", err)
		}
		if err := q.InsertRoleAssignment(ctx, db.InsertRoleAssignmentParams{
			ID: a.ID, EmploymentID: a.EmploymentID, PersonID: a.PersonID, RoleID: a.RoleID, Scope: raw, Version: a.Version,
		}); err != nil {
			return fmt.Errorf("insert role assignment: %w", err)
		}
		if err := audit(ctx, q, "assignment", a.ID, &a.PersonID, nil, assignmentState(a)); err != nil {
			return err
		}
		return publish(RoleAssignmentEvent(a))
	})
	return a, err
}

func (s *Store) GetRoleAssignment(ctx context.Context, id uuid.UUID) (organization.RoleAssignment, error) {
	row, err := db.New(s.pool).GetRoleAssignment(ctx, id)
	if err != nil {
		return organization.RoleAssignment{}, notFound("role assignment", id, err)
	}
	return roleAssignment(row)
}

func (s *Store) SetRoleAssignmentScope(ctx context.Context, id uuid.UUID, version int64, scope organization.Scope) (organization.RoleAssignment, error) {
	var a organization.RoleAssignment
	err := s.inTx(ctx, func(q *db.Queries, publish func(events.Event, error) error) error {
		row, err := q.LockRoleAssignment(ctx, id)
		if err != nil {
			return notFound("role assignment", id, err)
		}
		if err := checkVersion(row.Version, version); err != nil {
			return err
		}
		if err := scopeDepartmentsExist(ctx, q, scope); err != nil {
			return err
		}
		if a, err = roleAssignment(row); err != nil {
			return err
		}
		previous := assignmentState(a)
		a.Scope = scope
		a.Version++
		raw, err := json.Marshal(a.Scope)
		if err != nil {
			return fmt.Errorf("encode scope: %w", err)
		}
		if err := q.UpdateRoleAssignment(ctx, db.UpdateRoleAssignmentParams{ID: id, Scope: raw, Version: a.Version}); err != nil {
			return fmt.Errorf("update role assignment: %w", err)
		}
		if err := audit(ctx, q, "assignment", a.ID, &a.PersonID, previous, assignmentState(a)); err != nil {
			return err
		}
		return publish(RoleAssignmentEvent(a))
	})
	return a, err
}

func (s *Store) DeleteRoleAssignment(ctx context.Context, id uuid.UUID, version int64) error {
	return s.inTx(ctx, func(q *db.Queries, publish func(events.Event, error) error) error {
		row, err := q.LockRoleAssignment(ctx, id)
		if err != nil {
			return notFound("role assignment", id, err)
		}
		if err := checkVersion(row.Version, version); err != nil {
			return err
		}
		gone, err := roleAssignment(row)
		if err != nil {
			return err
		}
		if err := audit(ctx, q, "assignment", id, &gone.PersonID, assignmentState(gone), nil); err != nil {
			return err
		}
		if err := q.DeleteRoleAssignment(ctx, id); err != nil {
			return fmt.Errorf("delete role assignment: %w", err)
		}
		return publish(roleAssignmentTombstone(id))
	})
}

type RoleAssignmentFilter struct {
	EmploymentID *uuid.UUID
	RoleID       *uuid.UUID
}

func (s *Store) ListRoleAssignments(ctx context.Context, f RoleAssignmentFilter, page Page) ([]organization.RoleAssignment, string, error) {
	after, err := afterID(page.Cursor)
	if err != nil {
		return nil, "", err
	}
	rows, err := db.New(s.pool).ListRoleAssignments(ctx, db.ListRoleAssignmentsParams{
		EmploymentID: f.EmploymentID, RoleID: f.RoleID, AfterID: after, MaxRows: int32(page.Limit + 1), //nolint:gosec
	})
	if err != nil {
		return nil, "", fmt.Errorf("list role assignments: %w", err)
	}
	all := make([]organization.RoleAssignment, 0, len(rows))
	for _, r := range rows {
		a, err := roleAssignment(r)
		if err != nil {
			return nil, "", err
		}
		all = append(all, a)
	}
	items, cursor := next(all, page.Limit, func(a organization.RoleAssignment) string { return encodeCursor(a.ID.String()) })
	return items, cursor, nil
}

func holidaysFrom(row db.Holiday) (organization.Holidays, error) {
	h := organization.Holidays{Year: int(row.Year), Version: row.Version}
	if err := json.Unmarshal(row.Days, &h.Days); err != nil {
		return organization.Holidays{}, fmt.Errorf("decode holidays %d: %w", row.Year, err)
	}
	for i := range h.Days {
		if h.Days[i].Source == "" {
			h.Days[i].Source = organization.HolidayGenerated
		}
	}
	return h, nil
}

func ensureHolidays(ctx context.Context, q *db.Queries, year int, publish func(events.Event, error) error) (organization.Holidays, error) {
	days, err := organization.PolishHolidays(year)
	if err != nil {
		return organization.Holidays{}, err
	}
	h := organization.Holidays{Year: year, Days: days, Version: 1}
	raw, err := json.Marshal(h.Days)
	if err != nil {
		return organization.Holidays{}, fmt.Errorf("encode holidays: %w", err)
	}
	inserted, err := q.InsertHolidays(ctx, db.InsertHolidaysParams{Year: int32(year), Days: raw, Version: 1}) //nolint:gosec
	if err != nil {
		return organization.Holidays{}, fmt.Errorf("insert holidays %d: %w", year, err)
	}
	if inserted == 1 {
		if err := publish(holidaysEvent(h)); err != nil {
			return organization.Holidays{}, err
		}
	}
	row, err := q.LockHolidays(ctx, int32(year)) //nolint:gosec
	if err != nil {
		return organization.Holidays{}, fmt.Errorf("load holidays %d: %w", year, err)
	}
	return holidaysFrom(row)
}

func (s *Store) EnsureUpcomingHolidays(ctx context.Context) error {
	return s.inTx(ctx, func(q *db.Queries, publish func(events.Event, error) error) error {
		all, err := allDepartments(ctx, q)
		if err != nil {
			return err
		}
		year := organization.RootToday(all, s.now()).Year()
		for _, y := range []int{year, year + 1} {
			if _, err := ensureHolidays(ctx, q, y, publish); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) GetHolidays(ctx context.Context, year int) (organization.Holidays, error) {
	var h organization.Holidays
	err := s.inTx(ctx, func(q *db.Queries, publish func(events.Event, error) error) error {
		var err error
		h, err = ensureHolidays(ctx, q, year, publish)
		return err
	})
	return h, err
}

func (s *Store) SetHolidays(ctx context.Context, year int, version int64, days []organization.Holiday, mayEditPast bool) (organization.Holidays, error) {
	days, err := organization.CheckHolidays(year, days)
	if err != nil {
		return organization.Holidays{}, err
	}
	var h organization.Holidays
	err = s.inTx(ctx, func(q *db.Queries, publish func(events.Event, error) error) error {
		current, err := ensureHolidays(ctx, q, year, publish)
		if err != nil {
			return err
		}
		if err := checkVersion(current.Version, version); err != nil {
			return err
		}
		days, changed := organization.ReconcileHolidays(current.Days, days)
		if len(changed) > 0 && !mayEditPast {
			all, err := allDepartments(ctx, q)
			if err != nil {
				return err
			}
			if changed[0] < organization.RootToday(all, s.now()) {
				return organization.ErrEditPastForbidden
			}
		}
		h = organization.Holidays{Year: year, Days: days, Version: current.Version + 1}
		raw, err := json.Marshal(h.Days)
		if err != nil {
			return fmt.Errorf("encode holidays: %w", err)
		}
		if err := q.UpdateHolidays(ctx, db.UpdateHolidaysParams{Year: int32(year), Days: raw, Version: h.Version}); err != nil { //nolint:gosec
			return fmt.Errorf("update holidays %d: %w", year, err)
		}
		return publish(holidaysEvent(h))
	})
	return h, err
}
