package organization

import (
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
)

func TestParseImportReadsCellsAndFlagsFields(t *testing.T) {
	t.Parallel()
	rows, err := ParseImport([][]string{
		{"\uFEFFemployeeNumber", "firstName", "lastName", "department", "from", "fte", "to"},
		{"E1", "Jan", "Nowy", "Produkcja", "2026-01-01", "0,5", ""},
		{"", "", "", "", "", "", ""},
		{"E2", "", "Bez", "Produkcja", "01.01.2026", "3/2", "2025-12-31"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %+v", rows)
	}
	first := rows[0]
	if first.Row != 2 || first.Fte.Fraction != (Fraction{1, 2}) || first.Email != nil || first.To == nil || first.To.Valid || len(first.Errors) != 0 {
		t.Fatalf("first = %+v", first)
	}
	want := []FieldError{{"firstName", CodeRequired}, {"from", CodeInvalid}, {"fte", CodeInvalid}}
	if rows[1].Row != 4 || !slices.Equal(rows[1].Errors, want) {
		t.Fatalf("second errors = %+v", rows[1].Errors)
	}
	if _, err := ParseImport([][]string{{"employeeNumber", "firstName"}}); err == nil {
		t.Fatal("missing columns accepted")
	}
	big := make([][]string, ImportMaxRows+2)
	big[0] = requiredColumns
	if _, err := ParseImport(big); !errors.Is(err, ErrImportTooLarge) {
		t.Fatalf("too many rows: %v", err)
	}
}

func TestResolveDepartmentByPathBelowTheRootOrID(t *testing.T) {
	t.Parallel()
	day := NewDate(2026, 1, 1)
	root, _ := NewDepartment(uuid.New(), "Firma", day, Opt[uuid.UUID]{}, Some("Europe/Warsaw"))
	plant, _ := NewDepartment(uuid.New(), "Zakład", day, Some(root.ID), Opt[string]{})
	line, _ := NewDepartment(uuid.New(), "Linia 1", day, Some(plant.ID), Opt[string]{})
	later, _ := NewDepartment(uuid.New(), "Nowy", NewDate(2026, 6, 1), Some(plant.ID), Opt[string]{})
	all := []Department{root, plant, line, later}
	for ref, want := range map[string]uuid.UUID{
		"": root.ID, "Firma": root.ID, "Zakład": plant.ID, "Zakład/Linia 1": line.ID, " Zakład / Linia 1 ": line.ID,
		line.ID.String(): line.ID,
	} {
		if got, ok := ResolveDepartment(all, ref, day); !ok || got != want {
			t.Errorf("%q = %s, %v", ref, got, ok)
		}
	}
	for _, ref := range []string{"Linia 1", "Zakład/Nowy", "Firma/Zakład", uuid.NewString()} {
		if _, ok := ResolveDepartment(all, ref, day); ok {
			t.Errorf("%q resolved", ref)
		}
	}
}

func TestApplyImportChangesStartingValuesAndKeepsLaterOnes(t *testing.T) {
	t.Parallel()
	start, june := NewDate(2026, 1, 1), NewDate(2026, 6, 1)
	a, b, c := uuid.New(), uuid.New(), uuid.New()
	e, err := NewEmployment(uuid.New(), uuid.New(), start, Opt[Date]{}, a, Fte{Fraction: Fraction{1, 1}}, DefaultNorm, Opt[int]{})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.SetDepartment(june, b); err != nil {
		t.Fatal(err)
	}
	if changes, err := e.ApplyImport(a, Fte{Fraction: Fraction{2, 2}}, nil); err != nil || len(changes) != 0 {
		t.Fatalf("same values: %v, %v", changes, err)
	}
	end := Some(NewDate(2026, 12, 31))
	changes, err := e.ApplyImport(c, Fte{Fraction: Fraction{1, 2}}, &end)
	if err != nil || !slices.Equal(changes, []string{"department", "fte", "to"}) {
		t.Fatalf("changes = %v, %v", changes, err)
	}
	if want := (Axis[uuid.UUID]{{start, c}, {june, b}}); !slices.Equal(e.Axes.Department, want) || e.End != end {
		t.Fatalf("department = %+v, end %v", e.Axes.Department, e.End)
	}
	early := Some(NewDate(2026, 3, 31))
	if _, err := e.ApplyImport(c, Fte{Fraction: Fraction{1, 2}}, &early); err == nil {
		t.Fatal("end before a later change accepted")
	}
}
