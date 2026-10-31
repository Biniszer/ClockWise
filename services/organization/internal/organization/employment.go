package organization

import (
	"encoding/json"
	"math/big"
	"slices"

	"github.com/google/uuid"
)

type Fraction struct {
	Numerator   int `json:"numerator"`
	Denominator int `json:"denominator"`
}

type Fte struct {
	Fraction      Fraction
	WeeklyMinutes int
}

type fteJSON struct {
	Fraction      *Fraction `json:"fraction,omitempty"`
	WeeklyMinutes *int      `json:"weeklyMinutes,omitempty"`
}

func NewFte(fraction *Fraction, weeklyMinutes *int) (Fte, error) {
	switch {
	case (fraction == nil) == (weeklyMinutes == nil):
		return Fte{}, invalid("fte needs exactly one of fraction and weeklyMinutes")
	case fraction != nil:
		if fraction.Numerator <= 0 || fraction.Denominator <= 0 || fraction.Numerator > fraction.Denominator {
			return Fte{}, invalid("fte fraction must be in (0, 1]")
		}
		return Fte{Fraction: *fraction}, nil
	default:
		if *weeklyMinutes <= 0 {
			return Fte{}, invalid("fte weeklyMinutes must be positive")
		}
		return Fte{WeeklyMinutes: *weeklyMinutes}, nil
	}
}

func (f Fte) MarshalJSON() ([]byte, error) {
	if f.WeeklyMinutes > 0 {
		return json.Marshal(fteJSON{WeeklyMinutes: &f.WeeklyMinutes})
	}
	return json.Marshal(fteJSON{Fraction: &f.Fraction})
}

func (f *Fte) UnmarshalJSON(b []byte) error {
	var raw fteJSON
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	v, err := NewFte(raw.Fraction, raw.WeeklyMinutes)
	if err != nil {
		return err
	}
	*f = v
	return nil
}

type Norm struct {
	DailyMinutes  int `json:"dailyMinutes"`
	WeeklyMinutes int `json:"weeklyMinutes"`
}

const maxThreshold = 7 * 24 * 60

var DefaultNorm = Norm{DailyMinutes: 8 * 60, WeeklyMinutes: 40 * 60}

func NewNorm(daily, weekly int) (Norm, error) {
	if daily <= 0 || daily > 24*60 || weekly <= 0 || weekly > 7*24*60 {
		return Norm{}, invalid("full-time norm out of range")
	}
	return Norm{DailyMinutes: daily, WeeklyMinutes: weekly}, nil
}

type EmploymentAxes struct {
	Department               Axis[uuid.UUID] `json:"department"`
	Fte                      Axis[Fte]       `json:"fte"`
	FullTimeNorm             Axis[Norm]      `json:"fullTimeNorm"`
	AdditionalHoursThreshold Axis[Opt[int]]  `json:"additionalHoursThreshold"`
}

type Employment struct {
	ID       uuid.UUID
	PersonID uuid.UUID
	Start    Date
	End      Opt[Date]
	Axes     EmploymentAxes
	Version  int64
}

func NewEmployment(id, person uuid.UUID, start Date, end Opt[Date], department uuid.UUID, fte Fte, norm Norm, threshold Opt[int]) (Employment, error) {
	if end.Valid && end.Value < start {
		return Employment{}, invalid("endDate before startDate")
	}
	if threshold.Valid && (threshold.Value < 0 || threshold.Value > maxThreshold) {
		return Employment{}, invalid("additionalHoursThreshold must be between 0 and %d minutes", maxThreshold)
	}
	e := Employment{
		ID: id, PersonID: person, Start: start, End: end, Version: 1,
		Axes: EmploymentAxes{
			Department:               Starting(start, department),
			Fte:                      Starting(start, fte),
			FullTimeNorm:             Starting(start, norm),
			AdditionalHoursThreshold: Starting(start, threshold),
		},
	}
	if _, err := e.Fractions(); err != nil {
		return Employment{}, err
	}
	return e, nil
}

func (e Employment) active(d Date) bool { return d >= e.Start && (!e.End.Valid || d <= e.End.Value) }

func (e Employment) within(from Date) error {
	if !e.active(from) {
		return rule(CodeDateOutsideLifetime, "%s is outside the employment %s", from, e.ID)
	}
	return nil
}

func (e *Employment) SetDepartment(from Date, department uuid.UUID) error {
	if err := e.within(from); err != nil {
		return err
	}
	e.Axes.Department = e.Axes.Department.Set(from, department)
	return nil
}

