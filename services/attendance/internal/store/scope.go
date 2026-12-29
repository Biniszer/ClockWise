package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	"github.com/Biniszer/clockwise/libs/go/infra/scope"
	"github.com/Biniszer/clockwise/services/attendance/gen/db"
	commonv1 "github.com/Biniszer/clockwise/services/attendance/gen/proto/clockwise/common/v1"
	orgv1 "github.com/Biniszer/clockwise/services/attendance/gen/proto/clockwise/organization/v1"
)

const PermissionReports = "report.run"

type entry[T any] struct {
	From  time.Time `json:"from"`
	Value T         `json:"value"`
}

func civil(d *commonv1.Date) time.Time {
	if d == nil {
		return time.Time{}
	}
	return time.Date(int(d.Year), time.Month(d.Month), int(d.Day), 0, 0, 0, 0, time.UTC)
}

func department(ctx context.Context, _ pgx.Tx, q *db.Queries, id uuid.UUID, payload []byte) error {
	if payload == nil {
		return q.DeleteDepartment(ctx, id)
	}
	var m orgv1.Department
	if err := proto.Unmarshal(payload, &m); err != nil {
		return err
	}
	parents := []entry[*uuid.UUID]{}
	for _, p := range m.Parent {
		e := entry[*uuid.UUID]{From: civil(p.From)}
		if p.ParentId != nil {
			v, err := uuid.Parse(*p.ParentId)
			if err != nil {
				return err
			}
			e.Value = &v
		}
		parents = append(parents, e)
	}
	raw, err := json.Marshal(parents)
	if err != nil {
		return err
	}
	return q.UpsertDepartment(ctx, db.UpsertDepartmentParams{ID: id, Parent: raw, Version: m.Version})
}

func employment(ctx context.Context, _ pgx.Tx, q *db.Queries, id uuid.UUID, payload []byte) error {
	if payload == nil {
		return q.DeleteEmployment(ctx, id)
	}
	var m orgv1.Employment
	if err := proto.Unmarshal(payload, &m); err != nil {
		return err
	}
	person, err := uuid.Parse(m.PersonId)
	if err != nil {
		return err
	}
	axis := []entry[uuid.UUID]{}
	for _, d := range m.Department {
		v, err := uuid.Parse(d.DepartmentId)
		if err != nil {
			return err
		}
		axis = append(axis, entry[uuid.UUID]{From: civil(d.From), Value: v})
	}
	raw, err := json.Marshal(axis)
	if err != nil {
		return err
	}
	var end *time.Time
	if m.EndDate != nil {
		e := civil(m.EndDate)
		end = &e
	}
	return q.UpsertEmployment(ctx, db.UpsertEmploymentParams{ID: id, PersonID: person, StartDate: civil(m.StartDate), EndDate: end,
		Department: raw, Version: m.Version})
}

func role(ctx context.Context, _ pgx.Tx, q *db.Queries, id uuid.UUID, payload []byte) error {
	if payload == nil {
		return q.DeleteRole(ctx, id)
	}
	var m orgv1.Role
	if err := proto.Unmarshal(payload, &m); err != nil {
		return err
	}
	return q.UpsertRole(ctx, db.UpsertRoleParams{ID: id, Permissions: append([]string{}, m.Permissions...), Version: m.Version})
}

func roleAssignment(ctx context.Context, _ pgx.Tx, q *db.Queries, id uuid.UUID, payload []byte) error {
	if payload == nil {
		return q.DeleteRoleAssignment(ctx, id)
	}
	var m orgv1.RoleAssignment
	if err := proto.Unmarshal(payload, &m); err != nil {
		return err
	}
	employment, err := uuid.Parse(m.EmploymentId)
	if err != nil {
		return err
	}
	var person *uuid.UUID
	if m.PersonId != nil {
		holder, err := uuid.Parse(*m.PersonId)
		if err != nil {
			return err
		}
		person = &holder
	}
	roleID, err := uuid.Parse(m.RoleId)
	if err != nil {
		return err
	}
	sc := scope.Scope{}
	switch k := m.Scope.GetKind().(type) {
	case *orgv1.Scope_Self:
		sc.Kind = scope.Self
	case *orgv1.Scope_Organization:
		sc.Kind = scope.Organization
	case *orgv1.Scope_Departments:
		sc.Kind = scope.OfDepartments
		for _, d := range k.Departments.GetEntries() {
			id, err := uuid.Parse(d.DepartmentId)
			if err != nil {
				return err
			}
			sc.Departments = append(sc.Departments, scope.DepartmentScope{Department: id, IncludeSubtree: d.IncludeSubtree})
		}
	default:
		return fmt.Errorf("unknown scope %T", k)
	}
	raw, err := json.Marshal(sc)
	if err != nil {
		return err
	}
	return q.UpsertRoleAssignment(ctx, db.UpsertRoleAssignmentParams{ID: id, EmploymentID: employment, PersonID: person, RoleID: roleID, Scope: raw, Version: m.Version})
}

