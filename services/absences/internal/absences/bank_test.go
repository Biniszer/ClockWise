package absences

import (
	"slices"
	"testing"
	"time"
)

func hours(ty Type, day time.Time, start, end string, state State) Absence {
	a := absence(ty, day, day)
	a.Start, a.End, a.State = &start, &end, state
	return a
}

func shortfall(t *testing.T, c Context, a Absence) *int {
	t.Helper()
	r, err := Evaluate(c, a)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Blocks) != 0 {
		t.Fatalf("blocks = %v", r.Blocks)
	}
	for _, w := range r.Warnings {
		if w.Code == TimeBankExceeded {
			return w.Minutes
		}
	}
	return nil
}

func TestT25PickupOverBalanceOnlyWarns(t *testing.T) {
	t.Parallel()
	c := ctxFor(t, Fraction{1, 1}, nil, nil)
	c.Bank = &Bank{Minutes: 120, AsOf: d(2026, 6, 1)}
	if m := shortfall(t, c, hours(off11, d(2026, 6, 10), "08:00", "12:00", Submitted)); m == nil || *m != 120 {
		t.Fatalf("shortfall = %v, want 120", m)
	}
}

func TestPickupAtOneAndAHalfDrawsTwoThirds(t *testing.T) {
	t.Parallel()
	c := ctxFor(t, Fraction{1, 1}, nil, nil)
	c.Bank = &Bank{Minutes: 120, AsOf: d(2026, 6, 1)}
	if m := shortfall(t, c, hours(off15, d(2026, 6, 10), "08:00", "11:00", Submitted)); m != nil {
		t.Fatalf("3 h at 1:1.5 = 2 h from the bank, shortfall %d", *m)
	}
	if m := shortfall(t, c, hours(off15, d(2026, 6, 10), "08:00", "11:03", Submitted)); m == nil || *m != 2 {
		t.Fatalf("shortfall = %v, want 2", m)
	}
}

func TestPlannedPickupsCountOnlyWhenNotInTheBalanceYet(t *testing.T) {
	t.Parallel()
	c := ctxFor(t, Fraction{1, 1}, nil, nil,
		hours(off11, d(2026, 5, 20), "08:00", "09:00", Approved),
		hours(off11, d(2026, 6, 5), "08:00", "09:00", Approved),
		hours(off11, d(2026, 5, 21), "08:00", "09:00", Submitted),
		hours(off11, d(2026, 6, 6), "08:00", "09:00", Rejected),
		hours(leave, d(2026, 6, 8), "08:00", "09:00", Approved))
	c.Bank = &Bank{Minutes: 180, AsOf: d(2026, 6, 1)}
	b, err := TimeBank(c)
	if err != nil {
		t.Fatal(err)
	}
	if b.Minutes != 180 || b.Planned != 120 || b.AsOf == nil || !b.AsOf.Equal(d(2026, 6, 1)) {
		t.Fatalf("bank = %+v", b)
	}
	if m := shortfall(t, c, hours(off11, d(2026, 6, 10), "08:00", "09:01", Submitted)); m == nil || *m != 1 {
		t.Fatalf("shortfall = %v, want 1", m)
	}
}

func TestNoBankCopyMeansZeroBalance(t *testing.T) {
	t.Parallel()
	c := ctxFor(t, Fraction{1, 1}, nil, nil)
	if m := shortfall(t, c, hours(off11, d(2026, 6, 10), "08:00", "08:30", Submitted)); m == nil || *m != 30 {
		t.Fatalf("shortfall = %v, want 30", m)
	}
	r, err := Evaluate(c, hours(leave, d(2026, 6, 10), "08:00", "08:30", Submitted))
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(codes(r.Warnings), TimeBankExceeded) {
		t.Fatalf("leave warned about the bank: %v", r.Warnings)
	}
}
