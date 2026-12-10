package reports

import (
	"errors"
	"testing"
)

func TestExpressions(t *testing.T) {
	t.Parallel()
	values := map[string]float64{"worked": 480, "night": 60, "absence.sick": 0}
	value := func(m string) float64 { return values[m] }
	cases := []struct {
		text string
		want float64
		ok   bool
	}{
		{"worked / 60", 8, true},
		{"worked - night * 2", 360, true},
		{"(worked - night) * 2", 840, true},
		{"-night + 1.5", -58.5, true},
		{"worked / absence.sick", 0, false},
		{"2 * (worked + night) / 60", 18, true},
	}
	for _, c := range cases {
		e, err := ParseExpression("c", c.text, catalogMeasures)
		if err != nil {
			t.Fatalf("%q: %v", c.text, err)
		}
		got, ok := Eval(e, value)
		if ok != c.ok || (ok && got != c.want) {
			t.Fatalf("%q = %v, %v; want %v, %v", c.text, got, ok, c.want, c.ok)
		}
	}
}

func TestExpressionErrorsPointAtTheProblem(t *testing.T) {
	t.Parallel()
	cases := []struct {
		text string
		pos  int
	}{
		{"worked +", 8},
		{"worked * workd", 9},
		{"(worked", 7},
		{"worked $ 2", 7},
		{"", 0},
	}
	for _, c := range cases {
		_, err := ParseExpression("c", c.text, catalogMeasures)
		var e *ExpressionError
		if !errors.As(err, &e) || e.Position != c.pos || e.Column != "c" {
			t.Fatalf("%q: %v, want position %d", c.text, err, c.pos)
		}
	}
}

func TestCompileRequestsEveryMeasureOnce(t *testing.T) {
	t.Parallel()
	c, err := Compile(Definition{Level: LevelDay, Grouping: GroupingNone, Columns: []Column{
		{ID: "name", Kind: KindAttribute, Attribute: "last_name"},
		{ID: "worked", Kind: KindMeasure, Measure: "worked"},
		{ID: "hours", Kind: KindExpression, Expression: "(worked + night) / 60"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	var measures, expressions []string
	for _, col := range c.Columns {
		if m := col.GetMeasure(); m != "" {
			measures = append(measures, m)
		} else {
			expressions = append(expressions, col.GetId())
		}
	}
	if len(measures) != 2 || measures[0] != "night" || measures[1] != "worked" || len(expressions) != 1 || expressions[0] != "hours" {
		t.Fatalf("columns = %v", c.Columns)
	}
	_, err = Compile(Definition{Level: LevelDay, Grouping: GroupingNone, Columns: []Column{{ID: "x", Kind: KindMeasure, Measure: "nope"}}})
	var invalid *InvalidError
	if !errors.As(err, &invalid) || invalid.Code != "unknown_measure" || invalid.Column != "x" {
		t.Fatalf("unknown measure: %v", err)
	}
}
