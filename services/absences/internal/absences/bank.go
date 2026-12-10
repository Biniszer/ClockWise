package absences

import "time"

const TimeBankExceeded = "time_bank_exceeded"

type Bank struct {
	Minutes int
	AsOf    time.Time
}

type BankBalance struct {
	Minutes, Planned int
	AsOf             *time.Time
}

func pickup(b Behaviour, minutes int) int {
	if b == TimeOffOvertime15 {
		return minutes * 2 / 3
	}
	return minutes
}

func (c Context) drawn(a Absence, pending func(day time.Time) bool) (int, error) {
	b := c.Types[a.Type].Behaviour
	if b != TimeOffOvertime1 && b != TimeOffOvertime15 {
		return 0, nil
	}
	u, err := c.Calendar.Usage(c.Employment, a)
	if err != nil {
		return 0, err
	}
	total := 0
	for d, m := range u.Minutes {
		if pending(d) {
			total += pickup(b, m)
		}
	}
	return total, nil
}

func (c Context) planned(except Absence) (int, error) {
	total := 0
	for _, o := range c.Others {
		if o.ID == except.ID || !o.Counts() {
			continue
		}
		n, err := c.drawn(o, func(d time.Time) bool {
			return o.State == Submitted || c.Bank == nil || d.After(c.Bank.AsOf)
		})
		if err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}

func (r *Result) bank(c Context, a Absence) error {
	need, err := c.drawn(a, func(time.Time) bool { return true })
	if err != nil || need == 0 {
		return err
	}
	planned, err := c.planned(a)
	if err != nil {
		return err
	}
	balance := 0
	if c.Bank != nil {
		balance = c.Bank.Minutes
	}
	if short := need + planned - balance; short > 0 {
		r.Warnings = append(r.Warnings, Warning{Code: TimeBankExceeded, Minutes: &short})
	}
	return nil
}

func TimeBank(c Context) (BankBalance, error) {
	planned, err := c.planned(Absence{})
	if err != nil {
		return BankBalance{}, err
	}
	b := BankBalance{Planned: planned}
	if c.Bank != nil {
		b.Minutes = c.Bank.Minutes
		asOf := c.Bank.AsOf
		b.AsOf = &asOf
	}
	return b, nil
}
