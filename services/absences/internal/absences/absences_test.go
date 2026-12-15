package absences

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
)

func d(y int, m time.Month, day int) time.Time { return time.Date(y, m, day, 0, 0, 0, 0, time.UTC) }

func ptr[T any](v T) *T { return &v }

var (
	leave    = Type{ID: uuid.New(), Behaviour: AnnualLeave, Limit: Pool, Active: true}
	onDemand = Type{ID: uuid.New(), Behaviour: AnnualLeave, Limit: Pool, Active: true, Params: LimitParams{OnDemandDays: ptr(4)}}
	care     = Type{ID: uuid.New(), Behaviour: PaidAbsence, Limit: Annual, Active: true, Params: LimitParams{Unit: ptr(DaysOrHours), Days: ptr(2), Hours: ptr(16)}}
	event    = Type{ID: uuid.New(), Behaviour: PaidAbsence, Limit: PerEvent, Active: true, Params: LimitParams{MaxDays: ptr(2)}}
	off11    = Type{ID: uuid.New(), Behaviour: TimeOffOvertime1, Limit: NoLimit, Active: true}
	off15    = Type{ID: uuid.New(), Behaviour: TimeOffOvertime15, Limit: NoLimit, Active: true}
)

func ctxFor(t *testing.T, fte Fraction, plans map[time.Time]int, entitlements map[int]int, others ...Absence) Context {
	t.Helper()
	root := uuid.New()
	warsaw := "Europe/Warsaw"
	e := Employment{ID: uuid.New(), Start: d(2020, 1, 1),
		Department: []Entry[uuid.UUID]{{From: d(2020, 1, 1), Value: root}},
		Fte:        []Entry[Fraction]{{From: d(2020, 1, 1), Value: fte}},
		Norm:       []Entry[int]{{From: d(2020, 1, 1), Value: 480}}}
	cal := Calendar{Plans: map[Key]int{}, Holidays: map[time.Time]bool{d(2026, 1, 6): true},
		Zones: NewZones([]Department{{ID: root, Parent: []Entry[*uuid.UUID]{{From: d(2000, 1, 1)}}, TimeZone: []Entry[*string]{{From: d(2000, 1, 1), Value: &warsaw}}}})}
	for day, m := range plans {
		cal.Plans[Key{e.ID, day}] = m
	}
	types := map[uuid.UUID]Type{}
	for _, ty := range []Type{leave, onDemand, care, event, off11, off15} {
		types[ty.ID] = ty
	}
	for i := range others {
		others[i].Employment = e.ID
	}
	ents := map[int]Entitlement{}
	for y, days := range entitlements {
		ents[y] = Entitlement{Days: days}
	}
	return Context{Employment: e, Types: types, Others: others, Entitlements: ents, Calendar: cal}
}

func absence(ty Type, from, to time.Time) Absence {
	return Absence{ID: uuid.New(), Type: ty.ID, From: from, To: to, State: Submitted}
}

func codes(ws []Warning) []string {
	var out []string
	for _, w := range ws {
		out = append(out, w.Code)
	}
	return out
}

func TestT22LeaveUsesPlannedHours(t *testing.T) {
	t.Parallel()
	c := ctxFor(t, Fraction{1, 1}, map[time.Time]int{d(2026, 6, 3): 720}, map[int]int{2026: 26})
	a := absence(leave, d(2026, 6, 3), d(2026, 6, 3))
	r, err := Evaluate(c, a)
	if err != nil {
		t.Fatal(err)
	}
	if r.Usage.Total() != 720 || len(r.Blocks) != 0 || len(r.Warnings) != 0 {
		t.Fatalf("result = %+v", r)
	}
	a.State = Approved
	c.Others = []Absence{a}
	b, err := Balance(c, 2026)
	if err != nil {
		t.Fatal(err)
	}
	if b.Entitled != 208*60 || b.Used != 720 || b.Remaining != 196*60 {
		t.Fatalf("balance = %+v", b)
	}
}

func TestT23PoolIsDaysAfterProportionTimesEightHours(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		fte  Fraction
		days int
		want int
	}{{Fraction{1, 2}, 13, 104 * 60}, {Fraction{3, 4}, 20, 160 * 60}, {Fraction{1, 1}, 26, 208 * 60}} {
		ctx := ctxFor(t, c.fte, nil, nil)
		if got := ctx.Employment.PoolMinutes(2026, c.days); got != c.want {
			t.Errorf("%v × %d days = %d min, want %d", c.fte, c.days, got, c.want)
		}
	}
}