func (e *Employment) SetFte(from Date, fte Fte) error {
	if err := e.within(from); err != nil {
		return err
	}
	e.Axes.Fte = e.Axes.Fte.Set(from, fte)
	_, err := e.Fractions()
	return err
}

func (e *Employment) SetNorm(from Date, norm Norm) error {
	if err := e.within(from); err != nil {
		return err
	}
	e.Axes.FullTimeNorm = e.Axes.FullTimeNorm.Set(from, norm)
	_, err := e.Fractions()
	return err
}

func (e *Employment) SetThreshold(from Date, minutes Opt[int]) error {
	if minutes.Valid && (minutes.Value < 0 || minutes.Value > maxThreshold) {
		return invalid("additionalHoursThreshold must be between 0 and %d minutes", maxThreshold)
	}
	if err := e.within(from); err != nil {
		return err
	}
	e.Axes.AdditionalHoursThreshold = e.Axes.AdditionalHoursThreshold.Set(from, minutes)
	return nil
}

func (e *Employment) SetDates(start Date, end Opt[Date]) error {
	if end.Valid && end.Value < start {
		return invalid("endDate before startDate")
	}
	axes := e.Axes
	var ok [4]bool
	axes.Department, ok[0] = axes.Department.restart(start)
	axes.Fte, ok[1] = axes.Fte.restart(start)
	axes.FullTimeNorm, ok[2] = axes.FullTimeNorm.restart(start)
	axes.AdditionalHoursThreshold, ok[3] = axes.AdditionalHoursThreshold.restart(start)
	if slices.Contains(ok[:], false) {
		return rule(CodeDateOutsideLifetime, "a timeline entry starts on or before the new start %s", start)
	}
	if end.Valid {
		lastFrom := max(axes.Department.last(), axes.Fte.last(), axes.FullTimeNorm.last(), axes.AdditionalHoursThreshold.last())
		if lastFrom > end.Value {
			return rule(CodeDateOutsideLifetime, "a timeline entry starts after the new end %s", end.Value)
		}
	}
	e.Start, e.End, e.Axes = start, end, axes
	return nil
}

func (e Employment) Fractions() (Axis[Fraction], error) {
	points := make([]Date, 0, len(e.Axes.Fte)+len(e.Axes.FullTimeNorm))
	for _, f := range e.Axes.Fte {
		points = append(points, f.From)
	}
	if slices.ContainsFunc(e.Axes.Fte, func(f Entry[Fte]) bool { return f.Value.WeeklyMinutes > 0 }) {
		for _, n := range e.Axes.FullTimeNorm {
			points = append(points, n.From)
		}
	}
	slices.Sort(points)
	var out Axis[Fraction]
	for _, d := range slices.Compact(points) {
		fte, _ := e.Axes.Fte.At(d)
		f := fte.Fraction
		if fte.WeeklyMinutes > 0 {
			norm, _ := e.Axes.FullTimeNorm.At(d)
			if fte.WeeklyMinutes > norm.WeeklyMinutes {
				return nil, invalid("fte of %d weekly minutes exceeds the full-time norm of %d on %s", fte.WeeklyMinutes, norm.WeeklyMinutes, d)
			}
			f = Fraction{Numerator: fte.WeeklyMinutes, Denominator: norm.WeeklyMinutes}
		}
		out = out.Set(d, reduce(f))
	}
	return out, nil
}

func reduce(f Fraction) Fraction {
	r := big.NewRat(int64(f.Numerator), int64(f.Denominator))
	return Fraction{Numerator: int(r.Num().Int64()), Denominator: int(r.Denom().Int64())}
}

func FteSumWarning(employments []Employment) (Warning, bool) {
	type span struct {
		e         Employment
		fractions Axis[Fraction]
	}
	var (
		spans  []span
		points []Date
	)
	for _, e := range employments {
		fractions, err := e.Fractions()
		if err != nil {
			continue
		}
		spans = append(spans, span{e, fractions})
		points = append(points, e.Start)
		for _, f := range fractions {
			points = append(points, f.From)
		}
	}
	slices.Sort(points)
	for _, d := range slices.Compact(points) {
		sum := new(big.Rat)
		for _, s := range spans {
			if f, ok := s.fractions.At(d); ok && s.e.active(d) {
				sum.Add(sum, big.NewRat(int64(f.Numerator), int64(f.Denominator)))
			}
		}
		if sum.Cmp(big.NewRat(1, 1)) > 0 {
			return Warning{Code: WarningFteSumExceedsOne, Date: Some(d)}, true
		}
	}
	return Warning{}, false
}