func scopeEmployment(r db.EmploymentsCopy) (scope.Employment, error) {
	var axis []entry[uuid.UUID]
	if err := json.Unmarshal(r.Department, &axis); err != nil {
		return scope.Employment{}, fmt.Errorf("employment %s departments: %w", r.ID, err)
	}
	e := scope.Employment{ID: r.ID, Person: r.PersonID, Start: r.StartDate, End: r.EndDate}
	for _, d := range axis {
		e.Department = append(e.Department, scope.Entry[uuid.UUID]{From: d.From, Value: d.Value})
	}
	return e, nil
}

type Anomaly struct {
	Event               uuid.UUID
	Person              uuid.UUID
	FirstName, LastName string
	Kind                string
	At                  time.Time
	Device              *uuid.UUID
}

type actorScope struct {
	departments []scope.Department
	mine        []scope.Employment
	grants      []scope.Grant
	today       time.Time
}

func (s *Store) actorScope(ctx context.Context, q *db.Queries, actor uuid.UUID) (actorScope, error) {
	rows, err := q.AllDepartments(ctx)
	if err != nil {
		return actorScope{}, err
	}
	var departments []scope.Department
	for _, r := range rows {
		var parents []entry[*uuid.UUID]
		if err := json.Unmarshal(r.Parent, &parents); err != nil {
			return actorScope{}, err
		}
		d := scope.Department{ID: r.ID}
		for _, p := range parents {
			d.Parent = append(d.Parent, scope.Entry[*uuid.UUID]{From: p.From, Value: p.Value})
		}
		departments = append(departments, d)
	}
	grants, err := q.GrantsOfPerson(ctx, actor)
	if err != nil {
		return actorScope{}, err
	}
	var gs []scope.Grant
	for _, g := range grants {
		var sc scope.Scope
		if err := json.Unmarshal(g.Scope, &sc); err != nil {
			return actorScope{}, err
		}
		gs = append(gs, scope.Grant{Employment: g.EmploymentID, Permissions: g.Permissions, Scope: sc})
	}
	own, err := q.EmploymentsOfPersons(ctx, []uuid.UUID{actor})
	if err != nil {
		return actorScope{}, err
	}
	var mine []scope.Employment
	for _, r := range own {
		e, err := scopeEmployment(r)
		if err != nil {
			return actorScope{}, err
		}
		mine = append(mine, e)
	}
	now := s.now().UTC()
	return actorScope{departments: departments, mine: mine, grants: gs, today: time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)}, nil
}

func (s *Store) OrganizationWide(ctx context.Context, actor uuid.UUID, permission string) (bool, error) {
	a, err := s.actorScope(ctx, db.New(s.pool), actor)
	if err != nil {
		return false, err
	}
	all, _ := scope.New(a.departments, a.mine, a.grants, a.today).Departments(actor, permission, a.today)
	return all, nil
}

func (s *Store) Anomalies(ctx context.Context, actor uuid.UUID, since, until time.Time, after *Anomaly, limit int) ([]Anomaly, error) {
	q := db.New(s.pool)
	a, err := s.actorScope(ctx, q, actor)
	if err != nil {
		return nil, err
	}
	departments, mine, gs, today := a.departments, a.mine, a.grants, a.today
	base := scope.New(departments, mine, gs, today)
	all, ids := base.Departments(actor, PermissionReports, today)
	allowed := all || len(ids) > 0
	for _, e := range mine {
		allowed = allowed || base.CoversDay(actor, PermissionReports, e.ID, today)
	}
	if !allowed {
		return nil, ErrForbidden
	}
	params := db.MultiDeviceEventsParams{Since: since, Until: until, PageSize: int32(limit)} //nolint:gosec
	if after != nil {
		params.AfterAt, params.AfterID = &after.At, &after.Event
	}
	var out []Anomaly
	for len(out) < limit {
		events, err := q.MultiDeviceEvents(ctx, params)
		if err != nil {
			return nil, err
		}
		if len(events) == 0 {
			return out, nil
		}
		persons := make([]uuid.UUID, 0, len(events))
		for _, ev := range events {
			persons = append(persons, ev.PersonID)
		}
		employments, err := q.EmploymentsOfPersons(ctx, persons)
		if err != nil {
			return nil, err
		}
		byPerson := map[uuid.UUID][]scope.Employment{}
		targets := mine
		for _, r := range employments {
			e, err := scopeEmployment(r)
			if err != nil {
				return nil, err
			}
			byPerson[e.Person] = append(byPerson[e.Person], e)
			targets = append(targets, e)
		}
		m := scope.New(departments, targets, gs, today)
		for _, ev := range events {
			day := ev.At.UTC().Truncate(24 * time.Hour)
			for _, e := range byPerson[ev.PersonID] {
				if m.CoversDay(actor, PermissionReports, e.ID, day) {
					a := Anomaly{Event: ev.ID, Person: ev.PersonID, Kind: ev.Kind, At: ev.At, Device: ev.DeviceID}
					if ev.FirstName != nil {
						a.FirstName, a.LastName = *ev.FirstName, *ev.LastName
					}
					out = append(out, a)
					break
				}
			}
			if len(out) == limit {
				return out, nil
			}
		}
		last := events[len(events)-1]
		params.AfterAt, params.AfterID = &last.At, &last.ID
	}
	return out, nil
}
