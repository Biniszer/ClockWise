package schedules

import (
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/Biniszer/clockwise/libs/go/infra/localtime"
)

type Unavailability struct {
	Person     uuid.UUID
	Date       time.Time
	Start, End *string
	Note       *string
}

type AbsenceCopy struct {
	ID         uuid.UUID
	Employment uuid.UUID
	Person     uuid.UUID
	Type       uuid.UUID
	Behaviour  string
	State      string
	From, To   time.Time
	StartsAt   *time.Time
	EndsAt     *time.Time
}

func (a AbsenceCopy) Covers(day time.Time) bool { return !day.Before(a.From) && !day.After(a.To) }

type Norm struct {
	Employment uuid.UUID
	From, To   time.Time
	Minutes    int
}

type Extras struct {
	Holidays    map[time.Time]bool
	Absences    []AbsenceCopy
	Unavailable []Unavailability
	Norms       []Norm
}

func Planned(d Day) int {
	total := 0
	for _, s := range d.Shifts {
		if s.From == nil || s.To == nil {
			continue
		}
		total += int(s.To.Sub(*s.From) / time.Minute)
		if s.BreakMinutes != nil {
			total -= *s.BreakMinutes
		}
	}
	return total
}

func overlaps(d Day, from, to time.Time) bool {
	for _, s := range d.Shifts {
		if s.From != nil && s.From.Before(to) && from.Before(*s.To) {
			return true
		}
	}
	return false
}

func (x Extras) DayWarnings(targets []Key, mine Layer, employments map[uuid.UUID]Employment, zone func(Key) (*time.Location, error)) ([]Warning, error) {
	var out []Warning
	for _, k := range targets {
		d, ok := mine[k]
		if !ok || len(d.Shifts) == 0 {
			continue
		}
		if x.Holidays[k.Date] && d.DayType == Work {
			out = append(out, Warning{Kind: HolidayWork, Employment: k.Employment, Date: k.Date})
		}
		person := employments[k.Employment].Person
		for _, u := range x.Unavailable {
			if u.Person != person || !u.Date.Equal(k.Date) {
				continue
			}
			hit := true
			if u.Start != nil {
				loc, err := zone(k)
				if err != nil {
					return nil, err
				}
				from, to, err := localtime.Span(k.Date, *u.Start, *u.End, loc)
				if err != nil && !errors.Is(err, localtime.ErrNonexistent) {
					return nil, err
				}
				hit = err == nil && overlaps(d, from, to)
			}
			if hit {
				out = append(out, Warning{Kind: Unavailable, Employment: k.Employment, Date: k.Date})
			}
		}
		for _, a := range x.Absences {
			if a.Employment != k.Employment || a.State != "approved" || !a.Covers(k.Date) {
				continue
			}
			if a.StartsAt == nil || overlaps(d, *a.StartsAt, *a.EndsAt) {
				out = append(out, Warning{Kind: Absence, Employment: k.Employment, Date: k.Date})
			}
		}
	}
	return out, nil
}

func (x Extras) PeriodWarnings(targets []Key, result Layer) []Warning {
	var out []Warning
	seen := map[Norm]bool{}
	for _, k := range targets {
		for _, n := range x.Norms {
			if n.Employment != k.Employment || k.Date.Before(n.From) || k.Date.After(n.To) || seen[n] {
				continue
			}
			seen[n] = true
			planned, complete := 0, true
			for d := n.From; !d.After(n.To); d = d.AddDate(0, 0, 1) {
				day, ok := result[Key{Employment: n.Employment, Date: d}]
				if !ok {
					complete = false
					break
				}
				planned += Planned(day)
			}
			if complete && planned != n.Minutes {
				from, to, norm := n.From, n.To, n.Minutes
				out = append(out, Warning{Kind: PeriodNorm, Employment: n.Employment, Date: from, PlannedMinutes: &planned, NormMinutes: &norm, PeriodTo: &to})
			}
		}
	}
	return out
}
