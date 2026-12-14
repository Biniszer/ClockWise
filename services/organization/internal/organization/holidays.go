package organization

import (
	"slices"
	"time"
)

type HolidaySource string

const (
	HolidayGenerated HolidaySource = "generated"
	HolidayManual    HolidaySource = "manual"
)

type Holiday struct {
	Date   Date          `json:"date"`
	Name   string        `json:"name"`
	Source HolidaySource `json:"source"`
}

type Holidays struct {
	Year    int
	Days    []Holiday
	Version int64
}

const (
	firstHolidayYear = 1900
	lastHolidayYear  = 2200
)

func checkYear(year int) error {
	if year < firstHolidayYear || year > lastHolidayYear {
		return invalid("year %d outside %d-%d", year, firstHolidayYear, lastHolidayYear)
	}
	return nil
}

func PolishHolidays(year int) ([]Holiday, error) {
	if err := checkYear(year); err != nil {
		return nil, err
	}
	easter := Easter(year)
	day := func(m time.Month, d int, name string) Holiday {
		return Holiday{Date: NewDate(year, m, d), Name: name, Source: HolidayGenerated}
	}
	days := []Holiday{
		day(time.January, 1, "Nowy Rok"),
		{Date: easter, Name: "Wielkanoc", Source: HolidayGenerated},
		{Date: easter + 1, Name: "Poniedziałek Wielkanocny", Source: HolidayGenerated},
		day(time.May, 1, "Święto Pracy"),
		day(time.May, 3, "Święto Konstytucji 3 Maja"),
		{Date: easter + 49, Name: "Zielone Świątki", Source: HolidayGenerated},
		{Date: easter + 60, Name: "Boże Ciało", Source: HolidayGenerated},
		day(time.August, 15, "Wniebowzięcie Najświętszej Maryi Panny"),
		day(time.November, 1, "Wszystkich Świętych"),
		day(time.November, 11, "Narodowe Święto Niepodległości"),
		day(time.December, 25, "Boże Narodzenie (pierwszy dzień)"),
		day(time.December, 26, "Boże Narodzenie (drugi dzień)"),
	}
	if year >= 2011 {
		days = append(days, day(time.January, 6, "Święto Trzech Króli"))
	}
	if year >= 2025 {
		days = append(days, day(time.December, 24, "Wigilia Bożego Narodzenia"))
	}
	slices.SortFunc(days, func(a, b Holiday) int { return int(a.Date - b.Date) })
	return days, nil
}

func ReconcileHolidays(current, next []Holiday) (days []Holiday, changed []Date) {
	curByDate := make(map[Date]Holiday, len(current))
	for _, h := range current {
		curByDate[h.Date] = h
	}
	nextByDate := make(map[Date]Holiday, len(next))
	days = make([]Holiday, len(next))
	for i, h := range next {
		nextByDate[h.Date] = h
		if cur, ok := curByDate[h.Date]; ok && cur.Name == h.Name {
			if cur.Source == "" {
				cur.Source = HolidayGenerated
			}
			h.Source = cur.Source
		} else {
			h.Source = HolidayManual
		}
		days[i] = h
	}
	seen := map[Date]bool{}
	add := func(d Date) {
		if !seen[d] {
			seen[d] = true
			changed = append(changed, d)
		}
	}
	for d, cur := range curByDate {
		if n, ok := nextByDate[d]; !ok || n.Name != cur.Name {
			add(d)
		}
	}
	for d, n := range nextByDate {
		if c, ok := curByDate[d]; !ok || c.Name != n.Name {
			add(d)
		}
	}
	slices.SortFunc(changed, func(a, b Date) int { return int(a - b) })
	return days, changed
}

func Easter(year int) Date {
	a := year % 19
	b, c := year/100, year%100
	d, e := b/4, b%4
	f := (b + 8) / 25
	g := (b - f + 1) / 3
	h := (19*a + b - d - g + 15) % 30
	i, k := c/4, c%4
	l := (32 + 2*e + 2*i - h - k) % 7
	m := (a + 11*h + 22*l) / 451
	month := (h + l - 7*m + 114) / 31
	dayOfMonth := (h+l-7*m+114)%31 + 1
	return NewDate(year, time.Month(month), dayOfMonth)
}

func CheckHolidays(year int, days []Holiday) ([]Holiday, error) {
	if err := checkYear(year); err != nil {
		return nil, err
	}
	out := slices.Clone(days)
	for _, h := range out {
		if h.Date.Year() != year {
			return nil, invalid("holiday %s is outside %d", h.Date, year)
		}
		if h.Name == "" {
			return nil, invalid("holiday %s has no name", h.Date)
		}
	}
	slices.SortFunc(out, func(a, b Holiday) int { return int(a.Date - b.Date) })
	for i := 1; i < len(out); i++ {
		if out[i].Date == out[i-1].Date {
			return nil, invalid("holiday %s listed twice", out[i].Date)
		}
	}
	return out, nil
}
