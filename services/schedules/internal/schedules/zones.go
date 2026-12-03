package schedules

import (
	"fmt"
	"time"

	"github.com/google/uuid"
)

type Entry[T any] struct {
	From  time.Time `json:"from"`
	Value T         `json:"value"`
}

func At[T any](axis []Entry[T], day time.Time) (T, bool) {
	for i := len(axis) - 1; i >= 0; i-- {
		if !axis[i].From.After(day) {
			return axis[i].Value, true
		}
	}
	var zero T
	return zero, false
}

type Department struct {
	ID       uuid.UUID
	Parent   []Entry[*uuid.UUID]
	TimeZone []Entry[*string]
}

type Employment struct {
	ID         uuid.UUID
	Person     uuid.UUID
	Start      time.Time
	End        *time.Time
	Department []Entry[uuid.UUID]
}

func (e Employment) ActiveOn(day time.Time) bool {
	return !day.Before(e.Start) && (e.End == nil || !day.After(*e.End))
}

type Zones struct {
	departments map[uuid.UUID]Department
	locations   map[string]*time.Location
}

func NewZones(departments []Department) *Zones {
	z := &Zones{departments: make(map[uuid.UUID]Department, len(departments)), locations: map[string]*time.Location{}}
	for _, d := range departments {
		z.departments[d.ID] = d
	}
	return z
}

func (z *Zones) Of(e Employment, day time.Time) (*time.Location, error) {
	department, ok := At(e.Department, day)
	if !ok {
		return nil, fmt.Errorf("employment %s has no department on %s", e.ID, day.Format(time.DateOnly))
	}
	for range len(z.departments) + 1 {
		d, ok := z.departments[department]
		if !ok {
			return nil, fmt.Errorf("department %s not in copy", department)
		}
		if tz, ok := At(d.TimeZone, day); ok && tz != nil {
			return z.load(*tz)
		}
		parent, ok := At(d.Parent, day)
		if !ok || parent == nil {
			return nil, fmt.Errorf("department %s has no time zone on %s", department, day.Format(time.DateOnly))
		}
		department = *parent
	}
	return nil, fmt.Errorf("department %s: parent cycle", department)
}

func (z *Zones) load(name string) (*time.Location, error) {
	if loc, ok := z.locations[name]; ok {
		return loc, nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("time zone %q: %w", name, err)
	}
	z.locations[name] = loc
	return loc, nil
}

func (z *Zones) Within(department, root uuid.UUID, day time.Time) bool {
	current := department
	for range len(z.departments) + 1 {
		if current == root {
			return true
		}
		d, ok := z.departments[current]
		if !ok {
			return false
		}
		parent, ok := At(d.Parent, day)
		if !ok || parent == nil {
			return false
		}
		current = *parent
	}
	return false
}
