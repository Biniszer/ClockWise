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
	"github.com/Biniszer/clockwise/services/absences/gen/db"
	"github.com/Biniszer/clockwise/services/absences/internal/absences"
)

const (
	PermissionApprove     = "absence.approve"
	PermissionEnter       = "absence.enter"
	PermissionConfigure   = "absence.type.configure"
	PermissionEntitlement = "leave_entitlement.manage"
)

var (
	ErrForbidden         = errors.New("forbidden")
	ErrOwnRequest        = errors.New("own request")
	ErrNotForEmployees   = errors.New("type not for employee requests")
	ErrUnknownEmployment = errors.New("unknown employment")
	ErrUnknownDepartment = errors.New("unknown department")
	ErrUnknownType       = errors.New("unknown absence type")
	ErrUnknownAbsence    = errors.New("unknown absence")
	ErrInvalidState      = errors.New("invalid state")
	ErrReasonRequired    = errors.New("reason required")
)

type BlockedError struct{ Code string }

func (e *BlockedError) Error() string { return "blocked: " + e.Code }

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

func lockEmployments(ctx context.Context, tx pgx.Tx, ids []uuid.UUID) error {
	sorted := slices.Clone(ids)
	slices.SortFunc(sorted, func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) })
	for _, id := range slices.Compact(sorted) {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('absences:employment:' || $1::text, 0))`, id); err != nil {
			return fmt.Errorf("lock employment %s: %w", id, err)
		}
	}
	return nil
}

func employmentOf(row db.EmploymentsCopy) (absences.Employment, error) {
	e := absences.Employment{ID: row.ID, Person: row.PersonID, Start: row.StartDate, End: row.EndDate}
	for _, f := range []struct {
		raw []byte
		v   any
	}{{row.Department, &e.Department}, {row.Fte, &e.Fte}, {row.Norm, &e.Norm}} {
		if err := json.Unmarshal(f.raw, f.v); err != nil {
			return absences.Employment{}, fmt.Errorf("employment %s: %w", row.ID, err)
		}
	}
	return e, nil
}

type world struct {
	zones       *absences.Zones
	departments []absences.Department
}

func loadWorld(ctx context.Context, q *db.Queries) (world, error) {
	rows, err := q.AllDepartments(ctx)
	if err != nil {
		return world{}, fmt.Errorf("load departments: %w", err)
	}
	var w world
	for _, r := range rows {
		d := absences.Department{ID: r.ID}
		if err := json.Unmarshal(r.Parent, &d.Parent); err != nil {
			return world{}, fmt.Errorf("department %s parent: %w", r.ID, err)
		}
		if err := json.Unmarshal(r.TimeZone, &d.TimeZone); err != nil {
			return world{}, fmt.Errorf("department %s time zone: %w", r.ID, err)
		}
		w.departments = append(w.departments, d)
	}
	w.zones = absences.NewZones(w.departments)
	return w, nil
}

type access struct {
	actor       uuid.UUID
	today       time.Time
	departments []scope.Department
	own         []scope.Employment
	grants      []scope.Grant
}

func scopeEmployment(e absences.Employment) scope.Employment {
	out := scope.Employment{ID: e.ID, Person: e.Person, Start: e.Start, End: e.End}
	for _, d := range e.Department {
		out.Department = append(out.Department, scope.Entry[uuid.UUID]{From: d.From, Value: d.Value})
	}
	return out
}

func (s *Store) access(ctx context.Context, q *db.Queries, w world, actor uuid.UUID) (access, error) {
	a := access{actor: actor, today: absences.Date(s.now())}
	for _, d := range w.departments {
		sd := scope.Department{ID: d.ID}
		for _, p := range d.Parent {
			sd.Parent = append(sd.Parent, scope.Entry[*uuid.UUID]{From: p.From, Value: p.Value})
		}
		a.departments = append(a.departments, sd)
	}
	rows, err := q.EmploymentsOfPerson(ctx, actor)
	if err != nil {
		return access{}, fmt.Errorf("load actor employments: %w", err)
	}
	for _, r := range rows {
		e, err := employmentOf(r)
		if err != nil {
			return access{}, err
		}
		a.own = append(a.own, scopeEmployment(e))
	}
	grants, err := q.GrantsOfPerson(ctx, actor)
	if err != nil {
		return access{}, fmt.Errorf("load actor grants: %w", err)
	}
	for _, g := range grants {
		var sc scope.Scope
		if err := json.Unmarshal(g.Scope, &sc); err != nil {
			return access{}, fmt.Errorf("decode scope: %w", err)
		}
		a.grants = append(a.grants, scope.Grant{Employment: g.EmploymentID, Permissions: g.Permissions, Scope: sc})
	}
	return a, nil
}

func (a access) covers(permission string, e absences.Employment, day time.Time) bool {
	m := scope.New(a.departments, append(slices.Clone(a.own), scopeEmployment(e)), a.grants, a.today)
	return m.CoversDay(a.actor, permission, e.ID, e.Within(day))
}

func (a access) anywhere(permission string) bool {
	m := scope.New(a.departments, a.own, a.grants, a.today)
	all, ids := m.Departments(a.actor, permission, a.today)
	return all || len(ids) > 0
}

func (a access) department(permission string, department uuid.UUID) bool {
	all, ids := scope.New(a.departments, a.own, a.grants, a.today).Departments(a.actor, permission, a.today)
	return all || slices.Contains(ids, department)
}

func typeOf(row db.AbsenceType) (absences.Type, error) {
	t := absences.Type{ID: row.ID, Name: row.Name, Behaviour: absences.Behaviour(row.Behaviour), EmployeeRequest: row.EmployeeRequest,
		Active: row.Active, Limit: absences.LimitKind(row.LimitKind)}
	if err := json.Unmarshal(row.LimitParams, &t.Params); err != nil {
		return absences.Type{}, fmt.Errorf("type %s params: %w", row.ID, err)
	}
	return t, nil
}

func allTypes(ctx context.Context, q *db.Queries) (map[uuid.UUID]absences.Type, error) {
	rows, err := q.ListTypes(ctx)
	if err != nil {
		return nil, fmt.Errorf("load types: %w", err)
	}
	out := make(map[uuid.UUID]absences.Type, len(rows))
	for _, r := range rows {
		t, err := typeOf(r)
		if err != nil {
			return nil, err
		}
		out[t.ID] = t
	}
	return out, nil
}

func absenceOf(r db.Absence) absences.Absence {
	a := absences.Absence{ID: r.ID, Employment: r.EmploymentID, Person: r.PersonID, Type: r.TypeID, From: r.FromDate, To: r.ToDate,
		Start: r.StartTime, End: r.EndTime, ForDate: r.ForDate, State: absences.State(r.State)}
	if r.Unit != nil {
		u := absences.Unit(*r.Unit)
		a.Unit = &u
	}
	return a
}

func (s *Store) evaluation(ctx context.Context, q *db.Queries, w world, e absences.Employment, from, to time.Time) (absences.Context, []db.Absence, error) {
	types, err := allTypes(ctx, q)
	if err != nil {
		return absences.Context{}, nil, err
	}
	since := time.Date(from.Year()-2, 1, 1, 0, 0, 0, 0, time.UTC)
	until := time.Date(to.Year(), 12, 31, 0, 0, 0, 0, time.UTC)
	rows, err := q.AbsencesOfEmployment(ctx, db.AbsencesOfEmploymentParams{EmploymentID: e.ID, Since: since, Until: until})
	if err != nil {
		return absences.Context{}, nil, fmt.Errorf("load absences: %w", err)
	}
	c := absences.Context{Employment: e, Types: types, Entitlements: map[int]absences.Entitlement{}, HistoryFrom: since.Year(),
		Calendar: absences.Calendar{Plans: map[absences.Key]int{}, Holidays: map[time.Time]bool{}, Zones: w.zones}}
	for _, r := range rows {
		c.Others = append(c.Others, absenceOf(r))
	}
	ents, err := q.EntitlementsOf(ctx, e.ID)
	if err != nil {
		return absences.Context{}, nil, fmt.Errorf("load entitlements: %w", err)
	}
	for _, en := range ents {
		c.Entitlements[int(en.Year)] = absences.Entitlement{Days: int(en.Days), CarriedOver: intPtr(en.CarriedOverMinutes),
			UsedOutside: int(en.UsedOutsideMinutes), OnDemandOutside: int(en.OnDemandUsedOutside)}
	}
	bank, err := q.TimeBankOf(ctx, e.ID)
	if err != nil {
		return absences.Context{}, nil, fmt.Errorf("load time bank: %w", err)
	}
	for _, b := range bank {
		c.Bank = &absences.Bank{Minutes: int(b.BalanceMinutes), AsOf: b.AsOf}
	}
	plans, err := q.PlansOfEmployment(ctx, db.PlansOfEmploymentParams{EmploymentID: e.ID, Since: since, Until: until})
	if err != nil {
		return absences.Context{}, nil, fmt.Errorf("load plans: %w", err)
	}
	for _, p := range plans {
		var minutes map[string]int
		if err := json.Unmarshal(p.Minutes, &minutes); err != nil {
			return absences.Context{}, nil, fmt.Errorf("plan %s: %w", p.EmploymentID, err)
		}
		for day, m := range minutes {
			d, err := time.Parse(time.DateOnly, day)
			if err != nil {
				return absences.Context{}, nil, err
			}
			c.Calendar.Plans[absences.Key{Employment: e.ID, Date: d}] = m
		}
	}
	hols, err := q.HolidaysBetween(ctx, db.HolidaysBetweenParams{FirstYear: int32(since.Year()), LastYear: int32(until.Year())}) //nolint:gosec
	if err != nil {
		return absences.Context{}, nil, fmt.Errorf("load holidays: %w", err)
	}
	for _, h := range hols {
		for _, d := range h.Dates {
			c.Calendar.Holidays[absences.Date(d)] = true
		}
	}
	return c, rows, nil
}

func intPtr(v *int32) *int {
	if v == nil {
		return nil
	}
	n := int(*v)
	return &n
}
