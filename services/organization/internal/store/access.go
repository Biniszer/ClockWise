package store

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/Biniszer/clockwise/libs/go/infra/scope"
	"github.com/Biniszer/clockwise/services/organization/gen/db"
	"github.com/Biniszer/clockwise/services/organization/internal/organization"
)

type Access struct {
	Actor       uuid.UUID
	today       organization.Date
	departments []scope.Department
	own         []scope.Employment
	grants      []scope.Grant
}

func scopeDepartment(d organization.Department) scope.Department {
	out := scope.Department{ID: d.ID, Start: d.Start.Time()}
	for _, p := range d.Axes.Parent {
		out.Parent = append(out.Parent, scope.Entry[*uuid.UUID]{From: p.From.Time(), Value: p.Value.Ptr()})
	}
	return out
}

func scopeEmployment(e organization.Employment) scope.Employment {
	out := scope.Employment{ID: e.ID, Person: e.PersonID, Start: e.Start.Time()}
	if e.End.Valid {
		end := e.End.Value.Time()
		out.End = &end
	}
	for _, d := range e.Axes.Department {
		out.Department = append(out.Department, scope.Entry[uuid.UUID]{From: d.From.Time(), Value: d.Value})
	}
	return out
}

func (s *Store) Access(ctx context.Context, actor uuid.UUID) (Access, error) {
	q := db.New(s.pool)
	a := Access{Actor: actor, today: organization.DateOf(s.now())}
	departments, err := allDepartments(ctx, q)
	if err != nil {
		return Access{}, err
	}
	for _, d := range departments {
		a.departments = append(a.departments, scopeDepartment(d))
	}
	rows, err := q.EmploymentsOfPerson(ctx, actor)
	if err != nil {
		return Access{}, fmt.Errorf("load actor employments: %w", err)
	}
	own, err := employments(rows)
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
		var sc organization.Scope
		if err := json.Unmarshal(g.Scope, &sc); err != nil {
			return Access{}, fmt.Errorf("decode scope: %w", err)
		}
		grant := scope.Grant{Employment: g.EmploymentID, Permissions: g.Permissions, Scope: scope.Scope{Kind: scope.Kind(sc.Kind)}}
		for _, d := range sc.Departments {
			grant.Scope.Departments = append(grant.Scope.Departments, scope.DepartmentScope{Department: d.DepartmentID, IncludeSubtree: d.IncludeSubtree})
		}
		a.grants = append(a.grants, grant)
	}
	return a, nil
}

func (a Access) model(targets ...organization.Employment) scope.Model {
	employments := slices.Clone(a.own)
	for _, t := range targets {
		employments = append(employments, scopeEmployment(t))
	}
	return scope.New(a.departments, employments, a.grants, a.today.Time())
}

func (a Access) Covers(permission string, target organization.Employment, day organization.Date) bool {
	return a.model(target).CoversDay(a.Actor, permission, target.ID, day.Time())
}

func (a Access) Departments(permission string, day organization.Date) (bool, []uuid.UUID) {
	return a.model().Departments(a.Actor, permission, day.Time())
}

func (a Access) Anywhere(permission string) bool {
	all, ids := a.Departments(permission, a.today)
	if all || len(ids) > 0 {
		return true
	}
	for _, g := range a.grants {
		if slices.Contains(g.Permissions, permission) && g.Scope.Kind == scope.Self && a.holds(g.Employment) {
			return true
		}
	}
	return false
}

func (a Access) holds(employment uuid.UUID) bool {
	for _, e := range a.own {
		if e.ID == employment && !a.today.Time().Before(e.Start) && (e.End == nil || !a.today.Time().After(*e.End)) {
			return true
		}
	}
	return false
}

func (a Access) Organization(permission string) bool {
	all, _ := a.Departments(permission, a.today)
	return all
}

func (a Access) Today() organization.Date { return a.today }

func (s *Store) CoversPerson(ctx context.Context, a Access, person uuid.UUID, permissions ...string) (bool, error) {
	rows, err := db.New(s.pool).EmploymentsOfPerson(ctx, person)
	if err != nil {
		return false, fmt.Errorf("load employments of %s: %w", person, err)
	}
	all, err := employments(rows)
	if err != nil {
		return false, err
	}
	for _, p := range permissions {
		if len(all) == 0 && a.Anywhere(p) {
			return true, nil
		}
		for _, e := range all {
			if a.Covers(p, e, a.today) {
				return true, nil
			}
		}
	}
	return false, nil
}

type Visibility struct {
	All               bool
	Departments       []uuid.UUID
	IncludeUnemployed bool
	Actor             uuid.UUID
	Today             time.Time
}

func (a Access) Visibility(day organization.Date, permissions ...string) Visibility {
	v := Visibility{Actor: a.Actor, Today: day.Time()}
	for _, p := range permissions {
		all, ids := a.Departments(p, day)
		v.All = v.All || all
		for _, id := range ids {
			if !slices.Contains(v.Departments, id) {
				v.Departments = append(v.Departments, id)
			}
		}
		v.IncludeUnemployed = v.IncludeUnemployed || a.Anywhere(p)
	}
	if v.Departments == nil {
		v.Departments = []uuid.UUID{}
	}
	return v
}

func (a Access) Permissions() []string {
	out := []string{}
	for _, g := range a.grants {
		if a.holds(g.Employment) {
			out = append(out, g.Permissions...)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
