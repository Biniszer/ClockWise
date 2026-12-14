package organization

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
)

func date(s string) Date {
	d, err := ParseDate(s)
	if err != nil {
		panic(err)
	}
	return d
}

func code(err error) string {
	var r *RuleError
	if errors.As(err, &r) {
		return r.Code
	}
	return ""
}

func TestAxisSetDropsLaterEntriesAndMergesEqualValues(t *testing.T) {
	t.Parallel()
	production, warehouse := uuid.New(), uuid.New()
	a := Starting(date("2026-01-01"), production).Set(date("2026-02-15"), warehouse)
	want := Axis[uuid.UUID]{{date("2026-01-01"), production}, {date("2026-02-15"), warehouse}}
	if !slices.Equal(a, want) {
		t.Fatalf("after move = %v", a)
	}
	a = a.Set(date("2026-02-01"), production)
	if !slices.Equal(a, Axis[uuid.UUID]{{date("2026-01-01"), production}}) {
		t.Fatalf("after reverting = %v", a)
	}
	if v, ok := a.At(date("2025-12-31")); ok {
		t.Fatalf("value before start = %v", v)
	}
}

func TestFteFromWeeklyMinutesFollowsNormChanges(t *testing.T) {
	t.Parallel()
	weekly := 1800
	fte, err := NewFte(nil, &weekly)
	if err != nil {
		t.Fatal(err)
	}
	e, err := NewEmployment(uuid.New(), uuid.New(), date("2026-01-01"), Opt[Date]{}, uuid.New(), fte, DefaultNorm, Opt[int]{})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.SetNorm(date("2026-06-01"), Norm{DailyMinutes: 420, WeeklyMinutes: 2100}); err != nil {
		t.Fatal(err)
	}
	got, err := e.Fractions()
	if err != nil {
		t.Fatal(err)
	}
	want := Axis[Fraction]{{date("2026-01-01"), Fraction{3, 4}}, {date("2026-06-01"), Fraction{6, 7}}}
	if !slices.Equal(got, want) {
		t.Fatalf("fractions = %v", got)
	}
	if err := e.SetNorm(date("2026-09-01"), Norm{DailyMinutes: 300, WeeklyMinutes: 1500}); err == nil {
		t.Fatal("fte above the full-time norm accepted")
	}
}

