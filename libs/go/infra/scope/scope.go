package scope

import (
	"bytes"
	"slices"
	"time"

	"github.com/google/uuid"
)

type Entry[T any] struct {
	From  time.Time
	Value T
}

func at[T any](axis []Entry[T], day time.Time) (T, bool) {
	for i := len(axis) - 1; i >= 0; i-- {
		if !axis[i].From.After(day) {
			return axis[i].Value, true
		}
	}
	var zero T
	return zero, false
}

type Department struct {
	ID     uuid.UUID
	Start  time.Time
	Parent []Entry[*uuid.UUID]
}

type Employment struct {
	ID         uuid.UUID
	Person     uuid.UUID
	Start      time.Time
	End        *time.Time
	Department []Entry[uuid.UUID]
}

func (e Employment) activeOn(day time.Time) bool {
	return !day.Before(e.Start) && (e.End == nil || !day.After(*e.End))
}

type Kind string

const (
	Self          Kind = "self"
	Organization  Kind = "organization"
	OfDepartments Kind = "departments"
)

type DepartmentScope struct {
	Department     uuid.UUID
	IncludeSubtree bool
}

type Scope struct {
	Kind        Kind
	Departments []DepartmentScope
}

type Grant struct {
	Employment  uuid.UUID
	Permissions []string
	Scope       Scope
}

type Model struct {
	departments map[uuid.UUID]Department
	employments map[uuid.UUID]Employment
	grants      []Grant
	today       time.Time
}

func New(departments []Department, employments []Employment, grants []Grant, today time.Time) Model {
	m := Model{
		departments: make(map[uuid.UUID]Department, len(departments)),
		employments: make(map[uuid.UUID]Employment, len(employments)),
		grants:      grants,
		today:       today,
	}
	for _, d := range departments {
		m.departments[d.ID] = d
	}
	for _, e := range employments {
		m.employments[e.ID] = e
	}
	return m
}

func (m Model) active(actor uuid.UUID, permission string) []Grant {
	var out []Grant
	for _, g := range m.grants {
		holder, ok := m.employments[g.Employment]
		if ok && holder.Person == actor && holder.activeOn(m.today) && slices.Contains(g.Permissions, permission) {
			out = append(out, g)
		}
	}
	return out
}

func (m Model) within(department, root uuid.UUID, subtree bool, day time.Time) bool {
	if department == root {
		return true
	}
	if !subtree {
		return false
	}
	seen := map[uuid.UUID]bool{}
	for current := department; !seen[current]; {
		seen[current] = true
		d, ok := m.departments[current]
		if !ok {
			return false
		}
		parent, ok := at(d.Parent, day)
		if !ok || parent == nil {
			return false
		}
		if *parent == root {
			return true
		}
		current = *parent
	}
	return false
}

func (m Model) CoversDay(actor uuid.UUID, permission string, target uuid.UUID, day time.Time) bool {
	t, ok := m.employments[target]
	if !ok || !t.activeOn(day) {
		return false
	}
	department, hasDepartment := at(t.Department, day)
	for _, g := range m.active(actor, permission) {
		switch g.Scope.Kind {
		case Self:
			if t.Person == actor {
				return true
			}
		case Organization:
			return true
		case OfDepartments:
			for _, d := range g.Scope.Departments {
				if hasDepartment && m.within(department, d.Department, d.IncludeSubtree, day) {
					return true
				}
			}
		}
	}
	return false
}

func (m Model) CoversPeriod(actor uuid.UUID, permission string, target uuid.UUID, periodEnd time.Time) bool {
	day := periodEnd
	if m.today.Before(day) {
		day = m.today
	}
	return m.CoversDay(actor, permission, target, day)
}

func (m Model) Departments(actor uuid.UUID, permission string, day time.Time) (bool, []uuid.UUID) {
	var ids []uuid.UUID
	for _, g := range m.active(actor, permission) {
		switch g.Scope.Kind {
		case Organization:
			return true, nil
		case Self:
		case OfDepartments:
			for _, d := range g.Scope.Departments {
				for id := range m.departments {
					if m.within(id, d.Department, d.IncludeSubtree, day) && !slices.Contains(ids, id) {
						ids = append(ids, id)
					}
				}
			}
		}
	}
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
	return false, ids
}
