package store

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/Biniszer/clockwise/libs/go/infra/scope"
	"github.com/Biniszer/clockwise/services/reports/gen/db"
)

const (
	PermissionRun    = "report.run"
	PermissionManage = "report.template.manage"
)

type access struct {
	actor       uuid.UUID
	today       time.Time
	departments []scope.Department
	own         []scope.Employment
	grants      []scope.Grant
}

func departmentsOf(rows []db.DepartmentsCopy) ([]scope.Department, error) {
	out := make([]scope.Department, 0, len(rows))
	for _, r := range rows {
		var parents []Entry[*uuid.UUID]
		if err := json.Unmarshal(r.Parent, &parents); err != nil {
			return nil, fmt.Errorf("department %s parent: %w", r.ID, err)
		}
		d := scope.Department{ID: r.ID}
		for _, p := range parents {
			d.Parent = append(d.Parent, scope.Entry[*uuid.UUID]{From: p.From, Value: p.Value})
		}
		out = append(out, d)
	}
	return out, nil
}

func employmentOf(r db.EmploymentsCopy) (scope.Employment, error) {
	var axis []Entry[uuid.UUID]
	if err := json.Unmarshal(r.Department, &axis); err != nil {
		return scope.Employment{}, fmt.Errorf("employment %s departments: %w", r.ID, err)
	}
	e := scope.Employment{ID: r.ID, Person: r.PersonID, Start: r.StartDate, End: r.EndDate}
	for _, d := range axis {
		e.Department = append(e.Department, scope.Entry[uuid.UUID]{From: d.From, Value: d.Value})
	}
	return e, nil
}

func loadAccess(ctx context.Context, q *db.Queries, actor uuid.UUID, today time.Time) (access, error) {
	a := access{actor: actor, today: today}
	rows, err := q.AllDepartments(ctx)
	if err != nil {
		return access{}, fmt.Errorf("load departments: %w", err)
	}
	if a.departments, err = departmentsOf(rows); err != nil {
		return access{}, err
	}
	own, err := q.EmploymentsOfPerson(ctx, actor)
	if err != nil {
		return access{}, fmt.Errorf("load actor employments: %w", err)
	}
	for _, r := range own {
		e, err := employmentOf(r)
		if err != nil {
			return access{}, err
		}
		a.own = append(a.own, e)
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

func (a access) model(targets []scope.Employment) scope.Model {
	return scope.New(a.departments, append(slices.Clone(a.own), targets...), a.grants, a.today)
}

func (a access) holds(permission string) bool {
	m := a.model(nil)
	all, ids := m.Departments(a.actor, permission, a.today)
	if all || len(ids) > 0 {
		return true
	}
	for _, e := range a.own {
		if m.CoversDay(a.actor, permission, e.ID, a.today) {
			return true
		}
	}
	return false
}
