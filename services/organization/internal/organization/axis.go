package organization

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"
)

type Date int64

const secondsPerDay = 24 * 60 * 60

func NewDate(year int, month time.Month, day int) Date {
	return Date(time.Date(year, month, day, 0, 0, 0, 0, time.UTC).Unix() / secondsPerDay)
}

func DateOf(t time.Time) Date {
	y, m, d := t.Date()
	return NewDate(y, m, d)
}

func ParseDate(s string) (Date, error) {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		return 0, fmt.Errorf("parse date %q: %w", s, err)
	}
	return DateOf(t), nil
}

func (d Date) Time() time.Time { return time.Unix(int64(d)*secondsPerDay, 0).UTC() }

func (d Date) Year() int { return d.Time().Year() }

func (d Date) String() string { return d.Time().Format(time.DateOnly) }

func (d Date) MarshalText() ([]byte, error) { return []byte(d.String()), nil }

func (d *Date) UnmarshalText(b []byte) error {
	v, err := ParseDate(string(b))
	if err != nil {
		return err
	}
	*d = v
	return nil
}

type Opt[T comparable] struct {
	Value T
	Valid bool
}

func Some[T comparable](v T) Opt[T] { return Opt[T]{Value: v, Valid: true} }

func OptOf[T comparable](p *T) Opt[T] {
	if p == nil {
		return Opt[T]{}
	}
	return Some(*p)
}

func (o Opt[T]) Ptr() *T {
	if !o.Valid {
		return nil
	}
	v := o.Value
	return &v
}

func (o Opt[T]) MarshalJSON() ([]byte, error) {
	if !o.Valid {
		return []byte("null"), nil
	}
	return json.Marshal(o.Value)
}

func (o *Opt[T]) UnmarshalJSON(b []byte) error {
	if bytes.Equal(b, []byte("null")) {
		*o = Opt[T]{}
		return nil
	}
	o.Valid = true
	return json.Unmarshal(b, &o.Value)
}

type Entry[T comparable] struct {
	From  Date `json:"from"`
	Value T    `json:"value"`
}

type Axis[T comparable] []Entry[T]

func Starting[T comparable](from Date, v T) Axis[T] { return Axis[T]{{From: from, Value: v}} }

func (a Axis[T]) At(d Date) (T, bool) {
	for i := len(a) - 1; i >= 0; i-- {
		if a[i].From <= d {
			return a[i].Value, true
		}
	}
	var zero T
	return zero, false
}

func (a Axis[T]) Set(from Date, v T) Axis[T] {
	out := make(Axis[T], 0, len(a)+1)
	for _, e := range a {
		if e.From < from {
			out = append(out, e)
		}
	}
	if len(out) > 0 && out[len(out)-1].Value == v {
		return out
	}
	return append(out, Entry[T]{From: from, Value: v})
}

func (a Axis[T]) restart(start Date) (Axis[T], bool) {
	if len(a) == 0 || (len(a) > 1 && a[1].From <= start) {
		return a, false
	}
	out := append(Axis[T]{}, a...)
	out[0].From = start
	return out, true
}

func (a Axis[T]) last() Date { return a[len(a)-1].From }
