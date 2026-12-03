package schedules

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

func warsaw(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Warsaw")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func day(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }

func work(shifts ...[2]string) Day {
	out := Day{DayType: Work}
	for _, s := range shifts {
		out.Shifts = append(out.Shifts, Shift{Start: s[0], End: s[1]})
	}
	return out
}

func resolve(t *testing.T, d Day, date time.Time) Day {
	t.Helper()
	r, err := d.Resolve(date, warsaw(t))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestSC01NightShiftInstantsAndDST(t *testing.T) {
	t.Parallel()
	winter := resolve(t, work([2]string{"22:00", "06:00"}), day(2026, time.January, 14))
	if got := winter.Shifts[0]; !got.From.Equal(time.Date(2026, 1, 14, 21, 0, 0, 0, time.UTC)) || !got.To.Equal(time.Date(2026, 1, 15, 5, 0, 0, 0, time.UTC)) {
		t.Fatalf("winter night shift = %s..%s", got.From, got.To)
	}
	spring := resolve(t, work([2]string{"22:00", "06:00"}), day(2026, time.March, 28))
	if got := spring.Shifts[0].To.Sub(*spring.Shifts[0].From); got != 7*time.Hour {
		t.Fatalf("night into summer time lasts %s, want 7h", got)
	}
	autumn := resolve(t, work([2]string{"22:00", "06:00"}), day(2026, time.October, 24))
	if got := autumn.Shifts[0].To.Sub(*autumn.Shifts[0].From); got != 9*time.Hour {
		t.Fatalf("night into winter time lasts %s, want 9h", got)
	}
	ambiguous := resolve(t, work([2]string{"02:30", "08:00"}), day(2026, time.October, 25))
	if !ambiguous.Shifts[0].From.Equal(time.Date(2026, 10, 25, 0, 30, 0, 0, time.UTC)) {
		t.Fatalf("ambiguous 02:30 = %s, want first occurrence 00:30Z", ambiguous.Shifts[0].From)
	}
	_, err := work([2]string{"02:30", "08:00"}).Resolve(day(2026, time.March, 29), warsaw(t))
	var invalid *InvalidDayError
	if !errors.As(err, &invalid) || invalid.Code != "nonexistent_local_time" {
		t.Fatalf("02:30 on 29.03 = %v, want nonexistent_local_time", err)
	}
}

func TestDayValidation(t *testing.T) {
	t.Parallel()
	brk := 600
	cases := map[string]struct {
		day  Day
		code string
	}{
		"work without shifts": {Day{DayType: Work}, "work_day_without_shifts"},
		"unknown type":        {Day{DayType: "holiday"}, "invalid_day_type"},
		"bad time":            {work([2]string{"6:00", "14:00"}), "invalid_shift"},
		"overlap":             {work([2]string{"06:00", "14:00"}, [2]string{"13:00", "18:00"}), "invalid_shift"},
		"break too long":      {Day{DayType: Work, Shifts: []Shift{{Start: "06:00", End: "14:00", BreakMinutes: &brk}}}, "invalid_shift"},
	}
	for name, c := range cases {
		_, err := c.day.Resolve(day(2026, time.June, 3), warsaw(t))
		var invalid *InvalidDayError
		if !errors.As(err, &invalid) || invalid.Code != c.code {
			t.Errorf("%s: %v, want %s", name, err, c.code)
		}
	}
	if _, err := (Day{DayType: DayOff}).Resolve(day(2026, time.June, 3), warsaw(t)); err != nil {
		t.Errorf("day off without shifts: %v", err)
	}
}

func layer(t *testing.T, e uuid.UUID, days map[time.Time]Day) Layer {
	t.Helper()
	out := Layer{}
	for d, v := range days {
		out[Key{Employment: e, Date: d}] = resolve(t, v, d)
	}
	return out
}

func zoneOf(t *testing.T) func(Key) (*time.Location, error) {
	return func(Key) (*time.Location, error) { return warsaw(t), nil }
}

func TestT20DailyRest(t *testing.T) {
	t.Parallel()
	e := uuid.New()
	mon, tue := day(2026, time.June, 1), day(2026, time.June, 2)
	l := layer(t, e, map[time.Time]Day{mon: work([2]string{"14:00", "22:00"}), tue: work([2]string{"06:00", "14:00"})})
	ws, err := Rest([]Key{{e, tue}}, l, zoneOf(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(ws) != 1 || ws[0].Kind != RestDaily || *ws[0].RestMinutes != 480 || !ws[0].Date.Equal(mon) {
		t.Fatalf("warnings = %+v, want one rest_daily 480 on Monday", ws)
	}
	split := layer(t, e, map[time.Time]Day{mon: work([2]string{"06:00", "10:00"}, [2]string{"14:00", "18:00"})})
	if ws, _ := Rest([]Key{{e, mon}}, split, zoneOf(t)); len(ws) != 0 {
		t.Fatalf("split shift with 12h rest after it warned: %+v", ws)
	}
}

func TestSC03WeeklyRest(t *testing.T) {
	t.Parallel()
	e := uuid.New()
	every := map[time.Time]Day{}
	for i := range 7 {
		every[day(2026, time.June, 1+i)] = work([2]string{"06:00", "18:00"})
	}
	ws, err := Rest([]Key{{e, day(2026, time.June, 3)}}, layer(t, e, every), zoneOf(t))
	if err != nil {
		t.Fatal(err)
	}
	weekly := 0
	for _, w := range ws {
		if w.Kind == RestWeekly {
			weekly++
			if !w.Week.Equal(day(2026, time.June, 1)) {
				t.Fatalf("week = %s", w.Week)
			}
		}
	}
	if weekly != 1 {
		t.Fatalf("warnings = %+v, want one rest_weekly", ws)
	}
	delete(every, day(2026, time.June, 6))
	delete(every, day(2026, time.June, 7))
	ws, _ = Rest([]Key{{e, day(2026, time.June, 3)}}, layer(t, e, every), zoneOf(t))
	for _, w := range ws {
		if w.Kind == RestWeekly {
			t.Fatalf("two days off in a row still warned: %+v", w)
		}
	}
}

func TestCollisionsOnlyWithOtherEmployments(t *testing.T) {
	t.Parallel()
	a, b := uuid.New(), uuid.New()
	wed := day(2026, time.June, 3)
	mine := layer(t, b, map[time.Time]Day{wed: work([2]string{"12:00", "16:00"})})
	others := layer(t, a, map[time.Time]Day{wed: work([2]string{"06:00", "14:00"})}).Over(mine)
	ws := Collisions([]Key{{b, wed}}, mine, others.Intervals())
	if len(ws) != 1 || *ws[0].Other != a || !ws[0].From.Equal(time.Date(2026, 6, 3, 4, 0, 0, 0, time.UTC)) {
		t.Fatalf("collisions = %+v", ws)
	}
	touching := layer(t, a, map[time.Time]Day{wed: work([2]string{"06:00", "12:00"})})
	if ws := Collisions([]Key{{b, wed}}, mine, touching.Intervals()); len(ws) != 0 {
		t.Fatalf("touching shifts collided: %+v", ws)
	}
}

func TestZonesInheritAndFollowDepartmentChange(t *testing.T) {
	t.Parallel()
	root, child, other := uuid.New(), uuid.New(), uuid.New()
	warsawName, londonName := "Europe/Warsaw", "Europe/London"
	start := day(2000, time.January, 1)
	z := NewZones([]Department{
		{ID: root, Parent: []Entry[*uuid.UUID]{{From: start}}, TimeZone: []Entry[*string]{{From: start, Value: &warsawName}}},
		{ID: child, Parent: []Entry[*uuid.UUID]{{From: start, Value: &root}}, TimeZone: []Entry[*string]{{From: start}}},
		{ID: other, Parent: []Entry[*uuid.UUID]{{From: start, Value: &root}}, TimeZone: []Entry[*string]{{From: start, Value: &londonName}}},
	})
	e := Employment{ID: uuid.New(), Start: start, Department: []Entry[uuid.UUID]{{From: start, Value: child}, {From: day(2026, time.June, 15), Value: other}}}
	if loc, err := z.Of(e, day(2026, time.June, 14)); err != nil || loc.String() != warsawName {
		t.Fatalf("inherited zone = %v, %v", loc, err)
	}
	if loc, err := z.Of(e, day(2026, time.June, 15)); err != nil || loc.String() != londonName {
		t.Fatalf("zone after move = %v, %v", loc, err)
	}
}
