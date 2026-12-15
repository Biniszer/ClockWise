package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Biniszer/clockwise/libs/go/infra/auth"
	"github.com/Biniszer/clockwise/libs/go/infra/scope"
	"github.com/Biniszer/clockwise/services/schedules/gen/db"
	"github.com/Biniszer/clockwise/services/schedules/internal/schedules"
)

const (
	PermissionEdit     = "schedule.edit"
	PermissionPublish  = "schedule.publish"
	PermissionEditPast = "schedule.edit_past"
	MaxRangeDays       = 62
)

var (
	ErrForbidden         = errors.New("forbidden")
	ErrPastDay           = errors.New("past day")
	ErrUnknownEmployment = errors.New("unknown employment")
	ErrUnknownDepartment = errors.New("unknown department")
	ErrRange             = errors.New("invalid range")
)

type DayError struct {
	Index int
	Err   *schedules.InvalidDayError
}

func (e *DayError) Error() string { return fmt.Sprintf("day %d: %v", e.Index, e.Err) }

type CollisionError struct{ Warnings []schedules.Warning }

func (e *CollisionError) Error() string { return fmt.Sprintf("%d collisions", len(e.Warnings)) }

type WarningsError struct{ Warnings []schedules.Warning }

func (e *WarningsError) Error() string {
	return fmt.Sprintf("%d warnings not accepted", len(e.Warnings))
}

type Store struct {
	pool *pgxpool.Pool
	now  func() time.Time
}

func New(pool *pgxpool.Pool, now func() time.Time) *Store {
	return &Store{pool: pool, now: now}
}

func (s *Store) PersonBySubject(ctx context.Context, subject string) (uuid.UUID, bool, error) {
	rows, err := db.New(s.pool).PersonBySubject(ctx, subject)
	if err != nil {
		return uuid.Nil, false, fmt.Errorf("identity of %q: %w", subject, err)
	}
	if len(rows) != 1 {
		return uuid.Nil, false, nil
	}
	if rows[0].Blocked {
		return rows[0].PersonID, true, auth.ErrBlocked
	}
	return rows[0].PersonID, true, nil
}

