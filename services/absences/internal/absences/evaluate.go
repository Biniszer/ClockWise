package absences

import (
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"
)

const (
	OverPool           = "over_pool"
	CarryOverOverdue   = "carry_over_overdue"
	EntitlementMissing = "entitlement_missing"
	UsageByNorm        = "usage_by_norm"

	BlockOverlap  = "overlapping_absence"
	BlockOnDemand = "on_demand_exceeded"
	BlockAnnual   = "annual_limit_exceeded"
	BlockEvent    = "event_limit_exceeded"
)

type Warning struct {
	Code    string     `json:"code"`
	Date    *time.Time `json:"date,omitempty"`
	Minutes *int       `json:"minutes,omitempty"`
}

type Context struct {
	Employment   Employment
	Types        map[uuid.UUID]Type
	Others       []Absence
	Entitlements map[int]Entitlement
	HistoryFrom  int
	Calendar     Calendar
	Bank         *Bank
}

type Result struct {
	Usage    Usage
	Warnings []Warning
	Blocks   []string
}

func Validate(a Absence, t Type) error {
	if a.To.Before(a.From) {
		return invalid("invalid_range", "%s after %s", a.From.Format(time.DateOnly), a.To.Format(time.DateOnly))
	}
	if a.Hourly() {
		if !a.From.Equal(a.To) {
			return invalid("invalid_range", "hours only within one day")
		}
		if *a.End <= *a.Start {
			return invalid("invalid_time", "%s-%s", *a.Start, *a.End)
		}
	}
	if t.Behaviour == DayOffCompensation && a.ForDate == nil {
		return invalid("for_date_required", "day_off_compensation needs forDate")
	}
	if t.Limit == Annual && t.Params.Unit != nil && *t.Params.Unit == DaysOrHours && a.Unit == nil {
		return invalid("unit_required", "choose days or hours")
	}
	if a.Unit != nil && *a.Unit == Days && a.Hourly() {
		return invalid("invalid_unit", "days unit needs whole days")
	}
	return nil
}

func overlaps(a, b Absence) bool {
	if a.To.Before(b.From) || b.To.Before(a.From) {
		return false
	}
	if a.Hourly() && b.Hourly() {
		return *a.Start < *b.End && *b.Start < *a.End
	}
	return true
}

type use struct {
	date    time.Time
	minutes int
	mine    bool
	absence Absence
}

func Evaluate(ctx Context, a Absence) (Result, error) {
	t := ctx.Types[a.Type]
	if err := Validate(a, t); err != nil {
		return Result{}, err
	}
	usage, err := ctx.Calendar.Usage(ctx.Employment, a)
	if err != nil {
		return Result{}, err
	}
	r := Result{Usage: usage}
	for _, d := range usage.ByNorm {
		day := d
		r.Warnings = append(r.Warnings, Warning{Code: UsageByNorm, Date: &day})
	}
	var uses []use
	for _, o := range ctx.Others {
		if o.ID == a.ID || !o.Counts() {
			continue
		}
		if overlaps(a, o) && !slices.Contains(r.Blocks, BlockOverlap) {
			r.Blocks = append(r.Blocks, BlockOverlap)
		}
		u, err := ctx.Calendar.Usage(ctx.Employment, o)
		if err != nil {
			return Result{}, err
		}
		for d, m := range u.Minutes {
			uses = append(uses, use{date: d, minutes: m, absence: o})
		}
	}
	for d, m := range usage.Minutes {
		uses = append(uses, use{date: d, minutes: m, mine: true, absence: a})
	}
	slices.SortFunc(uses, func(x, y use) int { return x.date.Compare(y.date) })
	years := map[int]bool{}
	for d := range usage.Minutes {
		years[d.Year()] = true
	}
	for _, year := range slices.Sorted(maps.Keys(years)) {
		switch t.Limit {
		case Pool:
			r.pool(ctx, uses, year)
			if t.Params.OnDemandDays != nil && daysOf(uses, year, func(x Absence) bool { return x.Type == t.ID })+ctx.Entitlements[year].OnDemandOutside > *t.Params.OnDemandDays {
				r.Blocks = append(r.Blocks, BlockOnDemand)
			}
		case Annual:
			if err := r.annual(ctx, t, a, uses, year); err != nil {
				return Result{}, err
			}
		case PerEvent, NoLimit:
		}
	}
	if t.Limit == PerEvent && usage.Days() > *t.Params.MaxDays {
		r.Blocks = append(r.Blocks, BlockEvent)
	}
	if err := r.bank(ctx, a); err != nil {
		return Result{}, err
	}
	return r, nil
}

func daysOf(uses []use, year int, match func(Absence) bool) int {
	n := 0
	for _, u := range uses {
		if u.date.Year() == year && u.minutes > 0 && match(u.absence) {
			n++
		}
	}
	return n
}

func (c Context) poolUsed(uses []use, year int) int {
	total := 0
	for _, u := range uses {
		if u.date.Year() == year && c.Types[u.absence.Type].Limit == Pool {
			total += u.minutes
		}
	}
	return total
}

