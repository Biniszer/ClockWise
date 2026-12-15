package reports

import (
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/Biniszer/clockwise/services/reports/gen/catalog"
	reportsv1 "github.com/Biniszer/clockwise/services/reports/gen/proto/clockwise/reports/v1"
)

type InvalidError struct {
	Code   string
	Column string
	Detail string
}

func (e *InvalidError) Error() string { return e.Code + ": " + e.Detail }

type DepartmentFilter struct {
	ID      uuid.UUID `json:"id"`
	Subtree bool      `json:"subtree"`
}

type Filters struct {
	Departments   []DepartmentFilter `json:"departments"`
	PersonIDs     []uuid.UUID        `json:"personIds"`
	EmploymentIDs []uuid.UUID        `json:"employmentIds"`
}

func (f Filters) Empty() bool {
	return len(f.Departments) == 0 && len(f.PersonIDs) == 0 && len(f.EmploymentIDs) == 0
}

type Column struct {
	ID         string `json:"id"`
	Label      string `json:"label"`
	Kind       string `json:"kind"`
	Measure    string `json:"measure,omitempty"`
	Attribute  string `json:"attribute,omitempty"`
	Expression string `json:"expression,omitempty"`
}

type Definition struct {
	Level    string   `json:"level"`
	Columns  []Column `json:"columns"`
	Grouping string   `json:"grouping"`
	Filters  Filters  `json:"filters"`
}

const (
	KindMeasure    = "measure"
	KindAttribute  = "attribute"
	KindExpression = "expression"

	LevelDay    = "day"
	LevelPeriod = "period"

	GroupingNone       = "none"
	GroupingEmployment = "employment"
	GroupingDepartment = "department"
)

var catalogMeasures = func() map[string]bool {
	out := map[string]bool{}
	for line := range strings.Lines(catalog.Measures) {
		if code, ok := strings.CutPrefix(strings.TrimSpace(line), "- "); ok {
			out[code] = true
		}
	}
	return out
}()

func KnownMeasure(code string) bool { return catalogMeasures[code] }

type Compiled struct {
	Definition  Definition
	Level       reportsv1.Level
	Columns     []*reportsv1.Column
	Expressions map[string]*reportsv1.Expression
}

func Compile(d Definition) (Compiled, error) {
	out := Compiled{Definition: d, Expressions: map[string]*reportsv1.Expression{}}
	switch d.Level {
	case LevelDay:
		out.Level = reportsv1.Level_LEVEL_DAY
	case LevelPeriod:
		out.Level = reportsv1.Level_LEVEL_PERIOD
	default:
		return Compiled{}, &InvalidError{Code: "validation", Detail: fmt.Sprintf("level %q", d.Level)}
	}
	if !slices.Contains([]string{GroupingNone, GroupingEmployment, GroupingDepartment}, d.Grouping) {
		return Compiled{}, &InvalidError{Code: "validation", Detail: fmt.Sprintf("grouping %q", d.Grouping)}
	}
	seen := map[string]bool{}
	var measures []string
	for _, c := range d.Columns {
		if seen[c.ID] {
			return Compiled{}, &InvalidError{Code: "duplicate_column", Column: c.ID, Detail: c.ID}
		}
		seen[c.ID] = true
		switch c.Kind {
		case KindMeasure:
			if !catalogMeasures[c.Measure] {
				return Compiled{}, &InvalidError{Code: "unknown_measure", Column: c.ID, Detail: c.Measure}
			}
			measures = append(measures, c.Measure)
		case KindAttribute:
			if c.Attribute == "" {
				return Compiled{}, &InvalidError{Code: "validation", Column: c.ID, Detail: "attribute required"}
			}
		case KindExpression:
			e, err := ParseExpression(c.ID, c.Expression, catalogMeasures)
			if err != nil {
				return Compiled{}, err
			}
			out.Expressions[c.ID] = e
			measures = append(measures, Measures(e)...)
			out.Columns = append(out.Columns, &reportsv1.Column{Id: c.ID, Kind: &reportsv1.Column_Expression{Expression: e}})
		default:
			return Compiled{}, &InvalidError{Code: "validation", Column: c.ID, Detail: fmt.Sprintf("kind %q", c.Kind)}
		}
	}
	slices.Sort(measures)
	for _, m := range slices.Compact(measures) {
		out.Columns = append(out.Columns, &reportsv1.Column{Id: m, Kind: &reportsv1.Column_Measure{Measure: m}})
	}
	return out, nil
}
