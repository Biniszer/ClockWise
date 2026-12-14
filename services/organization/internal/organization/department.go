package organization

import (
	"slices"
	"time"

	"github.com/google/uuid"
)

type DepartmentAxes struct {
	Parent   Axis[Opt[uuid.UUID]] `json:"parent"`
	TimeZone Axis[Opt[string]]    `json:"timeZone"`
}

type Department struct {
	ID      uuid.UUID
	Name    string
	Start   Date
	Axes    DepartmentAxes
	Version int64
}

func NewDepartment(id uuid.UUID, name string, start Date, parent Opt[uuid.UUID], timeZone Opt[string]) (Department, error) {
	if name == "" {
		return Department{}, invalid("name is required")
	}
	if err := checkTimeZone(timeZone); err != nil {
		return Department{}, err
	}
	return Department{
		ID: id, Name: name, Start: start, Version: 1,
		Axes: DepartmentAxes{Parent: Starting(start, parent), TimeZone: Starting(start, timeZone)},
	}, nil
}

func checkTimeZone(tz Opt[string]) error {
	if !tz.Valid {
		return nil
	}
	if tz.Value == "" || tz.Value == "Local" {
		return invalid("time zone %q is not an IANA name", tz.Value)
	}
	if _, err := time.LoadLocation(tz.Value); err != nil {
		return invalid("time zone %q is not an IANA name", tz.Value)
	}
	return nil
}

func (d *Department) within(from Date) error {
	if from < d.Start {
		return rule(CodeDateOutsideLifetime, "%s is before the department %s starts", from, d.ID)
	}
	return nil
}

func (d *Department) SetName(name string) error {
	if name == "" {
		return invalid("name is required")
	}
	d.Name = name
	return nil
}

func (d *Department) SetParent(from Date, parent Opt[uuid.UUID]) error {
	if err := d.within(from); err != nil {
		return err
	}
	d.Axes.Parent = d.Axes.Parent.Set(from, parent)
	return nil
}

func (d *Department) SetTimeZone(from Date, tz Opt[string]) error {
	if err := checkTimeZone(tz); err != nil {
		return err
	}
	if err := d.within(from); err != nil {
		return err
	}
	d.Axes.TimeZone = d.Axes.TimeZone.Set(from, tz)
	return nil
}

func ValidateTree(departments []Department) error {
	byID := make(map[uuid.UUID]Department, len(departments))
	var points []Date
	for _, d := range departments {
		byID[d.ID] = d
		points = append(points, d.Start)
		for _, p := range d.Axes.Parent {
			points = append(points, p.From)
		}
		for _, t := range d.Axes.TimeZone {
			points = append(points, t.From)
		}
	}
	slices.Sort(points)
	for _, day := range slices.Compact(points) {
		if err := validateTreeOn(byID, day); err != nil {
			return err
		}
	}
	return nil
}

func validateTreeOn(byID map[uuid.UUID]Department, day Date) error {
	var roots []uuid.UUID
	parents := make(map[uuid.UUID]uuid.UUID, len(byID))
	for id, d := range byID {
		if d.Start > day {
			continue
		}
		parent, _ := d.Axes.Parent.At(day)
		if !parent.Valid {
			roots = append(roots, id)
			if tz, _ := d.Axes.TimeZone.At(day); !tz.Valid {
				return rule(CodeRootTimeZoneMissing, "root department %s has no time zone on %s", id, day)
			}
			continue
		}
		p, ok := byID[parent.Value]
		if !ok || p.Start > day {
			return rule(CodeDepartmentNotStarted, "parent %s of department %s does not exist on %s", parent.Value, id, day)
		}
		parents[id] = parent.Value
	}
	if len(roots) > 1 {
		return rule(CodeMultipleRoots, "%d root departments on %s", len(roots), day)
	}
	for id := range parents {
		seen := map[uuid.UUID]bool{id: true}
		for at, ok := parents[id]; ok; at, ok = parents[at] {
			if seen[at] {
				return rule(CodeDepartmentCycle, "department %s is its own ancestor on %s", id, day)
			}
			seen[at] = true
		}
	}
	if len(roots) == 0 && len(parents) > 0 {
		return rule(CodeDepartmentCycle, "no root department on %s", day)
	}
	return nil
}

func RootToday(departments []Department, now time.Time) Date {
	utc := DateOf(now.UTC())
	latest, found := utc, false
	for _, d := range departments {
		parent, _ := d.Axes.Parent.At(utc)
		tz, _ := d.Axes.TimeZone.At(utc)
		if d.Start > utc || parent.Valid || !tz.Valid {
			continue
		}
		loc, err := time.LoadLocation(tz.Value)
		if err != nil {
			continue
		}
		if local := DateOf(now.In(loc)); !found || local > latest {
			latest, found = local, true
		}
	}
	return latest
}