func (c Context) carryInto(uses []use, year int) int {
	if e, ok := c.Entitlements[year]; ok && e.CarriedOver != nil {
		return *e.CarriedOver
	}
	prev, ok := c.Entitlements[year-1]
	if !ok || year-1 < c.HistoryFrom {
		return 0
	}
	return max(0, c.carryInto(uses, year-1)+c.Employment.PoolMinutes(year-1, prev.Days)-prev.UsedOutside-c.poolUsed(uses, year-1))
}

func (r *Result) pool(ctx Context, uses []use, year int) {
	ent, set := ctx.Entitlements[year]
	if !set {
		r.Warnings = append(r.Warnings, Warning{Code: EntitlementMissing})
	}
	pool := ctx.Employment.PoolMinutes(year, ent.Days)
	carry := ctx.carryInto(uses, year)
	deadline := time.Date(year, time.September, 30, 0, 0, 0, 0, time.UTC)
	left, total, mine := max(0, carry-ent.UsedOutside), ent.UsedOutside, false
	for _, u := range uses {
		if u.date.Year() != year || ctx.Types[u.absence.Type].Limit != Pool {
			continue
		}
		take := min(left, u.minutes)
		left -= take
		total += u.minutes
		if u.mine {
			mine = mine || u.minutes > 0
			if take > 0 && u.date.After(deadline) {
				day := u.date
				r.Warnings = append(r.Warnings, Warning{Code: CarryOverOverdue, Date: &day})
			}
		}
	}
	if over := total - carry - pool; mine && over > 0 {
		r.Warnings = append(r.Warnings, Warning{Code: OverPool, Minutes: &over})
	}
}

func (r *Result) annual(ctx Context, t Type, a Absence, uses []use, year int) error {
	unit := *t.Params.Unit
	if unit == DaysOrHours {
		for _, u := range uses {
			if !u.mine && u.date.Year() == year && u.absence.Type == t.ID && u.absence.Unit != nil && *u.absence.Unit != *a.Unit {
				return invalid("unit_fixed", "this year uses %s", *u.absence.Unit)
			}
		}
		unit = *a.Unit
	}
	same := func(x Absence) bool { return x.Type == t.ID }
	switch unit {
	case Days:
		if daysOf(uses, year, same) > *t.Params.Days {
			r.Blocks = append(r.Blocks, BlockAnnual)
		}
	case Hours:
		used := 0
		for _, u := range uses {
			if u.date.Year() == year && same(u.absence) {
				used += u.minutes
			}
		}
		if used > ctx.Employment.AnnualHoursMinutes(year, *t.Params.Hours) {
			r.Blocks = append(r.Blocks, BlockAnnual)
		}
	case DaysOrHours:
	}
	return nil
}

type PoolBalance struct {
	Entitled, CarryOver, UsedOutside, Used, Remaining int
	Deadline                                          time.Time
	Set                                               bool
}

func Balance(ctx Context, year int) (PoolBalance, error) {
	var uses []use
	for _, o := range ctx.Others {
		if !o.Counts() || ctx.Types[o.Type].Limit != Pool {
			continue
		}
		u, err := ctx.Calendar.Usage(ctx.Employment, o)
		if err != nil {
			return PoolBalance{}, err
		}
		for d, m := range u.Minutes {
			uses = append(uses, use{date: d, minutes: m, absence: o})
		}
	}
	ent, set := ctx.Entitlements[year]
	b := PoolBalance{Entitled: ctx.Employment.PoolMinutes(year, ent.Days), Set: set, UsedOutside: ent.UsedOutside,
		Deadline: time.Date(year, time.September, 30, 0, 0, 0, 0, time.UTC), Used: ctx.poolUsed(uses, year), CarryOver: ctx.carryInto(uses, year)}
	b.Remaining = b.Entitled + b.CarryOver - b.UsedOutside - b.Used
	return b, nil
}

func AnnualUsed(ctx Context, t Type, year int) (Unit, int, int, error) {
	unit := *t.Params.Unit
	if unit == DaysOrHours {
		for _, o := range ctx.Others {
			if o.Counts() && o.Type == t.ID && o.Unit != nil && o.From.Year() == year {
				unit = *o.Unit
				break
			}
		}
	}
	if unit == DaysOrHours {
		return unit, 0, 0, nil
	}
	used := 0
	for _, o := range ctx.Others {
		if !o.Counts() || o.Type != t.ID {
			continue
		}
		u, err := ctx.Calendar.Usage(ctx.Employment, o)
		if err != nil {
			return "", 0, 0, err
		}
		for d, m := range u.Minutes {
			switch {
			case d.Year() != year:
			case unit == Days && m > 0:
				used++
			case unit == Hours:
				used += m
			}
		}
	}
	if unit == Days {
		return Days, used, *t.Params.Days, nil
	}
	return Hours, used, ctx.Employment.AnnualHoursMinutes(year, *t.Params.Hours), nil
}
