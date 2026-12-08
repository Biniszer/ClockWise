package localtime

import (
	"errors"
	"fmt"
	"time"
)

var (
	ErrInvalidClock = errors.New("not HH:MM")
	ErrNonexistent  = errors.New("local time does not exist")
)

func Clock(s string) (hour, minute int, err error) {
	if _, err := fmt.Sscanf(s, "%02d:%02d", &hour, &minute); err != nil || len(s) != 5 || hour > 23 || minute > 59 {
		return 0, 0, fmt.Errorf("%w: %q", ErrInvalidClock, s)
	}
	return hour, minute, nil
}

func Local(date time.Time, clock string, loc *time.Location) (time.Time, error) {
	h, m, err := Clock(clock)
	if err != nil {
		return time.Time{}, err
	}
	t := time.Date(date.Year(), date.Month(), date.Day(), h, m, 0, 0, loc)
	if t.Hour() != h || t.Minute() != m || t.Day() != date.Day() {
		return time.Time{}, fmt.Errorf("%w: %s %s in %s", ErrNonexistent, date.Format(time.DateOnly), clock, loc)
	}
	if earlier := t.Add(-time.Hour); earlier.Hour() == h && earlier.Minute() == m && earlier.Day() == date.Day() {
		t = earlier
	}
	return t.UTC(), nil
}

func Span(date time.Time, start, end string, loc *time.Location) (time.Time, time.Time, error) {
	from, err := Local(date, start, loc)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	sh, sm, _ := Clock(start)
	eh, em, err := Clock(end)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	endDate := date
	if eh*60+em <= sh*60+sm {
		endDate = date.AddDate(0, 0, 1)
	}
	to, err := Local(endDate, end, loc)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	return from, to, nil
}
