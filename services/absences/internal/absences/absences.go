package absences

import (
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/Biniszer/clockwise/libs/go/infra/localtime"
)

type Behaviour string

const (
	AnnualLeave        Behaviour = "annual_leave"
	PaidAbsence        Behaviour = "paid_absence"
	Sick               Behaviour = "sick"
	UnpaidAbsence      Behaviour = "unpaid_absence"
	Unexcused          Behaviour = "unexcused"
	TimeOffOvertime1   Behaviour = "time_off_overtime_1_1"
	TimeOffOvertime15  Behaviour = "time_off_overtime_1_5"
	DayOffCompensation Behaviour = "day_off_compensation"
	WorkEquivalent     Behaviour = "work_equivalent"
)

type LimitKind string

const (
	Pool     LimitKind = "pool"
	Annual   LimitKind = "annual"
	PerEvent LimitKind = "per_event"
	NoLimit  LimitKind = "none"
)

type Unit string

const (
	Days        Unit = "days"
	Hours       Unit = "hours"
	DaysOrHours Unit = "days_or_hours"
)

type LimitParams struct {
	OnDemandDays *int  `json:"onDemandDays,omitempty"`
	Unit         *Unit `json:"unit,omitempty"`
	Days         *int  `json:"days,omitempty"`
	Hours        *int  `json:"hours,omitempty"`
	MaxDays      *int  `json:"maxDays,omitempty"`
}

type Type struct {
	ID              uuid.UUID
	Name            string
	Behaviour       Behaviour
	EmployeeRequest bool
	Active          bool
	Limit           LimitKind
	Params          LimitParams
}

type InvalidError struct {
	Code   string
	Detail string
}

func (e *InvalidError) Error() string { return e.Code + ": " + e.Detail }

func invalid(code, format string, args ...any) error {
	return &InvalidError{Code: code, Detail: fmt.Sprintf(format, args...)}
}

func (t Type) Validate() error {
	switch t.Behaviour {
	case AnnualLeave, PaidAbsence, Sick, UnpaidAbsence, Unexcused, TimeOffOvertime1, TimeOffOvertime15, DayOffCompensation, WorkEquivalent:
	default:
		return invalid("invalid_behaviour", "%q", t.Behaviour)
	}
	p := t.Params
	switch t.Limit {
	case Pool:
		if t.Behaviour != AnnualLeave {
			return invalid("invalid_limit", "pool is only for annual_leave")
		}
	case Annual:
		if p.Unit == nil {
			return invalid("invalid_limit", "annual needs unit")
		}
		switch *p.Unit {
		case Days:
			if p.Days == nil {
				return invalid("invalid_limit", "annual in days needs days")
			}
		case Hours:
			if p.Hours == nil {
				return invalid("invalid_limit", "annual in hours needs hours")
			}
		case DaysOrHours:
			if p.Days == nil || p.Hours == nil {
				return invalid("invalid_limit", "annual in days or hours needs days and hours")
			}
		default:
			return invalid("invalid_limit", "unit %q", *p.Unit)
		}
	case PerEvent:
		if p.MaxDays == nil {
			return invalid("invalid_limit", "per_event needs maxDays")
		}
	case NoLimit:
	default:
		return invalid("invalid_limit", "kind %q", t.Limit)
	}
	return nil
}

type State string

const (
	Submitted State = "submitted"
	Approved  State = "approved"
	Rejected  State = "rejected"
	Withdrawn State = "withdrawn"
	Cancelled State = "cancelled"
)

type Absence struct {
	ID         uuid.UUID
	Employment uuid.UUID
	Person     uuid.UUID
	Type       uuid.UUID
	From, To   time.Time
	Start, End *string
	ForDate    *time.Time
	Unit       *Unit
	State      State
}

func (a Absence) Counts() bool { return a.State == Submitted || a.State == Approved }

func (a Absence) Hourly() bool { return a.Start != nil }

type Fraction struct {
	Numerator   int `json:"numerator"`
	Denominator int `json:"denominator"`
}

type Employment struct {
	ID         uuid.UUID
	Person     uuid.UUID
	Start      time.Time
	End        *time.Time
	Department []Entry[uuid.UUID]
	Fte        []Entry[Fraction]
	Norm       []Entry[int]
}

func (e Employment) ActiveOn(day time.Time) bool {
	return !day.Before(e.Start) && (e.End == nil || !day.After(*e.End))
}

func (e Employment) Within(day time.Time) time.Time {
	if day.Before(e.Start) {
		return e.Start
	}
	if e.End != nil && day.After(*e.End) {
		return *e.End
	}
	return day
}

func (e Employment) fte(day time.Time) Fraction {
	f, ok := At(e.Fte, day)
	if !ok || f.Denominator == 0 {
		return Fraction{1, 1}
	}
	return f
}

func (e Employment) normFte(day time.Time) int {
	norm, _ := At(e.Norm, day)
	f := e.fte(day)
	return (norm*f.Numerator + f.Denominator/2) / f.Denominator
}

