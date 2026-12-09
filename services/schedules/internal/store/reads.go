package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Biniszer/clockwise/services/schedules/gen/db"
	"github.com/Biniszer/clockwise/services/schedules/internal/schedules"
)

type GridDay struct {
	Date        time.Time
	Published   *schedules.Day
	Draft       *schedules.Day
	Warnings    []schedules.Warning
	Absences    []schedules.AbsenceCopy
	Unavailable *schedules.Unavailability
}

type GridEmployment struct {
	Employment uuid.UUID
	Person     uuid.UUID
	FirstName  string
	LastName   string
	Days       []GridDay
	Planned    int
	Norm       *int
	Warnings   int
}

type MonthState struct {
	Month time.Time
	State string
}

type Grid struct {
	Employments []GridEmployment
	Months      []MonthState
}

func (s *Store) readTx(ctx context.Context, fn func(q *db.Queries) error) error {
	return s.inTx(ctx, func(_ pgx.Tx, q *db.Queries) error { return fn(q) })
}

func (s *Store) DepartmentSchedule(ctx context.Context, actor, department uuid.UUID, from, to time.Time) (Grid, error) {
	dates, err := days(from, to)
	if err != nil {
		return Grid{}, err
	}
	var g Grid
	err = s.readTx(ctx, func(q *db.Queries) error {
		w, err := loadWorld(ctx, q)
		if err != nil {
			return err
		}
		if !w.ids[department] {
			return fmt.Errorf("%w: %s", ErrUnknownDepartment, department)
		}
		a, err := s.access(ctx, q, w, actor)
		if err != nil {
			return err
		}
		if !a.department(PermissionEdit, department) {
			return ErrForbidden
		}
		keys, err := inDepartment(ctx, q, w, department, dates)
		if err != nil {
			return err
		}
		var persons []uuid.UUID
		employmentPerson := map[uuid.UUID]uuid.UUID{}
		rows, err := q.EmploymentsByIDs(ctx, employmentIDs(keys))
		if err != nil {
			return fmt.Errorf("load employments: %w", err)
		}
		for _, r := range rows {
			persons = append(persons, r.PersonID)
			employmentPerson[r.ID] = r.PersonID
		}
		p, err := loadPlans(ctx, q, w, persons, dates[0], dates[len(dates)-1])
		if err != nil {
			return err
		}
		c := a.checker(p.employments)
		visible := map[uuid.UUID]bool{}
		for _, k := range keys {
			if c.covers(PermissionEdit, k.Employment, k.Date) {
				visible[k.Employment] = true
			}
		}
		names, err := q.PersonsByIDs(ctx, persons)
		if err != nil {
			return fmt.Errorf("load names: %w", err)
		}
		byID := map[uuid.UUID]db.PersonsCopy{}
		for _, n := range names {
			byID[n.ID] = n
		}
		var gridKeys []schedules.Key
		for e := range visible {
			for _, d := range dates {
				gridKeys = append(gridKeys, schedules.Key{Employment: e, Date: d})
			}
		}
		warnings, err := p.draftWarnings(planned(p, gridKeys), c)
		if err != nil {
			return err
		}
		states := map[time.Time][2]bool{}
		for _, e := range slices.SortedFunc(maps.Keys(visible), func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) }) {
			ge := GridEmployment{Employment: e, Person: employmentPerson[e], FirstName: byID[employmentPerson[e]].FirstName, LastName: byID[employmentPerson[e]].LastName}
			for _, d := range dates {
				r := p.row(p.employments[e], d)
				gd := GridDay{Date: d, Warnings: warningsOf(warnings, schedules.Key{Employment: e, Date: d})}
				gd.Unavailable = p.unavailable(employmentPerson[e], d)
				abs, err := p.absencesOn(e, d)
				if err != nil {
					return err
				}
				gd.Absences = abs
				ge.Warnings += len(gd.Warnings)
				if pub, ok := r.published[d.Format(time.DateOnly)]; ok {
					l := pub.Local()
					gd.Published = &l
				}
				if dr, ok := r.draft[d.Format(time.DateOnly)]; ok {
					gd.Draft = &dr
				}
				st := states[schedules.MonthOf(d)]
				states[schedules.MonthOf(d)] = [2]bool{st[0] || gd.Published != nil, st[1] || gd.Draft != nil}
				ge.Days = append(ge.Days, gd)
			}
			if ge.Planned, ge.Norm, err = p.summary(e, dates[0], dates[len(dates)-1]); err != nil {
				return err
			}
			g.Employments = append(g.Employments, ge)
		}
		slices.SortStableFunc(g.Employments, func(a, b GridEmployment) int {
			if a.LastName != b.LastName {
				if a.LastName < b.LastName {
					return -1
				}
				return 1
			}
			if a.FirstName < b.FirstName {
				return -1
			}
			if a.FirstName > b.FirstName {
				return 1
			}
			return 0
		})
		for m := schedules.MonthOf(dates[0]); !m.After(dates[len(dates)-1]); m = m.AddDate(0, 1, 0) {
			st := states[m]
			state := "empty"
			switch {
			case st[0] && st[1]:
				state = "published_with_draft"
			case st[0]:
				state = "published"
			case st[1]:
				state = "draft"
			}
			g.Months = append(g.Months, MonthState{Month: m, State: state})
		}
		return nil
	})
	return g, err
}

