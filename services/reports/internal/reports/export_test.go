package reports

import (
	"strings"
	"testing"
	"time"
)

func exportRows() ExportData {
	rows := []ExportRow{
		{EmployeeNumber: "E-1", LastName: "Nowak", PeriodFrom: time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC),
			Measures: map[string]int64{"worked": 9630, "night": 90}, BankBalance: -45},
		{EmployeeNumber: "E-2", LastName: "Kos & Syn", Measures: map[string]int64{"worked": 60}},
	}
	return ExportData{ExportID: "x1", Corrects: "x0", PeriodContaining: "2026-03-15", Rows: func(yield func(ExportLine) bool) {
		for _, r := range rows {
			if !yield(testDefinition.Line(r)) {
				return
			}
		}
	}}
}

var testDefinition = ExportDefinition{Format: "csv", Numbers: "hours", DecimalSeparator: ",", CSVSeparator: "semicolon", CSVHeader: true,
	Columns: []ExportColumn{{Source: "employee_number", Code: "NR"}, {Source: "measure", Measure: "worked", Code: "S01"},
		{Source: "measure", Measure: "night", Code: "S02"}, {Source: "bank_balance", Code: "BANK"}}}

func TestCSVExportUsesHoursAndTheSeparators(t *testing.T) {
	t.Parallel()
	var out strings.Builder
	if err := WriteExport(&out, testDefinition, exportRows()); err != nil {
		t.Fatal(err)
	}
	want := "NR;S01;S02;BANK\nE-1;160,50;1,50;-0,75\nE-2;1,00;0,00;0,00\n"
	if out.String() != want {
		t.Fatalf("csv = %q", out.String())
	}
}

func TestXMLExportEscapesThroughTheTemplate(t *testing.T) {
	t.Parallel()
	d := testDefinition
	d.Format, d.Numbers = "xml", "minutes"
	d.XMLTemplate = `<payroll export="{{.ExportID}}"{{if .Corrects}} corrects="{{.Corrects}}"{{end}}>` +
		`{{range .Rows}}<row>{{range .Cells}}<c code="{{.Code}}">{{.Value}}</c>{{end}}</row>{{end}}</payroll>`
	data := exportRows()
	data.Rows = func(yield func(ExportLine) bool) {
		for _, r := range []ExportRow{{EmployeeNumber: "<E&1>", Measures: map[string]int64{"worked": 480}}} {
			if !yield(d.Line(r)) {
				return
			}
		}
	}
	var out strings.Builder
	if err := WriteExport(&out, d, data); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `<c code="NR">&lt;E&amp;1&gt;</c>`) {
		t.Fatalf("not escaped: %s", out.String())
	}
	if !strings.Contains(out.String(), `corrects="x0"`) || !strings.Contains(out.String(), `<c code="S01">480</c>`) {
		t.Fatalf("xml = %s", out.String())
	}
	d.XMLTemplate = "{{range .Rows}"
	if _, err := d.Compile(); err == nil {
		t.Fatal("broken template accepted")
	}
}
