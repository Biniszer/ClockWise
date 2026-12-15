package absences

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	ImportMaxRows  = 10_000
	ImportMaxBytes = 5 << 20
)

const (
	CodeRequired          = "required"
	CodeInvalid           = "invalid"
	CodeUnknownPerson     = "unknown_person"
	CodeUnknownEmployment = "unknown_employment"
	CodeDuplicateRow      = "duplicate_row"
	CodeForbidden         = "forbidden"
)

var ErrImportTooLarge = errors.New("import too large")

type FieldError struct {
	Field string
	Code  string
}

type EntitlementRow struct {
	Row            int
	EmployeeNumber string
	EmploymentFrom time.Time
	Year           int
	Days           int
	CarriedOver    string
	UsedOutside    string
	OnDemand       int
	Errors         []FieldError
}

var requiredEntitlementColumns = []string{"employeeNumber", "employmentFrom", "year", "days"}

func ParseEntitlementImport(records [][]string) ([]EntitlementRow, error) {
	if len(records) == 0 {
		return nil, invalid("validation", "the file is empty")
	}
	col := map[string]int{}
	for i, name := range records[0] {
		col[strings.TrimSpace(strings.TrimPrefix(name, "\uFEFF"))] = i
	}
	for _, name := range requiredEntitlementColumns {
		if _, ok := col[name]; !ok {
			return nil, invalid("validation", "column %q is missing (columns: employeeNumber, employmentFrom, year, days, carriedOver, usedOutside, onDemandUsedOutside)", name)
		}
	}
	if len(records)-1 > ImportMaxRows {
		return nil, ErrImportTooLarge
	}
	rows := make([]EntitlementRow, 0, len(records)-1)
	for i, rec := range records[1:] {
		if strings.TrimSpace(strings.Join(rec, "")) == "" {
			continue
		}
		cell := func(name string) string {
			c, ok := col[name]
			if !ok || c >= len(rec) {
				return ""
			}
			return strings.TrimSpace(rec[c])
		}
		r := EntitlementRow{Row: i + 2, EmployeeNumber: cell("employeeNumber"), CarriedOver: cell("carriedOver"), UsedOutside: cell("usedOutside")}
		fail := func(field, code string) { r.Errors = append(r.Errors, FieldError{Field: field, Code: code}) }
		if r.EmployeeNumber == "" {
			fail("employeeNumber", CodeRequired)
		}
		number := func(field string, lo, hi int, required bool) int {
			v := cell(field)
			if v == "" {
				if required {
					fail(field, CodeRequired)
				}
				return 0
			}
			n, err := strconv.Atoi(v)
			if err != nil || n < lo || n > hi {
				fail(field, CodeInvalid)
			}
			return n
		}
		if v := cell("employmentFrom"); v == "" {
			fail("employmentFrom", CodeRequired)
		} else if d, err := time.Parse(time.DateOnly, v); err != nil {
			fail("employmentFrom", CodeInvalid)
		} else {
			r.EmploymentFrom = d
		}
		r.Year = number("year", 2000, 2100, true)
		r.Days = number("days", 0, 100, true)
		r.OnDemand = number("onDemandUsedOutside", 0, 4, false)
		for field, v := range map[string]string{"carriedOver": r.CarriedOver, "usedOutside": r.UsedOutside} {
			if _, err := ParseLeaveDuration(v, leaveDayMinutes); err != nil {
				fail(field, CodeInvalid)
			}
		}
		rows = append(rows, r)
	}
	return rows, nil
}

var durationPart = regexp.MustCompile(`^(\d+)([dhm]?)$`)

func ParseLeaveDuration(s string, dayMinutes int) (int, error) {
	total, seen := 0, map[string]bool{}
	for _, part := range strings.Fields(s) {
		m := durationPart.FindStringSubmatch(part)
		if m == nil || seen[m[2]] {
			return 0, invalid("invalid_duration", "%q is not like 10d 4h 30m", s)
		}
		seen[m[2]] = true
		n, err := strconv.Atoi(m[1])
		if err != nil {
			return 0, invalid("invalid_duration", "%q is not like 10d 4h 30m", s)
		}
		switch m[2] {
		case "", "d":
			total += n * dayMinutes
		case "h":
			total += n * 60
		case "m":
			total += n
		}
	}
	return total, nil
}
