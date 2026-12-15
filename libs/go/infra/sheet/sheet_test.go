package sheet

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"
)

func TestCSVWithSemicolonsAndXLSXDatesReadTheSame(t *testing.T) {
	t.Parallel()
	want := [][]string{{"employeeNumber", "from", "days"}, {"E1", "2026-01-01", "26"}}
	csv, err := Read(strings.NewReader("employeeNumber;from;days\nE1;2026-01-01;26\n"), "from")
	if err != nil || !slices.EqualFunc(csv, want, slices.Equal) {
		t.Fatalf("csv = %v, %v", csv, err)
	}
	f := excelize.NewFile()
	for i, row := range [][]any{{"employeeNumber", "from", "days"}, {"E1", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), 26}} {
		cell, _ := excelize.CoordinatesToCellName(1, i+1)
		if err := f.SetSheetRow(f.GetSheetName(0), cell, &row); err != nil {
			t.Fatal(err)
		}
	}
	var file bytes.Buffer
	if err := f.Write(&file); err != nil {
		t.Fatal(err)
	}
	xlsx, err := Read(&file, "from")
	if err != nil || !slices.EqualFunc(xlsx, want, slices.Equal) {
		t.Fatalf("xlsx = %v, %v", xlsx, err)
	}
	if _, err := Read(strings.NewReader("a,\"b\n")); err == nil {
		t.Fatal("broken csv accepted")
	}
}
