package organization

import (
	"fmt"
	"math/big"
	"strings"

	"github.com/google/uuid"
)

// Import of persons and employments (brief 52-A, screen 12).

const (
	ImportMaxRows  = 10_000
	ImportMaxBytes = 5 << 20
)

const (
	CodeRequired          = "required"
	CodeInvalid           = "invalid"
	CodeUnknownDepartment = "unknown_department"
	CodeDuplicateRow      = "duplicate_row"
)

type FieldError struct {
	Field string `json:"field"`
	Code  string `json:"code"`
}

// ImportRow is one data row of the file. Email and To are nil when the column is absent (the value is kept), empty
// when the cell is empty (the value is cleared).
type ImportRow struct {
	Row            int
	EmployeeNumber string
	FirstName      string
	LastName       string
	Login          string
	Email          *string
	Department     string
	From           Date
	To             *Opt[Date]
	Fte            Fte
	Errors         []FieldError
}

var importColumns = []string{"employeeNumber", "firstName", "lastName", "login", "email", "department", "from", "to", "fte"}

var requiredColumns = []string{"employeeNumber", "firstName", "lastName", "department", "from", "fte"}

// ParseImport reads the header row and the data rows (records[0] is the header; row numbers start at 2 as in a
// spreadsheet). A missing required column fails the whole file.
func ParseImport(records [][]string) ([]ImportRow, error) {
	if len(records) == 0 {
		return nil, invalid("the file is empty")
	}
	col := map[string]int{}
	for i, name := range records[0] {
		col[strings.TrimSpace(strings.TrimPrefix(name, "\uFEFF"))] = i
	}
	for _, name := range requiredColumns {
		if _, ok := col[name]; !ok {
			return nil, invalid("column %q is missing (columns: %s)", name, strings.Join(importColumns, ", "))
		}
	}
	if len(records)-1 > ImportMaxRows {
		return nil, ErrImportTooLarge
	}
	rows := make([]ImportRow, 0, len(records)-1)
	for i, rec := range records[1:] {
		cell := func(name string) (string, bool) {
			c, ok := col[name]
			if !ok {
				return "", false
			}
			if c >= len(rec) {
				return "", true
			}
			return strings.TrimSpace(rec[c]), true
		}
		if strings.TrimSpace(strings.Join(rec, "")) == "" {
			continue
		}
		r := ImportRow{Row: i + 2}
		fail := func(field, code string) { r.Errors = append(r.Errors, FieldError{Field: field, Code: code}) }
		required := func(name string) string {
			v, _ := cell(name)
			if v == "" {
				fail(name, CodeRequired)
			}
			return v
		}
		r.EmployeeNumber, r.FirstName, r.LastName = required("employeeNumber"), required("firstName"), required("lastName")
		r.Department = required("department")
		r.Login, _ = cell("login")
		if r.Login != "" && CheckLogin(r.Login) != nil {
			fail("login", CodeInvalid)
		}
		if v, ok := cell("email"); ok {
			r.Email = &v
			if _, err := CheckPersonData(PersonData{FirstName: "x", LastName: "x", Email: OptOf(nonBlank(v))}); err != nil {
				fail("email", CodeInvalid)
			}
		}
		if v := required("from"); v != "" {
			d, err := ParseDate(v)
			if err != nil {
				fail("from", CodeInvalid)
			}
			r.From = d
		}
		if v, ok := cell("to"); ok {
			to := Opt[Date]{}
			if v != "" {
				d, err := ParseDate(v)
				if err != nil || d < r.From {
					fail("to", CodeInvalid)
				}
				to = Some(d)
			}
			r.To = &to
		}
		if v := required("fte"); v != "" {
			f, err := parseFraction(v)
			if err != nil {
				fail("fte", CodeInvalid)
			}
			r.Fte = Fte{Fraction: f}
		}
		rows = append(rows, r)
	}
	return rows, nil
}

// parseFraction accepts "1/2" and "0.5"; the result is reduced and in (0, 1].
func parseFraction(s string) (Fraction, error) {
	r, ok := new(big.Rat).SetString(strings.ReplaceAll(s, ",", "."))
	if !ok || r.Sign() <= 0 || r.Cmp(big.NewRat(1, 1)) > 0 || !r.Num().IsInt64() || !r.Denom().IsInt64() {
		return Fraction{}, fmt.Errorf("fte %q is not a fraction in (0, 1]", s)
	}
	return Fraction{Numerator: int(r.Num().Int64()), Denominator: int(r.Denom().Int64())}, nil
}

func nonBlank(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// ResolveDepartment finds a department by id or by its path of names below the root on the given day
// ("Produkcja/Linia 1"; an empty path or the root's name is the root).
func ResolveDepartment(all []Department, ref string, on Date) (uuid.UUID, bool) {
	if id, err := uuid.Parse(ref); err == nil {
		for _, d := range all {
			if d.ID == id {
				return id, true
			}
		}
		return uuid.UUID{}, false
	}
	children := func(parent Opt[uuid.UUID], name string) []Department {
		var out []Department
		for _, d := range all {
			if p, ok := d.Axes.Parent.At(on); ok && d.Start <= on && p == parent && (name == "" || d.Name == name) {
				out = append(out, d)
			}
		}
		return out
	}
	roots := children(Opt[uuid.UUID]{}, "")
	if len(roots) != 1 {
		return uuid.UUID{}, false
	}
	current := roots[0]
	path := strings.Trim(ref, "/ ")
	if path == "" || path == current.Name {
		return current.ID, true
	}
	for _, name := range strings.Split(path, "/") {
		next := children(Some(current.ID), strings.TrimSpace(name))
		if len(next) != 1 {
			return uuid.UUID{}, false
		}
		current = next[0]
	}
	return current.ID, true
}

// ApplyImport sets the starting department and FTE of an employment matched by its start date (later changes made on
// the person's card stay) and, when given, its end. It returns the names of the changed fields.
func (e *Employment) ApplyImport(department uuid.UUID, fte Fte, to *Opt[Date]) ([]string, error) {
	var changes []string
	if e.Axes.Department[0].Value != department {
		e.Axes.Department[0].Value = department
		changes = append(changes, "department")
	}
	if current := e.Axes.Fte[0].Value; current.WeeklyMinutes != fte.WeeklyMinutes || reduce(current.Fraction) != reduce(fte.Fraction) {
		e.Axes.Fte[0].Value = fte
		if _, err := e.Fractions(); err != nil {
			return nil, err
		}
		changes = append(changes, "fte")
	}
	if to != nil && *to != e.End {
		if err := e.SetDates(e.Start, *to); err != nil {
			return nil, err
		}
		changes = append(changes, "to")
	}
	return changes, nil
}