type Key struct {
	Employment uuid.UUID
	Date       time.Time
}

type Calendar struct {
	Plans    map[Key]int
	Holidays map[time.Time]bool
	Zones    *Zones
}

func Date(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

func (c Calendar) dayMinutes(e Employment, day time.Time) (int, bool) {
	if m, ok := c.Plans[Key{e.ID, day}]; ok {
		return m, false
	}
	if !e.ActiveOn(day) || c.Holidays[day] || day.Weekday() == time.Saturday || day.Weekday() == time.Sunday {
		return 0, false
	}
	m := e.normFte(day)
	return m, m > 0
}

func (c Calendar) Location(e Employment, day time.Time) (*time.Location, error) {
	department, ok := At(e.Department, day)
	if !ok {
		return nil, fmt.Errorf("employment %s has no department on %s", e.ID, day.Format(time.DateOnly))
	}
	return c.Zones.Of(department, day)
}

type Usage struct {
	Minutes map[time.Time]int
	ByNorm  []time.Time
}

func (u Usage) Total() int {
	t := 0
	for _, m := range u.Minutes {
		t += m
	}
	return t
}

func (u Usage) Days() int {
	n := 0
	for _, m := range u.Minutes {
		if m > 0 {
			n++
		}
	}
	return n
}

func (c Calendar) Usage(e Employment, a Absence) (Usage, error) {
	u := Usage{Minutes: map[time.Time]int{}}
	if a.Hourly() {
		loc, err := c.Location(e, a.From)
		if err != nil {
			return Usage{}, err
		}
		from, to, err := localtime.Span(a.From, *a.Start, *a.End, loc)
		switch {
		case errors.Is(err, localtime.ErrNonexistent):
			return Usage{}, invalid("nonexistent_local_time", "%v", err)
		case err != nil:
			return Usage{}, invalid("invalid_time", "%v", err)
		}
		u.Minutes[a.From] = int(to.Sub(from) / time.Minute)
		return u, nil
	}
	for d := a.From; !d.After(a.To); d = d.AddDate(0, 0, 1) {
		m, byNorm := c.dayMinutes(e, d)
		u.Minutes[d] = m
		if byNorm {
			u.ByNorm = append(u.ByNorm, d)
		}
	}
	return u, nil
}

func (c Calendar) Instants(e Employment, a Absence) (time.Time, time.Time, error) {
	loc, err := c.Location(e, a.From)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	return localtime.Span(a.From, *a.Start, *a.End, loc)
}

func ceilHour(minutes float64) int {
	h := int(minutes / 60)
	if float64(h*60) < minutes {
		h++
	}
	return h * 60
}

func (e Employment) yearAverage(year int, value func(time.Time) float64) float64 {
	sum, days := 0.0, 0
	for d := time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC); d.Year() == year; d = d.AddDate(0, 0, 1) {
		if e.ActiveOn(d) {
			sum += value(d)
			days++
		}
	}
	if days == 0 {
		return 0
	}
	return sum / float64(days)
}

func (e Employment) PoolMinutes(year, days int) int {
	return days * e.LeaveDayMinutes(year)
}

func (e Employment) AnnualHoursMinutes(year, hours int) int {
	avg := e.yearAverage(year, func(d time.Time) float64 {
		f := e.fte(d)
		return float64(f.Numerator) / float64(f.Denominator)
	})
	return ceilHour(float64(hours*60) * avg)
}

type Entitlement struct {
	Days            int
	CarriedOver     *int
	UsedOutside     int
	OnDemandOutside int
}

const leaveDayMinutes = 8 * 60

func (e Employment) LeaveDayMinutes(year int) int {
	avg := e.yearAverage(year, func(d time.Time) float64 {
		norm, _ := At(e.Norm, d)
		return float64(min(norm, leaveDayMinutes))
	})
	if avg == 0 {
		return leaveDayMinutes
	}
	return int(avg + 0.5)
}

func (e Entitlement) Check() error {
	switch {
	case e.Days < 0 || e.Days > 100:
		return invalid("invalid_entitlement", "days: 0..100")
	case e.CarriedOver != nil && *e.CarriedOver < 0, e.UsedOutside < 0:
		return invalid("invalid_entitlement", "minutes must not be negative")
	case e.OnDemandOutside < 0 || e.OnDemandOutside > 4:
		return invalid("invalid_entitlement", "onDemandUsedOutside: 0..4")
	}
	return nil
}

func (e Entitlement) Changes(next Entitlement) []string {
	var out []string
	same := e.CarriedOver == nil && next.CarriedOver == nil || e.CarriedOver != nil && next.CarriedOver != nil && *e.CarriedOver == *next.CarriedOver
	for _, c := range []struct {
		field   string
		changed bool
	}{{"days", e.Days != next.Days}, {"carriedOver", !same}, {"usedOutside", e.UsedOutside != next.UsedOutside},
		{"onDemandUsedOutside", e.OnDemandOutside != next.OnDemandOutside}} {
		if c.changed {
			out = append(out, c.field)
		}
	}
	return out
}