func TestLeaveDayFollowsALowerDailyNorm(t *testing.T) {
	t.Parallel()
	c := ctxFor(t, Fraction{1, 1}, nil, nil)
	c.Employment.Norm = []Entry[int]{{From: d(2020, 1, 1), Value: 420}}
	if got := c.Employment.PoolMinutes(2026, 20); got != 20*420 {
		t.Fatalf("pool = %d, want 20 × 7 h", got)
	}
	c.Employment.Norm = []Entry[int]{{From: d(2020, 1, 1), Value: 600}}
	if got := c.Employment.PoolMinutes(2026, 20); got != 20*480 {
		t.Fatalf("pool = %d, want 20 × 8 h for a longer norm", got)
	}
}

func TestT24FifthOnDemandDayBlocked(t *testing.T) {
	t.Parallel()
	var others []Absence
	for _, day := range []int{2, 3, 4, 5} {
		others = append(others, absence(onDemand, d(2026, 3, day), d(2026, 3, day)))
	}
	c := ctxFor(t, Fraction{1, 1}, nil, map[int]int{2026: 26}, others...)
	r, err := Evaluate(c, absence(onDemand, d(2026, 3, 9), d(2026, 3, 9)))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(r.Blocks, BlockOnDemand) {
		t.Fatalf("blocks = %v", r.Blocks)
	}
	others[0].State = Withdrawn
	c = ctxFor(t, Fraction{1, 1}, nil, map[int]int{2026: 26}, others...)
	if r, _ := Evaluate(c, absence(onDemand, d(2026, 3, 9), d(2026, 3, 9))); len(r.Blocks) != 0 {
		t.Fatalf("withdrawn day still counted: %v", r.Blocks)
	}
}

func TestAB01DayWithoutPlanUsesNorm(t *testing.T) {
	t.Parallel()
	c := ctxFor(t, Fraction{1, 2}, nil, map[int]int{2026: 26})
	r, err := Evaluate(c, absence(leave, d(2026, 1, 5), d(2026, 1, 10)))
	if err != nil {
		t.Fatal(err)
	}
	if r.Usage.Total() != 4*240 || r.Usage.Days() != 4 {
		t.Fatalf("usage = %v, want 4 working days of 4 h (6.01 holiday, Saturday)", r.Usage.Minutes)
	}
	if n := len(r.Usage.ByNorm); n != 4 || codes(r.Warnings)[0] != UsageByNorm {
		t.Fatalf("by norm = %d, warnings %v", n, codes(r.Warnings))
	}
}

func TestAB02CarryOverFirstAndOverdue(t *testing.T) {
	t.Parallel()
	used := absence(leave, d(2025, 6, 2), d(2025, 6, 27))
	used.State = Approved
	c := ctxFor(t, Fraction{1, 1}, nil, map[int]int{2025: 26, 2026: 26}, used)
	b, err := Balance(c, 2026)
	if err != nil {
		t.Fatal(err)
	}
	if b.CarryOver != 6*480 {
		t.Fatalf("carry over = %d min, want 6 days (26 - 20)", b.CarryOver)
	}
	r, err := Evaluate(c, absence(leave, d(2026, 10, 5), d(2026, 10, 5)))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(codes(r.Warnings), CarryOverOverdue) {
		t.Fatalf("warnings = %v", codes(r.Warnings))
	}
	c = ctxFor(t, Fraction{1, 1}, nil, map[int]int{2025: 26}, used)
	r, _ = Evaluate(c, absence(leave, d(2026, 3, 2), d(2026, 3, 2)))
	if !slices.Contains(codes(r.Warnings), EntitlementMissing) || len(r.Blocks) != 0 {
		t.Fatalf("missing entitlement: %v %v", codes(r.Warnings), r.Blocks)
	}
}

func TestAB03AnnualDaysOrHours(t *testing.T) {
	t.Parallel()
	first := absence(care, d(2026, 3, 2), d(2026, 3, 2))
	first.Start, first.End, first.Unit = ptr("08:00"), ptr("12:00"), ptr(Hours)
	c := ctxFor(t, Fraction{1, 2}, nil, nil, first)
	second := absence(care, d(2026, 3, 9), d(2026, 3, 9))
	second.Unit = ptr(Days)
	var invalid *InvalidError
	if _, err := Evaluate(c, second); !errors.As(err, &invalid) || invalid.Code != "unit_fixed" {
		t.Fatalf("days after hours = %v", err)
	}
	if got := c.Employment.AnnualHoursMinutes(2026, 16); got != 8*60 {
		t.Fatalf("half-time care limit = %d", got)
	}
	third := absence(care, d(2026, 3, 9), d(2026, 3, 9))
	third.Start, third.End, third.Unit = ptr("08:00"), ptr("13:00"), ptr(Hours)
	r, err := Evaluate(c, third)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(r.Blocks, BlockAnnual) {
		t.Fatalf("4 h + 5 h over 8 h not blocked: %v", r.Blocks)
	}
}

