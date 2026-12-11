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
	roles       []uuid.UUID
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
		if a.holds(g.EmploymentID) {
			a.roles = append(a.roles, g.RoleID)
		}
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

// HoldsRole reports whether the actor has the role through an employment active today.
func (a Access) HoldsRole(role uuid.UUID) bool { return slices.Contains(a.roles, role) }

// CoversScope reports whether granting permission with scope s to target stays within the actor's own scope of that
// permission today (no escalation, brief 52): organization needs organization, self needs the target's employment,
// departments need every department the scope reaches.
func (a Access) CoversScope(permission string, s organization.Scope, target organization.Employment) bool {
	all, ids := a.Departments(permission, a.today)
	switch {
	case all:
		return true
	case s.Kind == organization.ScopeOrganization:
		return false
	case s.Kind == organization.ScopeSelf:
		return a.Covers(permission, target, a.today)
	}
	for _, id := range reach(a.departments, s.Departments, a.today) {
		if !slices.Contains(ids, id) {
			return false
		}
	}
	return true
}

// reach lists the departments a departments scope covers on day — the scope library answers it for a probe grant.
func reach(departments []scope.Department, entries []organization.DepartmentScope, day organization.Date) []uuid.UUID {
	t := day.Time()
	probe := scope.Employment{ID: uuid.New(), Person: uuid.New(), Start: t}
	grant := scope.Grant{Employment: probe.ID, Permissions: []string{"probe"}, Scope: scope.Scope{Kind: scope.OfDepartments}}
	for _, d := range entries {
		grant.Scope.Departments = append(grant.Scope.Departments, scope.DepartmentScope{Department: d.DepartmentID, IncludeSubtree: d.IncludeSubtree})
	}
	_, ids := scope.New(departments, []scope.Employment{probe}, []scope.Grant{grant}, t).Departments(probe.Person, "probe", t)
	return ids
}

type DepartmentAccess struct {
	AssignmentID    uuid.UUID
	EmploymentID    uuid.UUID
	PersonID        uuid.UUID
	RoleID          uuid.UUID
	Permissions     []string
	Via             string // direct | ancestor | organization
	ViaDepartmentID *uuid.UUID
}

// DepartmentAccess lists the role assignments whose scope covers the department on day (tree of that day), held
// through employments active today (assignments have no history, D-021); permission narrows to roles with it.
func (s *Store) DepartmentAccess(ctx context.Context, department uuid.UUID, day organization.Date, permission string) ([]DepartmentAccess, error) {
	q := db.New(s.pool)
	if _, err := q.GetDepartment(ctx, department); err != nil {
		return nil, notFound("department", department, err)
	}
	all, err := allDepartments(ctx, q)
	if err != nil {
		return nil, err
	}
	tree := make([]scope.Department, 0, len(all))
	for _, d := range all {
		tree = append(tree, scopeDepartment(d))
	}
	rows, err := q.AllGrants(ctx)
	if err != nil {
		return nil, fmt.Errorf("list grants: %w", err)
	}
	today := s.now()
	out := []DepartmentAccess{}
	for _, g := range rows {
		if g.StartDate.After(today) || g.EndDate != nil && g.EndDate.Before(organization.DateOf(today).Time()) {
			continue
		}
		if permission != "" && !slices.Contains(g.Permissions, permission) {
			continue
		}
		var sc organization.Scope
		if err := json.Unmarshal(g.Scope, &sc); err != nil {
			return nil, fmt.Errorf("decode scope: %w", err)
		}
		a := DepartmentAccess{AssignmentID: g.ID, EmploymentID: g.EmploymentID, PersonID: g.PersonID, RoleID: g.RoleID, Permissions: g.Permissions}
		switch sc.Kind {
		case organization.ScopeSelf: // covers only the holder's own data, not a department
		case organization.ScopeOrganization:
			a.Via = "organization"
		case organization.ScopeDepartments:
			for _, d := range sc.Departments {
				if d.DepartmentID == department {
					a.Via, a.ViaDepartmentID = "direct", &d.DepartmentID
					break
				}
				if a.Via == "" && slices.Contains(reach(tree, []organization.DepartmentScope{d}, day), department) {
					a.Via, a.ViaDepartmentID = "ancestor", &d.DepartmentID
				}
			}
		}
		if a.Via != "" {
			out = append(out, a)
		}
	}
	return out, nil
}
