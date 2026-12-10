package reports

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/klauspost/compress/zstd"
	"google.golang.org/protobuf/encoding/protodelim"

	commonv1 "github.com/Biniszer/clockwise/services/reports/gen/proto/clockwise/common/v1"
	worktimev1 "github.com/Biniszer/clockwise/services/reports/gen/proto/clockwise/worktime/v1"
)

const PageRows = 1000

type Cell struct {
	Text   *string  `json:"text,omitempty"`
	Number *float64 `json:"number,omitempty"`
}

type Row struct {
	Kind  string `json:"kind"`
	Cells []Cell `json:"cells"`
}

type Entry[T any] struct {
	From  time.Time
	Value T
}

func at[T any](axis []Entry[T], day time.Time) (T, bool) {
	for i := len(axis) - 1; i >= 0; i-- {
		if !axis[i].From.After(day) {
			return axis[i].Value, true
		}
	}
	var zero T
	return zero, false
}

type Person struct {
	FirstName, LastName, EmployeeNumber string
}

type Employment struct {
	Person     uuid.UUID
	Department []Entry[uuid.UUID]
	Fte        []Entry[float64]
}

type Absence struct {
	Behaviour string
	From, To  time.Time
}

type Lookup struct {
	Persons     map[uuid.UUID]Person
	Employments map[uuid.UUID]Employment
	Departments map[uuid.UUID]string
	Absences    map[uuid.UUID][]Absence
}

func text(s string) Cell { return Cell{Text: &s} }

func number(v float64) Cell { return Cell{Number: &v} }

func day(d *commonv1.Date) time.Time {
	return time.Date(int(d.GetYear()), time.Month(d.GetMonth()), int(d.GetDay()), 0, 0, 0, 0, time.UTC)
}

type line struct {
	employment uuid.UUID
	date       time.Time
	label      string
	measures   map[string]int64
	values     map[string]float64
}

type group struct {
	key   string
	label []Cell
	sums  map[string]float64
	open  bool
}

type Builder struct {
	compiled Compiled
	lookup   Lookup
	emit     func(Row) error
	group    group
	total    map[string]float64
	rows     int64
}

func NewBuilder(c Compiled, lookup Lookup, emit func(Row) error) *Builder {
	return &Builder{compiled: c, lookup: lookup, emit: emit, total: map[string]float64{}}
}

func (b *Builder) attribute(name string, l line) Cell {
	e := b.lookup.Employments[l.employment]
	p := b.lookup.Persons[e.Person]
	switch name {
	case "date":
		return text(l.label)
	case "last_name":
		return text(p.LastName)
	case "first_name":
		return text(p.FirstName)
	case "employee_number":
		return text(p.EmployeeNumber)
	case "department":
		d, _ := at(e.Department, l.date)
		return text(b.lookup.Departments[d])
	case "fte":
		f, ok := at(e.Fte, l.date)
		if !ok {
			return Cell{}
		}
		return number(f)
	case "absence":
		var names []string
		for _, a := range b.lookup.Absences[l.employment] {
			if !l.date.Before(a.From) && !l.date.After(a.To) && !slices.Contains(names, a.Behaviour) {
				names = append(names, a.Behaviour)
			}
		}
		return text(strings.Join(names, ", "))
	}
	return Cell{}
}

func (b *Builder) value(c Column, measures func(string) float64, values map[string]float64) Cell {
	switch c.Kind {
	case KindMeasure:
		return number(measures(c.Measure))
	case KindExpression:
		if values != nil {
			if v, ok := values[c.ID]; ok {
				return number(v)
			}
			return Cell{}
		}
		if v, ok := Eval(b.compiled.Expressions[c.ID], measures); ok && !math.IsInf(v, 0) && !math.IsNaN(v) {
			return number(v)
		}
	}
	return Cell{}
}

func (b *Builder) groupKey(l line) (string, []Cell) {
	switch b.compiled.Definition.Grouping {
	case GroupingEmployment:
		var label []Cell
		for _, c := range b.compiled.Definition.Columns {
			if c.Kind == KindAttribute && c.Attribute != "date" && c.Attribute != "absence" {
				label = append(label, b.attribute(c.Attribute, l))
			} else {
				label = append(label, Cell{})
			}
		}
		return l.employment.String(), label
	case GroupingDepartment:
		e := b.lookup.Employments[l.employment]
		d, _ := at(e.Department, l.date)
		var label []Cell
		for _, c := range b.compiled.Definition.Columns {
			if c.Kind == KindAttribute && c.Attribute == "department" {
				label = append(label, text(b.lookup.Departments[d]))
			} else {
				label = append(label, Cell{})
			}
		}
		return d.String(), label
	}
	return "", nil
}

