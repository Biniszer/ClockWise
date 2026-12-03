package store

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/Biniszer/clockwise/services/schedules/gen/db"
	"github.com/Biniszer/clockwise/services/schedules/internal/schedules"
)

func loadExtras(ctx context.Context, q *db.Queries, persons []uuid.UUID, employments map[uuid.UUID]schedules.Employment, from, to time.Time) (schedules.Extras, time.Time, time.Time, error) {
	x := schedules.Extras{Holidays: map[time.Time]bool{}}
	ids := make([]uuid.UUID, 0, len(employments))
	for id := range employments {
		ids = append(ids, id)
	}
	norms, err := q.NormsOverlapping(ctx, db.NormsOverlappingParams{Employments: ids, Since: from, Until: to})
	if err != nil {
		return x, from, to, fmt.Errorf("load period norms: %w", err)
	}
	for _, n := range norms {
		x.Norms = append(x.Norms, schedules.Norm{Employment: n.EmploymentID, From: n.FromDate, To: n.ToDate, Minutes: int(n.NormMinutes)})
		if n.FromDate.Before(from) {
			from = n.FromDate
		}
		if n.ToDate.After(to) {
			to = n.ToDate
		}
	}
	holidays, err := q.HolidaysBetween(ctx, db.HolidaysBetweenParams{FirstYear: int32(from.Year()), LastYear: int32(to.Year())}) //nolint:gosec
	if err != nil {
		return x, from, to, fmt.Errorf("load holidays: %w", err)
	}
	for _, h := range holidays {
		for _, d := range h.Dates {
			x.Holidays[schedules.Date(d)] = true
		}
	}
	absences, err := q.AbsencesOfPersons(ctx, db.AbsencesOfPersonsParams{Persons: persons, Since: from, Until: to})
	if err != nil {
		return x, from, to, fmt.Errorf("load absences: %w", err)
	}
	for _, a := range absences {
		x.Absences = append(x.Absences, schedules.AbsenceCopy{ID: a.ID, Employment: a.EmploymentID, Person: a.PersonID, Type: a.TypeID,
			Behaviour: a.Behaviour, State: a.State, From: a.FromDate, To: a.ToDate, StartsAt: a.StartsAt, EndsAt: a.EndsAt})
	}
	slices.SortFunc(x.Absences, func(a, b schedules.AbsenceCopy) int { return a.From.Compare(b.From) })
	unavailable, err := q.AvailabilityOfPersons(ctx, db.AvailabilityOfPersonsParams{Persons: persons, Since: from, Until: to})
	if err != nil {
		return x, from, to, fmt.Errorf("load availability: %w", err)
	}
	for _, u := range unavailable {
		x.Unavailable = append(x.Unavailable, schedules.Unavailability{Person: u.PersonID, Date: u.Date, Start: u.StartTime, End: u.EndTime, Note: u.Note})
	}
	return x, from, to, nil
}

func (p *plans) unavailable(person uuid.UUID, day time.Time) *schedules.Unavailability {
	for _, u := range p.extras.Unavailable {
		if u.Person == person && u.Date.Equal(day) {
			return &u
		}
	}
	return nil
}

func (p *plans) late(keys []schedules.Key, now time.Time) ([]schedules.Warning, error) {
	first := map[uuid.UUID]time.Time{}
	for _, k := range keys {
		if d, ok := first[k.Employment]; !ok || k.Date.Before(d) {
			first[k.Employment] = k.Date
		}
	}
	var out []schedules.Warning
	for e, d := range first {
		loc, err := p.zone(schedules.Key{Employment: e, Date: d})
		if err != nil {
			return nil, err
		}
		today := schedules.Date(now.In(loc))
		if !d.Before(today) && d.Before(today.AddDate(0, 0, 7)) {
			out = append(out, schedules.Warning{Kind: schedules.LatePublication, Employment: e, Date: d})
		}
	}
	return out, nil
}

func (p *plans) absencesOn(employment uuid.UUID, day time.Time) ([]schedules.AbsenceCopy, error) {
	var out []schedules.AbsenceCopy
	for _, a := range p.extras.Absences {
		if a.Employment != employment || !a.Covers(day) {
			continue
		}
		if a.StartsAt != nil {
			loc, err := p.zone(schedules.Key{Employment: employment, Date: day})
			if err != nil {
				return nil, err
			}
			if !schedules.Date(a.StartsAt.In(loc)).Equal(day) {
				continue
			}
		}
		out = append(out, a)
	}
	return out, nil
}

func (p *plans) summary(employment uuid.UUID, from, to time.Time) (int, *int, error) {
	published, draft, err := p.layers(p.employments[employment].Person)
	if err != nil {
		return 0, nil, err
	}
	effective := published.Over(draft)
	for _, n := range p.extras.Norms {
		if n.Employment == employment && !from.Before(n.From) && !from.After(n.To) {
			from, to = n.From, n.To
			norm := n.Minutes
			return plannedMinutes(effective, employment, from, to), &norm, nil
		}
	}
	return plannedMinutes(effective, employment, from, to), nil, nil
}

func plannedMinutes(l schedules.Layer, employment uuid.UUID, from, to time.Time) int {
	total := 0
	for d := from; !d.After(to); d = d.AddDate(0, 0, 1) {
		total += schedules.Planned(l[schedules.Key{Employment: employment, Date: d}])
	}
	return total
}