func (s *Store) inTx(ctx context.Context, fn func(tx pgx.Tx, q *db.Queries) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := fn(tx, db.New(tx)); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

func lockPersons(ctx context.Context, tx pgx.Tx, persons []uuid.UUID) error {
	sorted := slices.Clone(persons)
	slices.SortFunc(sorted, func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) })
	for _, p := range slices.Compact(sorted) {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('schedules:person:' || $1::text, 0))`, p); err != nil {
			return fmt.Errorf("lock person %s: %w", p, err)
		}
	}
	return nil
}

func employmentOf(row db.EmploymentsCopy) (schedules.Employment, error) {
	e := schedules.Employment{ID: row.ID, Person: row.PersonID, Start: row.StartDate, End: row.EndDate}
	if err := json.Unmarshal(row.Department, &e.Department); err != nil {
		return schedules.Employment{}, fmt.Errorf("employment %s department: %w", row.ID, err)
	}
	return e, nil
}

func employmentsOf(rows []db.EmploymentsCopy) (map[uuid.UUID]schedules.Employment, error) {
	out := make(map[uuid.UUID]schedules.Employment, len(rows))
	for _, r := range rows {
		e, err := employmentOf(r)
		if err != nil {
			return nil, err
		}
		out[e.ID] = e
	}
	return out, nil
}

func departmentOf(row db.DepartmentsCopy) (schedules.Department, error) {
	d := schedules.Department{ID: row.ID}
	if err := json.Unmarshal(row.Parent, &d.Parent); err != nil {
		return schedules.Department{}, fmt.Errorf("department %s parent: %w", row.ID, err)
	}
	if err := json.Unmarshal(row.TimeZone, &d.TimeZone); err != nil {
		return schedules.Department{}, fmt.Errorf("department %s time zone: %w", row.ID, err)
	}
	return d, nil
}

type world struct {
	zones       *schedules.Zones
	departments []schedules.Department
	ids         map[uuid.UUID]bool
}

func loadWorld(ctx context.Context, q *db.Queries) (world, error) {
	rows, err := q.AllDepartments(ctx)
	if err != nil {
		return world{}, fmt.Errorf("load departments: %w", err)
	}
	w := world{ids: make(map[uuid.UUID]bool, len(rows))}
	for _, r := range rows {
		d, err := departmentOf(r)
		if err != nil {
			return world{}, err
		}
		w.departments = append(w.departments, d)
		w.ids[d.ID] = true
	}
	w.zones = schedules.NewZones(w.departments)
	return w, nil
}

type Access struct {
	actor       uuid.UUID
	today       time.Time
	departments []scope.Department
	own         []scope.Employment
	grants      []scope.Grant
}

func scopeEmployment(e schedules.Employment) scope.Employment {
	out := scope.Employment{ID: e.ID, Person: e.Person, Start: e.Start, End: e.End}
	for _, d := range e.Department {
		out.Department = append(out.Department, scope.Entry[uuid.UUID]{From: d.From, Value: d.Value})
	}
	return out
}

func (s *Store) access(ctx context.Context, q *db.Queries, w world, actor uuid.UUID) (Access, error) {
	a := Access{actor: actor, today: schedules.Date(s.now())}
	for _, d := range w.departments {
		sd := scope.Department{ID: d.ID}
		for _, p := range d.Parent {
			sd.Parent = append(sd.Parent, scope.Entry[*uuid.UUID]{From: p.From, Value: p.Value})
		}
		a.departments = append(a.departments, sd)
	}
	rows, err := q.EmploymentsOfPerson(ctx, actor)
	if err != nil {
		return Access{}, fmt.Errorf("load actor employments: %w", err)
	}
	own, err := employmentsOf(rows)
	if err != nil {
		return Access{}, err
	}
	for _, e := range own {
		a.own = append(a.own, scopeEmployment(e))
	}
	grants, err := q.GrantsOfPerson(ctx, actor)
	if err != nil {
		return Access{}, fmt.Errorf("load actor grants: %w", err)
	}
	for _, g := range grants {
		var sc scope.Scope
		if err := json.Unmarshal(g.Scope, &sc); err != nil {
			return Access{}, fmt.Errorf("decode scope: %w", err)
		}
		a.grants = append(a.grants, scope.Grant{Employment: g.EmploymentID, Permissions: g.Permissions, Scope: sc})
	}
	return a, nil
}

type checker struct {
	actor uuid.UUID
	model scope.Model
}

func (a Access) checker(targets map[uuid.UUID]schedules.Employment) checker {
	employments := slices.Clone(a.own)
	for _, e := range targets {
		employments = append(employments, scopeEmployment(e))
	}
	return checker{actor: a.actor, model: scope.New(a.departments, employments, a.grants, a.today)}
}

func (c checker) covers(permission string, employment uuid.UUID, day time.Time) bool {
	return c.model.CoversDay(c.actor, permission, employment, day)
}

func (a Access) department(permission string, department uuid.UUID) bool {
	all, ids := scope.New(a.departments, a.own, a.grants, a.today).Departments(a.actor, permission, a.today)
	return all || slices.Contains(ids, department)
}

func days(from, to time.Time) ([]time.Time, error) {
	from, to = schedules.Date(from), schedules.Date(to)
	if to.Before(from) || to.Sub(from) >= MaxRangeDays*24*time.Hour {
		return nil, fmt.Errorf("%w: %s..%s (at most %d days)", ErrRange, from.Format(time.DateOnly), to.Format(time.DateOnly), MaxRangeDays)
	}
	var out []time.Time
	for d := from; !d.After(to); d = d.AddDate(0, 0, 1) {
		out = append(out, d)
	}
	return out, nil
}

func (s *Store) past(loc *time.Location, day time.Time) bool {
	return day.Before(schedules.Date(s.now().In(loc)))
}