func TestFteSumWarningPointsAtTheFirstOverlappingDay(t *testing.T) {
	t.Parallel()
	person := uuid.New()
	employment := func(start string, end Opt[Date], f Fraction) Employment {
		e, err := NewEmployment(uuid.New(), person, date(start), end, uuid.New(), Fte{Fraction: f}, DefaultNorm, Opt[int]{})
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	first := employment("2026-01-01", Opt[Date]{}, Fraction{3, 4})
	second := employment("2026-04-01", Opt[Date]{}, Fraction{1, 2})
	w, ok := FteSumWarning([]Employment{first, second})
	if !ok || w.Date != Some(date("2026-04-01")) {
		t.Fatalf("warning = %v, %v", w, ok)
	}
	first = employment("2026-01-01", Some(date("2026-03-31")), Fraction{3, 4})
	if w, ok := FteSumWarning([]Employment{first, second}); ok {
		t.Fatalf("warning without overlap = %v", w)
	}
}

func TestSetDatesMovesFirstEntriesAndRejectsCutEntries(t *testing.T) {
	t.Parallel()
	e, err := NewEmployment(uuid.New(), uuid.New(), date("2026-01-01"), Opt[Date]{}, uuid.New(), Fte{Fraction: Fraction{1, 1}}, DefaultNorm, Opt[int]{})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.SetDepartment(date("2026-03-01"), uuid.New()); err != nil {
		t.Fatal(err)
	}
	if err := e.SetDates(date("2025-12-01"), Opt[Date]{}); err != nil {
		t.Fatal(err)
	}
	if e.Axes.Fte[0].From != date("2025-12-01") || e.Axes.Department[0].From != date("2025-12-01") {
		t.Fatalf("axes not moved: %+v", e.Axes)
	}
	if code(e.SetDates(date("2026-03-01"), Opt[Date]{})) != CodeDateOutsideLifetime {
		t.Fatal("start on a later entry accepted")
	}
	if code(e.SetDates(date("2025-12-01"), Some(date("2026-02-28")))) != CodeDateOutsideLifetime {
		t.Fatal("end before a later entry accepted")
	}
	if code(e.SetDepartment(date("2025-11-30"), uuid.New())) != CodeDateOutsideLifetime {
		t.Fatal("change before start accepted")
	}
}

func TestTreeRules(t *testing.T) {
	t.Parallel()
	warsaw := Some("Europe/Warsaw")
	start := date("2026-01-01")
	company, _ := NewDepartment(uuid.New(), "Firma", start, Opt[uuid.UUID]{}, warsaw)
	plant, _ := NewDepartment(uuid.New(), "Zakład", start, Some(company.ID), Opt[string]{})
	production, _ := NewDepartment(uuid.New(), "Produkcja", start, Some(plant.ID), Opt[string]{})
	if err := ValidateTree([]Department{company, plant, production}); err != nil {
		t.Fatal(err)
	}

	cycle := company
	if err := cycle.SetParent(date("2026-07-01"), Some(production.ID)); err != nil {
		t.Fatal(err)
	}
	if got := code(ValidateTree([]Department{cycle, plant, production})); got != CodeDepartmentCycle {
		t.Fatalf("cycle = %q", got)
	}

	second, _ := NewDepartment(uuid.New(), "Druga", start, Opt[uuid.UUID]{}, warsaw)
	if got := code(ValidateTree([]Department{company, plant, production, second})); got != CodeMultipleRoots {
		t.Fatalf("two roots = %q", got)
	}

	noZone := company
	if err := noZone.SetTimeZone(date("2026-03-01"), Opt[string]{}); err != nil {
		t.Fatal(err)
	}
	if got := code(ValidateTree([]Department{noZone, plant, production})); got != CodeRootTimeZoneMissing {
		t.Fatalf("root without zone = %q", got)
	}

	moved := production
	if err := moved.SetParent(date("2026-07-01"), Some(company.ID)); err != nil {
		t.Fatal(err)
	}
	if err := ValidateTree([]Department{company, plant, moved}); err != nil {
		t.Fatalf("reorganisation: %v", err)
	}

	late, _ := NewDepartment(uuid.New(), "Magazyn", date("2026-03-01"), Some(company.ID), Opt[string]{})
	early := production
	if err := early.SetParent(date("2026-02-01"), Some(late.ID)); err != nil {
		t.Fatal(err)
	}
	if got := code(ValidateTree([]Department{company, plant, early, late})); got != CodeDepartmentNotStarted {
		t.Fatalf("parent before it starts = %q", got)
	}

	if _, err := NewDepartment(uuid.New(), "X", start, Opt[uuid.UUID]{}, Some("Mars/Olympus")); err == nil {
		t.Fatal("unknown time zone accepted")
	}
}

func TestEaster(t *testing.T) {
	t.Parallel()
	for year, want := range map[int]string{
		1900: "1900-04-15", 1961: "1961-04-02", 2000: "2000-04-23", 2008: "2008-03-23", 2011: "2011-04-24",
		2019: "2019-04-21", 2024: "2024-03-31", 2025: "2025-04-20", 2026: "2026-04-05", 2038: "2038-04-25",
		2100: "2100-03-28", 2200: "2200-04-06",
	} {
		if got := Easter(year); got != date(want) {
			t.Errorf("Easter(%d) = %s, want %s", year, got, want)
		}
	}
}

func TestPolishHolidays(t *testing.T) {
	t.Parallel()
	days, err := PolishHolidays(2026)
	if err != nil {
		t.Fatal(err)
	}
	if len(days) != 14 {
		t.Fatalf("2026 has %d holidays", len(days))
	}
	for _, h := range days {
		if h.Source != HolidayGenerated {
			t.Errorf("%s has source %q", h.Date, h.Source)
		}
	}
	for _, want := range []string{"2026-04-05", "2026-04-06", "2026-05-24", "2026-06-04", "2026-12-24"} {
		if !slices.ContainsFunc(days, func(h Holiday) bool { return h.Date == date(want) }) {
			t.Errorf("missing %s", want)
		}
	}
	if days, _ := PolishHolidays(2024); len(days) != 13 {
		t.Fatalf("2024 has %d holidays", len(days))
	}
	if _, err := PolishHolidays(2201); err == nil {
		t.Fatal("2201 accepted")
	}
}

func TestReconcileHolidays(t *testing.T) {
	t.Parallel()
	current := []Holiday{
		{Date: date("2026-01-01"), Name: "Nowy Rok", Source: HolidayGenerated},
		{Date: date("2026-01-06"), Name: "Trzech Króli"},
		{Date: date("2026-05-01"), Name: "Święto Pracy", Source: HolidayManual},
	}

	days, changed := ReconcileHolidays(current, []Holiday{
		{Date: date("2026-01-01"), Name: "Nowy Rok"},
		{Date: date("2026-01-06"), Name: "Trzech Króli", Source: HolidayManual},
		{Date: date("2026-05-01"), Name: "Święto Pracy", Source: HolidayGenerated},
	})
	want := []Holiday{
		{Date: date("2026-01-01"), Name: "Nowy Rok", Source: HolidayGenerated},
		{Date: date("2026-01-06"), Name: "Trzech Króli", Source: HolidayGenerated},
		{Date: date("2026-05-01"), Name: "Święto Pracy", Source: HolidayManual},
	}
	if !slices.Equal(days, want) {
		t.Errorf("same list: days = %v", days)
	}
	if len(changed) != 0 {
		t.Errorf("same list: changed = %v", changed)
	}

	days, changed = ReconcileHolidays(current, []Holiday{
		{Date: date("2026-01-01"), Name: "Nowy Rok"},
		{Date: date("2026-01-06"), Name: "Objawienie"},
		{Date: date("2026-11-12"), Name: "Dzień wolny"},
	})
	want = []Holiday{
		{Date: date("2026-01-01"), Name: "Nowy Rok", Source: HolidayGenerated},
		{Date: date("2026-01-06"), Name: "Objawienie", Source: HolidayManual},
		{Date: date("2026-11-12"), Name: "Dzień wolny", Source: HolidayManual},
	}
	if !slices.Equal(days, want) {
		t.Errorf("changed list: days = %v", days)
	}
	if got := []Date{date("2026-01-06"), date("2026-05-01"), date("2026-11-12")}; !slices.Equal(changed, got) {
		t.Errorf("changed list: changed = %v", changed)
	}

	snapshot := slices.Clone(current)
	ReconcileHolidays(current, []Holiday{{Date: date("2026-01-01"), Name: "Nowy Rok"}})
	if !slices.Equal(current, snapshot) {
		t.Errorf("current mutated: %v", current)
	}
}

func TestRolePermissionsComeFromTheCatalog(t *testing.T) {
	t.Parallel()
	catalog := []string{"a.b", "c.d"}
	r, err := NewRole(uuid.New(), "R", []string{"c.d", "a.b", "c.d"}, catalog)
	if err != nil || !slices.Equal(r.Permissions, []string{"a.b", "c.d"}) {
		t.Fatalf("role = %v, %v", r, err)
	}
	if _, err := NewRole(uuid.New(), "R", []string{"foo.bar"}, catalog); code(err) != CodeUnknownPermission {
		t.Fatalf("unknown permission = %v", err)
	}
}

func TestDateRoundTrip(t *testing.T) {
	t.Parallel()
	d := NewDate(2026, time.February, 28)
	if d.String() != "2026-02-28" || DateOf(d.Time()) != d || date("1969-12-31") != -1 {
		t.Fatalf("date = %s", d)
	}
}

func TestRootToday(t *testing.T) {
	t.Parallel()
	dept := func(start string, parent Opt[uuid.UUID], tz Opt[string]) Department {
		d, err := NewDepartment(uuid.New(), "D", date(start), parent, tz)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	la := dept("2025-01-01", Opt[uuid.UUID]{}, Some("America/Los_Angeles"))
	kiritimati := dept("2025-01-01", Opt[uuid.UUID]{}, Some("Pacific/Kiritimati"))
	child := dept("2025-01-01", Some(la.ID), Opt[string]{})
	later := dept("2027-01-01", Opt[uuid.UUID]{}, Some("Pacific/Kiritimati"))
	noon := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name  string
		roots []Department
		now   time.Time
		want  string
	}{
		{"one root", []Department{la}, noon, "2026-10-31"},
		{"latest root wins, children ignored", []Department{la, kiritimati, child}, noon, "2026-11-01"},
		{"no roots", nil, noon, "2026-10-31"},
		{"root date behind UTC", []Department{la}, time.Date(2026, 10, 31, 3, 0, 0, 0, time.UTC), "2026-10-30"},
		{"not started root ignored", []Department{la, later}, noon, "2026-10-31"},
	} {
		if got := RootToday(c.roots, c.now); got != date(c.want) {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}
