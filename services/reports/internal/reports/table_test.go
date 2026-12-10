package reports

import (
	"bytes"
	"testing"
	"time"

	"github.com/google/uuid"

	commonv1 "github.com/Biniszer/clockwise/services/reports/gen/proto/clockwise/common/v1"
	worktimev1 "github.com/Biniszer/clockwise/services/reports/gen/proto/clockwise/worktime/v1"
)

func result(e uuid.UUID, days ...int64) *worktimev1.EmploymentResult {
	r := &worktimev1.EmploymentResult{EmploymentId: e.String()}
	for i, worked := range days {
		r.Days = append(r.Days, &worktimev1.DayMeasures{Date: &commonv1.Date{Year: 2026, Month: 3, Day: int32(i + 2)}, //nolint:gosec
			Measures: map[string]int64{"worked": worked, "night": 60}, Values: map[string]float64{"share": float64(worked) / 60}})
	}
	return r
}

func TestGroupedTableSumsMeasuresAndRecomputesExpressions(t *testing.T) {
	t.Parallel()
	anna, jan, warehouse := uuid.New(), uuid.New(), uuid.New()
	c, err := Compile(Definition{Level: LevelDay, Grouping: GroupingEmployment, Columns: []Column{
		{ID: "name", Kind: KindAttribute, Attribute: "last_name"},
		{ID: "dept", Kind: KindAttribute, Attribute: "department"},
		{ID: "date", Kind: KindAttribute, Attribute: "date"},
		{ID: "worked", Kind: KindMeasure, Measure: "worked"},
		{ID: "share", Kind: KindExpression, Expression: "worked / night"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	persons := map[uuid.UUID]Person{uuid.New(): {LastName: "Nowak"}, uuid.New(): {LastName: "Kos"}}
	var ids []uuid.UUID
	for id := range persons {
		ids = append(ids, id)
	}
	since := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	lookup := Lookup{Persons: persons, Departments: map[uuid.UUID]string{warehouse: "Magazyn"}, Employments: map[uuid.UUID]Employment{
		anna: {Person: ids[0], Department: []Entry[uuid.UUID]{{From: since, Value: warehouse}}},
		jan:  {Person: ids[1], Department: []Entry[uuid.UUID]{{From: since, Value: warehouse}}},
	}}
	var buf bytes.Buffer
	pager := NewPager(&buf)
	b := NewBuilder(c, lookup, pager.Add)
	if err := b.Result(result(anna, 480, 240)); err != nil {
		t.Fatal(err)
	}
	if err := b.Result(result(jan, 120)); err != nil {
		t.Fatal(err)
	}
	rows, err := b.Finish()
	if err != nil {
		t.Fatal(err)
	}
	if err := pager.Close(); err != nil {
		t.Fatal(err)
	}
	var got []Row
	if err := ReadPages(&buf, func(r Row) error { got = append(got, r); return nil }); err != nil {
		t.Fatal(err)
	}
	kinds := ""
	for _, r := range got {
		kinds += r.Kind[:1]
	}
	if rows != 6 || kinds != "rrsrst" {
		t.Fatalf("rows %d, kinds %s", rows, kinds)
	}
	sub := got[2]
	if *sub.Cells[0].Text != lookup.Persons[ids[0]].LastName || *sub.Cells[1].Text != "Magazyn" || sub.Cells[2].Text != nil {
		t.Fatalf("subtotal label %+v", sub.Cells)
	}
	if *sub.Cells[3].Number != 720 || *sub.Cells[4].Number != 6 {
		t.Fatalf("subtotal %v %v, want 720 and 720/120", *sub.Cells[3].Number, *sub.Cells[4].Number)
	}
	if *got[0].Cells[4].Number != 8 || *got[0].Cells[2].Text != "2026-03-02" {
		t.Fatalf("row %+v", got[0].Cells)
	}
	total := got[5]
	if *total.Cells[3].Number != 840 || *total.Cells[4].Number != 840.0/180 {
		t.Fatalf("total %v %v", *total.Cells[3].Number, *total.Cells[4].Number)
	}
	if len(pager.Offsets) != 2 || pager.Offsets[1] != int64(buf.Len()) && buf.Len() != 0 {
		t.Fatalf("offsets %v", pager.Offsets)
	}
}