func (b *Builder) sumRow(kind string, label []Cell, sums map[string]float64) error {
	cells := make([]Cell, len(b.compiled.Definition.Columns))
	get := func(m string) float64 { return sums[m] }
	for i, c := range b.compiled.Definition.Columns {
		if c.Kind == KindAttribute {
			if label != nil {
				cells[i] = label[i]
			}
			continue
		}
		cells[i] = b.value(c, get, nil)
	}
	b.rows++
	return b.emit(Row{Kind: kind, Cells: cells})
}

func (b *Builder) closeGroup() error {
	if !b.group.open {
		return nil
	}
	b.group.open = false
	return b.sumRow("subtotal", b.group.label, b.group.sums)
}

func (b *Builder) add(l line) error {
	if b.compiled.Definition.Grouping != GroupingNone {
		key, label := b.groupKey(l)
		if !b.group.open || b.group.key != key {
			if err := b.closeGroup(); err != nil {
				return err
			}
			b.group = group{key: key, label: label, sums: map[string]float64{}, open: true}
		}
	}
	get := func(m string) float64 { return float64(l.measures[m]) }
	cells := make([]Cell, len(b.compiled.Definition.Columns))
	for i, c := range b.compiled.Definition.Columns {
		if c.Kind == KindAttribute {
			cells[i] = b.attribute(c.Attribute, l)
		} else {
			cells[i] = b.value(c, get, l.values)
		}
	}
	for _, col := range b.compiled.Columns {
		if m := col.GetMeasure(); m != "" {
			b.total[m] += float64(l.measures[m])
			if b.group.open {
				b.group.sums[m] += float64(l.measures[m])
			}
		}
	}
	b.rows++
	return b.emit(Row{Kind: "row", Cells: cells})
}

func (b *Builder) Result(r *worktimev1.EmploymentResult) error {
	employment, err := uuid.Parse(r.GetEmploymentId())
	if err != nil {
		return fmt.Errorf("result employment %q: %w", r.GetEmploymentId(), err)
	}
	for _, d := range r.GetDays() {
		date := day(d.GetDate())
		if err := b.add(line{employment: employment, date: date, label: date.Format(time.DateOnly),
			measures: d.GetMeasures(), values: d.GetValues()}); err != nil {
			return err
		}
	}
	for _, p := range r.GetPeriods() {
		start, end := day(p.GetStart()), day(p.GetEnd())
		if err := b.add(line{employment: employment, date: end,
			label:    start.Format(time.DateOnly) + " – " + end.Format(time.DateOnly),
			measures: p.GetMeasures(), values: p.GetValues()}); err != nil {
			return err
		}
	}
	return nil
}

func (b *Builder) Finish() (int64, error) {
	if err := b.closeGroup(); err != nil {
		return 0, err
	}
	if err := b.sumRow("total", nil, b.total); err != nil {
		return 0, err
	}
	return b.rows, nil
}

func ReadResults(r io.Reader, each func(*worktimev1.EmploymentResult) error) error {
	z, err := zstd.NewReader(r)
	if err != nil {
		return err
	}
	defer z.Close()
	br := bufio.NewReader(z)
	for {
		var m worktimev1.EmploymentResult
		if err := (protodelim.UnmarshalOptions{MaxSize: -1}).UnmarshalFrom(br, &m); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if err := each(&m); err != nil {
			return err
		}
	}
}

type Pager struct {
	w       io.Writer
	written int64
	page    []Row
	Offsets []int64
}

func NewPager(w io.Writer) *Pager { return &Pager{w: w, Offsets: []int64{0}} }

func (p *Pager) Add(r Row) error {
	p.page = append(p.page, r)
	if len(p.page) == PageRows {
		return p.flush()
	}
	return nil
}

func (p *Pager) flush() error {
	if len(p.page) == 0 {
		return nil
	}
	raw, err := json.Marshal(p.page)
	if err != nil {
		return err
	}
	z, err := zstd.NewWriter(nil)
	if err != nil {
		return err
	}
	frame := z.EncodeAll(raw, nil)
	_ = z.Close()
	n, err := p.w.Write(frame)
	if err != nil {
		return err
	}
	p.written += int64(n)
	p.Offsets = append(p.Offsets, p.written)
	p.page = p.page[:0]
	return nil
}

func (p *Pager) Close() error { return p.flush() }

func DecodePage(frame []byte) ([]Row, error) {
	z, err := zstd.NewReader(nil)
	if err != nil {
		return nil, err
	}
	defer z.Close()
	raw, err := z.DecodeAll(frame, nil)
	if err != nil {
		return nil, err
	}
	var rows []Row
	return rows, json.Unmarshal(raw, &rows)
}

func ReadPages(r io.Reader, each func(Row) error) error {
	z, err := zstd.NewReader(r)
	if err != nil {
		return err
	}
	defer z.Close()
	dec := json.NewDecoder(z)
	for {
		var rows []Row
		if err := dec.Decode(&rows); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		for _, row := range rows {
			if err := each(row); err != nil {
				return err
			}
		}
	}
}
