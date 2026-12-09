package schedules

import (
	"slices"
	"time"

	"github.com/google/uuid"
)

const (
	DailyRest  = 11 * time.Hour
	WeeklyRest = 35 * time.Hour
)

type WarningKind string

const (
	Collision         WarningKind = "collision"
	RestDaily         WarningKind = "rest_daily"
	RestWeekly        WarningKind = "rest_weekly"
	OutsideEmployment WarningKind = "outside_employment"
	Unavailable       WarningKind = "unavailable"
	Absence           WarningKind = "absence"
	PeriodNorm        WarningKind = "period_norm"
	LatePublication   WarningKind = "late_publication"
	HolidayWork       WarningKind = "holiday_work"
)

type Warning struct {
	Kind               WarningKind `json:"kind"`
	Employment         uuid.UUID   `json:"employmentId"`
	Date               time.Time   `json:"date"`
	From               *time.Time  `json:"from,omitempty"`
	To                 *time.Time  `json:"to,omitempty"`
	Other              *uuid.UUID  `json:"otherEmploymentId,omitempty"`
	RestMinutes        *int        `json:"restMinutes,omitempty"`
	Week               *time.Time  `json:"week,omitempty"`
	LongestRestMinutes *int        `json:"longestRestMinutes,omitempty"`
	PlannedMinutes     *int        `json:"plannedMinutes,omitempty"`
	NormMinutes        *int        `json:"normMinutes,omitempty"`
	PeriodTo           *time.Time  `json:"periodTo,omitempty"`
}

type Layer map[Key]Day

type Interval struct {
	Key
	From, To time.Time
}

func (l Layer) Over(top Layer) Layer {
	out := make(Layer, len(l)+len(top))
	for k, d := range l {
		out[k] = d
	}
	for k, d := range top {
		out[k] = d
	}
	return out
}

func (l Layer) Intervals() []Interval {
	var out []Interval
	for k, d := range l {
		for _, s := range d.Shifts {
			if s.From != nil && s.To != nil {
				out = append(out, Interval{Key: k, From: *s.From, To: *s.To})
			}
		}
	}
	slices.SortFunc(out, func(a, b Interval) int { return a.From.Compare(b.From) })
	return out
}

func Collisions(targets []Key, mine Layer, others []Interval) []Warning {
	var out []Warning
	for _, k := range targets {
		for _, s := range mine[k].Shifts {
			for _, iv := range others {
				if iv.Employment == k.Employment || !s.From.Before(iv.To) || !iv.From.Before(*s.To) {
					continue
				}
				from, to, other := iv.From, iv.To, iv.Employment
				out = append(out, Warning{Kind: Collision, Employment: k.Employment, Date: k.Date, From: &from, To: &to, Other: &other})
			}
		}
	}
	return out
}

func longestFree(from, to time.Time, busy []Interval) time.Duration {
	cursor, best := from, time.Duration(0)
	for _, iv := range busy {
		if !iv.To.After(from) || !iv.From.Before(to) {
			continue
		}
		if iv.From.After(cursor) {
			best = max(best, iv.From.Sub(cursor))
		}
		if iv.To.After(cursor) {
			cursor = iv.To
		}
	}
	if to.After(cursor) {
		best = max(best, to.Sub(cursor))
	}
	return best
}

func minutes(d time.Duration) *int {
	m := int(d / time.Minute)
	return &m
}

func Rest(targets []Key, effective Layer, zone func(Key) (*time.Location, error)) ([]Warning, error) {
	busy := effective.Intervals()
	var out []Warning
	dobas := map[Key]bool{}
	for _, t := range targets {
		for k := range effective {
			if k.Date.Equal(t.Date) || k.Date.Equal(t.Date.AddDate(0, 0, -1)) {
				dobas[k] = true
			}
		}
	}
	for k := range dobas {
		shifts := effective[k].Shifts
		if len(shifts) == 0 {
			continue
		}
		start := *shifts[0].From
		if rest := longestFree(start, start.Add(24*time.Hour), busy); rest < DailyRest {
			out = append(out, Warning{Kind: RestDaily, Employment: k.Employment, Date: k.Date, RestMinutes: minutes(rest)})
		}
	}
	weeks := map[Key]bool{}
	for _, t := range targets {
		monday := t.Date.AddDate(0, 0, -((int(t.Date.Weekday()) + 6) % 7))
		key := Key{Employment: t.Employment, Date: monday}
		if weeks[key] {
			continue
		}
		weeks[key] = true
		loc, err := zone(t)
		if err != nil {
			return nil, err
		}
		from := time.Date(monday.Year(), monday.Month(), monday.Day(), 0, 0, 0, 0, loc)
		to := from.AddDate(0, 0, 7)
		if rest := longestFree(from, to, busy); rest < WeeklyRest {
			week := monday
			out = append(out, Warning{Kind: RestWeekly, Employment: t.Employment, Date: monday, Week: &week, LongestRestMinutes: minutes(rest)})
		}
	}
	Sort(out)
	return out, nil
}

func Outside(targets []Key, employments map[uuid.UUID]Employment) []Warning {
	var out []Warning
	for _, k := range targets {
		if e, ok := employments[k.Employment]; ok && !e.ActiveOn(k.Date) {
			out = append(out, Warning{Kind: OutsideEmployment, Employment: k.Employment, Date: k.Date})
		}
	}
	return out
}

func Sort(ws []Warning) {
	slices.SortFunc(ws, func(a, b Warning) int {
		if c := a.Date.Compare(b.Date); c != 0 {
			return c
		}
		if c := slices.Compare(a.Employment[:], b.Employment[:]); c != 0 {
			return c
		}
		if a.Kind != b.Kind {
			if a.Kind < b.Kind {
				return -1
			}
			return 1
		}
		if a.From != nil && b.From != nil {
			return a.From.Compare(*b.From)
		}
		return 0
	})
}
