package reports

import (
	"encoding/csv"
	"encoding/xml"
	"fmt"
	"io"
	"iter"
	"strconv"
	"strings"
	"text/template"
	"time"
)

type ExportColumn struct {
	Source  string `json:"source"`
	Measure string `json:"measure,omitempty"`
	Code    string `json:"code"`
}

type ExportDefinition struct {
	Format           string         `json:"format"`
	Columns          []ExportColumn `json:"columns"`
	Numbers          string         `json:"numbers"`
	DecimalSeparator string         `json:"decimalSeparator"`
	CSVSeparator     string         `json:"csvSeparator,omitempty"`
	CSVHeader        bool           `json:"csvHeader,omitempty"`
	XMLTemplate      string         `json:"xmlTemplate,omitempty"`
}

type ExportRow struct {
	EmployeeNumber, FirstName, LastName string
	PeriodFrom, PeriodTo                time.Time
	Measures                            map[string]int64
	BankBalance, BankPayout             int64
}

type ExportCell struct {
	Code, Value string
}

type ExportLine struct {
	Cells []ExportCell
}

type ExportData struct {
	ExportID         string
	Corrects         string
	PeriodContaining string
	Rows             iter.Seq[ExportLine]
}

var separators = map[string]rune{"": ';', "comma": ',', "semicolon": ';', "tab": '\t'}

func (d ExportDefinition) Compile() (*template.Template, error) {
	if d.Numbers != "minutes" && d.Numbers != "hours" {
		return nil, &InvalidError{Code: "validation", Detail: fmt.Sprintf("numbers %q", d.Numbers)}
	}
	if d.DecimalSeparator != "," && d.DecimalSeparator != "." {
		return nil, &InvalidError{Code: "validation", Detail: fmt.Sprintf("decimal separator %q", d.DecimalSeparator)}
	}
	for _, c := range d.Columns {
		switch c.Source {
		case "measure":
			if !catalogMeasures[c.Measure] {
				return nil, &InvalidError{Code: "unknown_measure", Column: c.Code, Detail: c.Measure}
			}
		case "bank_balance", "bank_payout", "employee_number", "last_name", "first_name", "period_from", "period_to":
		default:
			return nil, &InvalidError{Code: "validation", Column: c.Code, Detail: fmt.Sprintf("source %q", c.Source)}
		}
	}
	switch d.Format {
	case "csv":
		if _, ok := separators[d.CSVSeparator]; !ok {
			return nil, &InvalidError{Code: "validation", Detail: fmt.Sprintf("csv separator %q", d.CSVSeparator)}
		}
		return nil, nil
	case "xml":
		t, err := template.New("export").Parse(d.XMLTemplate)
		if err != nil {
			return nil, &InvalidError{Code: "invalid_template", Detail: err.Error()}
		}
		return t, nil
	}
	return nil, &InvalidError{Code: "validation", Detail: fmt.Sprintf("format %q", d.Format)}
}

func (d ExportDefinition) number(minutes int64) string {
	if d.Numbers == "minutes" {
		return strconv.FormatInt(minutes, 10)
	}
	return strings.Replace(strconv.FormatFloat(float64(minutes)/60, 'f', 2, 64), ".", d.DecimalSeparator, 1)
}

func (d ExportDefinition) Line(r ExportRow) ExportLine {
	cells := make([]ExportCell, len(d.Columns))
	for i, c := range d.Columns {
		var v string
		switch c.Source {
		case "measure":
			v = d.number(r.Measures[c.Measure])
		case "bank_balance":
			v = d.number(r.BankBalance)
		case "bank_payout":
			v = d.number(r.BankPayout)
		case "employee_number":
			v = r.EmployeeNumber
		case "last_name":
			v = r.LastName
		case "first_name":
			v = r.FirstName
		case "period_from":
			v = r.PeriodFrom.Format(time.DateOnly)
		case "period_to":
			v = r.PeriodTo.Format(time.DateOnly)
		}
		cells[i] = ExportCell{Code: c.Code, Value: v}
	}
	return ExportLine{Cells: cells}
}

func escape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func WriteExport(w io.Writer, d ExportDefinition, data ExportData) error {
	t, err := d.Compile()
	if err != nil {
		return err
	}
	if d.Format == "xml" {
		rows := data.Rows
		data.Rows = func(yield func(ExportLine) bool) {
			for line := range rows {
				for i, c := range line.Cells {
					line.Cells[i] = ExportCell{Code: escape(c.Code), Value: escape(c.Value)}
				}
				if !yield(line) {
					return
				}
			}
		}
		return t.Execute(w, data)
	}
	out := csv.NewWriter(w)
	out.Comma = separators[d.CSVSeparator]
	if d.CSVHeader {
		header := make([]string, len(d.Columns))
		for i, c := range d.Columns {
			header[i] = c.Code
		}
		if err := out.Write(header); err != nil {
			return err
		}
	}
	for line := range data.Rows {
		record := make([]string, len(line.Cells))
		for i, c := range line.Cells {
			record[i] = c.Value
		}
		if err := out.Write(record); err != nil {
			return err
		}
	}
	out.Flush()
	return out.Error()
}