func TestAB04PerEventLimit(t *testing.T) {
	t.Parallel()
	c := ctxFor(t, Fraction{1, 1}, nil, nil)
	r, err := Evaluate(c, absence(event, d(2026, 3, 2), d(2026, 3, 4)))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(r.Blocks, BlockEvent) {
		t.Fatalf("blocks = %v", r.Blocks)
	}
}

func TestAB05HourSpanAndDST(t *testing.T) {
	t.Parallel()
	c := ctxFor(t, Fraction{1, 1}, nil, nil)
	a := absence(event, d(2026, 6, 3), d(2026, 6, 3))
	a.Start, a.End = ptr("12:00"), ptr("16:00")
	from, to, err := c.Calendar.Instants(c.Employment, a)
	if err != nil || !from.Equal(time.Date(2026, 6, 3, 10, 0, 0, 0, time.UTC)) || !to.Equal(time.Date(2026, 6, 3, 14, 0, 0, 0, time.UTC)) {
		t.Fatalf("instants = %s..%s, %v", from, to, err)
	}
	gap := absence(event, d(2026, 3, 29), d(2026, 3, 29))
	gap.Start, gap.End = ptr("02:30"), ptr("04:00")
	var invalid *InvalidError
	if _, err := Evaluate(c, gap); !errors.As(err, &invalid) || invalid.Code != "nonexistent_local_time" {
		t.Fatalf("02:30 on 29.03 = %v", err)
	}
}

func TestOverlapBlocked(t *testing.T) {
	t.Parallel()
	existing := absence(leave, d(2026, 6, 1), d(2026, 6, 5))
	c := ctxFor(t, Fraction{1, 1}, nil, map[int]int{2026: 26}, existing)
	r, err := Evaluate(c, absence(event, d(2026, 6, 5), d(2026, 6, 5)))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(r.Blocks, BlockOverlap) {
		t.Fatalf("blocks = %v", r.Blocks)
	}
}

func TestOpeningBalanceReplacesCarryOverAndCountsUsageOutside(t *testing.T) {
	t.Parallel()
	used := absence(leave, d(2025, 6, 2), d(2025, 7, 7))
	used.State = Approved
	c := ctxFor(t, Fraction{1, 1}, nil, nil, used)
	carried := 5 * 480
	c.Entitlements = map[int]Entitlement{2025: {Days: 26, CarriedOver: &carried}, 2026: {Days: 26, UsedOutside: 3 * 480}}
	b, err := Balance(c, 2026)
	if err != nil {
		t.Fatal(err)
	}
	if b.CarryOver != 5*480 || b.UsedOutside != 3*480 || b.Remaining != (5+26-3)*480 {
		t.Fatalf("balance = %+v, want carry 5 days (5 + 26 - 26 used in 2025), 3 days outside", b)
	}
	explicit := 2 * 480
	c.Entitlements[2026] = Entitlement{Days: 26, CarriedOver: &explicit, UsedOutside: 3 * 480}
	r, err := Evaluate(c, absence(leave, d(2026, 10, 5), d(2026, 10, 5)))
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := Balance(c, 2026); b.CarryOver != explicit || slices.Contains(codes(r.Warnings), CarryOverOverdue) {
		t.Fatalf("carry over %d, warnings %v: the outside usage takes the carry-over first", b.CarryOver, codes(r.Warnings))
	}
}

func TestOnDemandCountsDaysUsedOutside(t *testing.T) {
	t.Parallel()
	inside := []Absence{absence(onDemand, d(2026, 3, 2), d(2026, 3, 2)), absence(onDemand, d(2026, 3, 3), d(2026, 3, 3))}
	c := ctxFor(t, Fraction{1, 1}, nil, map[int]int{2026: 26}, inside...)
	c.Entitlements[2026] = Entitlement{Days: 26, OnDemandOutside: 2}
	r, err := Evaluate(c, absence(onDemand, d(2026, 3, 4), d(2026, 3, 4)))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(r.Blocks, BlockOnDemand) {
		t.Fatalf("blocks = %v, want the fifth on-demand day of the year blocked", r.Blocks)
	}
}
