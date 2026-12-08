package schedules

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/Biniszer/clockwise/libs/go/infra/localtime"
)

type DayType string

const (
	Work          DayType = "work"
	DayOff        DayType = "day_off"
	SundayHoliday DayType = "sunday_holiday"
)

type Shift struct {
	Start        string     `json:"start"`
	End          string     `json:"end"`
	BreakMinutes *int       `json:"breakMinutes,omitempty"`
	From         *time.Time `json:"from,omitempty"`
	To           *time.Time `json:"to,omitempty"`
}

type Day struct {
	DayType DayType `json:"dayType"`
	Shifts  []Shift `json:"shifts"`
	Changed bool    `json:"changed,omitempty"`
}

type Key struct {
	Employment uuid.UUID
	Date       time.Time
}

type InvalidDayError struct {
	Code   string
	Detail string
}

func (e *InvalidDayError) Error() string { return e.Code + ": " + e.Detail }

func invalid(code, format string, args ...any) error {
	return &InvalidDayError{Code: code, Detail: fmt.Sprintf(format, args...)}
}

func Date(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

func MonthOf(date time.Time) time.Time {
	return time.Date(date.Year(), date.Month(), 1, 0, 0, 0, 0, time.UTC)
}

func span(date time.Time, s Shift, loc *time.Location) (time.Time, time.Time, error) {
	from, to, err := localtime.Span(date, s.Start, s.End, loc)
	switch {
	case errors.Is(err, localtime.ErrNonexistent):
		return time.Time{}, time.Time{}, invalid("nonexistent_local_time", "%v", err)
	case err != nil:
		return time.Time{}, time.Time{}, invalid("invalid_shift", "%v", err)
	}
	return from, to, nil
}

func (d Day) Resolve(date time.Time, loc *time.Location) (Day, error) {
	switch d.DayType {
	case Work, DayOff, SundayHoliday:
	default:
		return Day{}, invalid("invalid_day_type", "day type %q", d.DayType)
	}
	if d.DayType == Work && len(d.Shifts) == 0 {
		return Day{}, invalid("work_day_without_shifts", "%s", date.Format(time.DateOnly))
	}
	out := Day{DayType: d.DayType, Shifts: make([]Shift, 0, len(d.Shifts)), Changed: d.Changed}
	for _, s := range d.Shifts {
		from, to, err := span(date, s, loc)
		if err != nil {
			return Day{}, err
		}
		if s.BreakMinutes != nil && (*s.BreakMinutes <= 0 || time.Duration(*s.BreakMinutes)*time.Minute >= to.Sub(from)) {
			return Day{}, invalid("invalid_shift", "break %d min does not fit shift %s-%s", *s.BreakMinutes, s.Start, s.End)
		}
		out.Shifts = append(out.Shifts, Shift{Start: s.Start, End: s.End, BreakMinutes: s.BreakMinutes, From: &from, To: &to})
	}
	slices.SortFunc(out.Shifts, func(a, b Shift) int { return a.From.Compare(*b.From) })
	for i := 1; i < len(out.Shifts); i++ {
		if out.Shifts[i].From.Before(*out.Shifts[i-1].To) {
			return Day{}, invalid("invalid_shift", "shifts %s-%s and %s-%s overlap",
				out.Shifts[i-1].Start, out.Shifts[i-1].End, out.Shifts[i].Start, out.Shifts[i].End)
		}
	}
	return out, nil
}

func (d Day) SameAs(o Day) bool {
	if d.DayType != o.DayType || len(d.Shifts) != len(o.Shifts) {
		return false
	}
	for i, s := range d.Shifts {
		t := o.Shifts[i]
		if s.Start != t.Start || s.End != t.End || (s.BreakMinutes == nil) != (t.BreakMinutes == nil) ||
			(s.BreakMinutes != nil && *s.BreakMinutes != *t.BreakMinutes) {
			return false
		}
	}
	return true
}

func (d Day) Local() Day {
	out := Day{DayType: d.DayType, Shifts: make([]Shift, 0, len(d.Shifts)), Changed: d.Changed}
	for _, s := range d.Shifts {
		out.Shifts = append(out.Shifts, Shift{Start: s.Start, End: s.End, BreakMinutes: s.BreakMinutes})
	}
	return out
}
