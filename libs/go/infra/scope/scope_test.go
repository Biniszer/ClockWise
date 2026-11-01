package scope

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
)

type day struct{ time.Time }

func (d *day) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	t, err := time.Parse(time.DateOnly, s)
	d.Time = t
	return err
}

type entry[T any] struct {
	From  day `json:"from"`
	Value T   `json:"value"`
}

func entries[T any](in []entry[T]) []Entry[T] {
	out := make([]Entry[T], 0, len(in))
	for _, e := range in {
		out = append(out, Entry[T]{From: e.From.Time, Value: e.Value})
	}
	return out
}

type fixture struct {
	Today       day `json:"today"`
	Departments []struct {
		ID     uuid.UUID           `json:"id"`
		Start  day                 `json:"start"`
		Parent []entry[*uuid.UUID] `json:"parent"`
	} `json:"departments"`
	Employments []struct {
		ID         uuid.UUID          `json:"id"`
		Person     uuid.UUID          `json:"person"`
		Start      day                `json:"start"`
		End        *day               `json:"end"`
		Department []entry[uuid.UUID] `json:"department"`
	} `json:"employments"`
	Roles  map[string][]string `json:"roles"`
	Grants []struct {
		Employment uuid.UUID `json:"employment"`
		Role       string    `json:"role"`
		Scope      struct {
			Kind        Kind `json:"kind"`
			Departments []struct {
				DepartmentID   uuid.UUID `json:"departmentId"`
				IncludeSubtree bool      `json:"includeSubtree"`
			} `json:"departments"`
		} `json:"scope"`
	} `json:"grants"`
	Cases []struct {
		Name       string    `json:"name"`
		Actor      uuid.UUID `json:"actor"`
		Permission string    `json:"permission"`
		Target     uuid.UUID `json:"target"`
		Day        *day      `json:"day"`
		PeriodEnd  *day      `json:"periodEnd"`
		Expected   bool      `json:"expected"`
	} `json:"cases"`
	DepartmentCases []struct {
		Name        string      `json:"name"`
		Actor       uuid.UUID   `json:"actor"`
		Permission  string      `json:"permission"`
		Day         day         `json:"day"`
		All         bool        `json:"all"`
		Departments []uuid.UUID `json:"departments"`
	} `json:"departmentCases"`
}

func load(t *testing.T) (fixture, Model) {
	t.Helper()
	raw, err := os.ReadFile("../../../../contracts/scope/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var f fixture
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	var departments []Department
	for _, d := range f.Departments {
		departments = append(departments, Department{ID: d.ID, Start: d.Start.Time, Parent: entries(d.Parent)})
	}
	var employments []Employment
	for _, e := range f.Employments {
		emp := Employment{ID: e.ID, Person: e.Person, Start: e.Start.Time, Department: entries(e.Department)}
		if e.End != nil {
			emp.End = &e.End.Time
		}
		employments = append(employments, emp)
	}
	var grants []Grant
	for _, g := range f.Grants {
		s := Scope{Kind: g.Scope.Kind}
		for _, d := range g.Scope.Departments {
			s.Departments = append(s.Departments, DepartmentScope{Department: d.DepartmentID, IncludeSubtree: d.IncludeSubtree})
		}
		grants = append(grants, Grant{Employment: g.Employment, Permissions: f.Roles[g.Role], Scope: s})
	}
	return f, New(departments, employments, grants, f.Today.Time)
}

func TestSharedCases(t *testing.T) {
	t.Parallel()
	f, m := load(t)
	for _, c := range f.Cases {
		var got bool
		if c.Day != nil {
			got = m.CoversDay(c.Actor, c.Permission, c.Target, c.Day.Time)
		} else {
			got = m.CoversPeriod(c.Actor, c.Permission, c.Target, c.PeriodEnd.Time)
		}
		if got != c.Expected {
			t.Errorf("%s: got %v", c.Name, got)
		}
	}
	for _, c := range f.DepartmentCases {
		all, ids := m.Departments(c.Actor, c.Permission, c.Day.Time)
		if all != c.All || !slices.Equal(ids, c.Departments) && len(ids)+len(c.Departments) > 0 {
			t.Errorf("%s: got %v %v", c.Name, all, ids)
		}
	}
}