func employmentIDs(keys []schedules.Key) []uuid.UUID {
	seen := map[uuid.UUID]bool{}
	var out []uuid.UUID
	for _, k := range keys {
		if !seen[k.Employment] {
			seen[k.Employment] = true
			out = append(out, k.Employment)
		}
	}
	return out
}

func planned(p *plans, keys []schedules.Key) []schedules.Key {
	var out []schedules.Key
	for _, k := range keys {
		r := p.row(p.employments[k.Employment], k.Date)
		date := k.Date.Format(time.DateOnly)
		_, pub := r.published[date]
		_, dr := r.draft[date]
		if pub || dr {
			out = append(out, k)
		}
	}
	return out
}

type PersonEmployment struct {
	Employment uuid.UUID
	Days       []PersonDay
}

type PersonDay struct {
	Date time.Time
	Day  schedules.Day
}

type PersonView struct {
	Employments  []PersonEmployment
	Availability []schedules.Unavailability
	Swaps        []Swap
}

func (s *Store) PersonSchedule(ctx context.Context, actor, person uuid.UUID, from, to time.Time) (PersonView, error) {
	dates, err := days(from, to)
	if err != nil {
		return PersonView{}, err
	}
	var out PersonView
	err = s.readTx(ctx, func(q *db.Queries) error {
		w, err := loadWorld(ctx, q)
		if err != nil {
			return err
		}
		p, err := loadPlans(ctx, q, w, []uuid.UUID{person}, dates[0], dates[len(dates)-1])
		if err != nil {
			return err
		}
		if actor != person {
			a, err := s.access(ctx, q, w, actor)
			if err != nil {
				return err
			}
			if !coversAny(a.checker(p.employments), p.employments, dates) {
				return ErrForbidden
			}
		}
		for _, id := range slices.SortedFunc(maps.Keys(p.employments), func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) }) {
			pe := PersonEmployment{Employment: id, Days: []PersonDay{}}
			for _, d := range dates {
				if day, ok := p.row(p.employments[id], d).published[d.Format(time.DateOnly)]; ok {
					pe.Days = append(pe.Days, PersonDay{Date: d, Day: day.Local()})
				}
			}
			out.Employments = append(out.Employments, pe)
		}
		for _, u := range p.extras.Unavailable {
			if u.Person == person {
				out.Availability = append(out.Availability, u)
			}
		}
		out.Swaps, err = s.swapsOf(ctx, q, person)
		return err
	})
	return out, err
}

func coversAny(c checker, employments map[uuid.UUID]schedules.Employment, dates []time.Time) bool {
	for id := range employments {
		for _, d := range dates {
			if c.covers(PermissionEdit, id, d) {
				return true
			}
		}
	}
	return false
}

func (s *Store) Watch(ctx context.Context, actor uuid.UUID, persons []uuid.UUID) error {
	others := slices.DeleteFunc(slices.Clone(persons), func(p uuid.UUID) bool { return p == actor })
	if len(others) == 0 {
		return nil
	}
	return s.readTx(ctx, func(q *db.Queries) error {
		w, err := loadWorld(ctx, q)
		if err != nil {
			return err
		}
		rows, err := q.EmploymentsOfPersons(ctx, others)
		if err != nil {
			return fmt.Errorf("load employments: %w", err)
		}
		employments, err := employmentsOf(rows)
		if err != nil {
			return err
		}
		a, err := s.access(ctx, q, w, actor)
		if err != nil {
			return err
		}
		c := a.checker(employments)
		allowed := map[uuid.UUID]bool{}
		for id, e := range employments {
			allowed[e.Person] = allowed[e.Person] || c.covers(PermissionEdit, id, within(e, a.today))
		}
		for _, p := range others {
			if !allowed[p] {
				return ErrForbidden
			}
		}
		return nil
	})
}
