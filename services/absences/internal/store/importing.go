package store

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Biniszer/clockwise/libs/go/infra/push"
	"github.com/Biniszer/clockwise/services/absences/gen/db"
	"github.com/Biniszer/clockwise/services/absences/internal/absences"
)

type ImportCounts struct {
	Create    int `json:"create"`
	Update    int `json:"update"`
	Unchanged int `json:"unchanged"`
	Error     int `json:"error"`
}

type ImportedRow struct {
	Row            int
	EmployeeNumber string
	Action         string
	Changes        []string
	Errors         []absences.FieldError
}

type ImportOutcome struct {
	Rows   []ImportedRow
	Counts ImportCounts
}

var (
	ErrImportChanged = errors.New("import changed")
	errPreviewOnly   = errors.New("preview only")
)

func (s *Store) ImportEntitlements(ctx context.Context, actor uuid.UUID, rows []absences.EntitlementRow, apply bool, acknowledged ImportCounts) (ImportOutcome, error) {
	var out ImportOutcome
	err := s.inTx(ctx, func(tx pgx.Tx, q *db.Queries) error {
		w, err := loadWorld(ctx, q)
		if err != nil {
			return err
		}
		a, err := s.access(ctx, q, w, actor)
		if err != nil {
			return err
		}
		if !a.anywhere(PermissionEntitlement) {
			return ErrForbidden
		}
		seen := map[[3]any]bool{}
		var persons []uuid.UUID
		for _, r := range rows {
			res := ImportedRow{Row: r.Row, EmployeeNumber: r.EmployeeNumber, Errors: r.Errors}
			key := [3]any{r.EmployeeNumber, r.EmploymentFrom, r.Year}
			if len(res.Errors) == 0 && seen[key] {
				res.Errors = append(res.Errors, absences.FieldError{Field: "year", Code: absences.CodeDuplicateRow})
			}
			seen[key] = true
			if len(res.Errors) == 0 {
				person, err := importEntitlement(ctx, q, a, r, &res)
				if err != nil {
					return err
				}
				if person != uuid.Nil {
					persons = append(persons, person)
				}
			}
			if len(res.Errors) > 0 {
				res.Action, res.Changes = "error", nil
			}
			switch res.Action {
			case "create":
				out.Counts.Create++
			case "update":
				out.Counts.Update++
			case "unchanged":
				out.Counts.Unchanged++
			default:
				out.Counts.Error++
			}
			out.Rows = append(out.Rows, res)
		}
		switch {
		case !apply || out.Counts.Error > 0:
			return errPreviewOnly
		case out.Counts != acknowledged:
			return ErrImportChanged
		}
		slices.SortFunc(persons, func(x, y uuid.UUID) int { return slices.Compare(x[:], y[:]) })
		return push.Notify(ctx, tx, slices.Compact(persons))
	})
	if errors.Is(err, errPreviewOnly) {
		err = nil
	}
	return out, err
}

func importEntitlement(ctx context.Context, q *db.Queries, a access, r absences.EntitlementRow, res *ImportedRow) (uuid.UUID, error) {
	fail := func(field, code string) (uuid.UUID, error) {
		res.Errors = append(res.Errors, absences.FieldError{Field: field, Code: code})
		return uuid.Nil, nil
	}
	found, err := q.EmploymentByNumberAndStart(ctx, db.EmploymentByNumberAndStartParams{EmployeeNumber: r.EmployeeNumber, StartDate: r.EmploymentFrom})
	if err != nil {
		return uuid.Nil, err
	}
	if len(found) != 1 {
		known, err := q.PersonByNumberExists(ctx, r.EmployeeNumber)
		if err != nil {
			return uuid.Nil, err
		}
		if !known {
			return fail("employeeNumber", absences.CodeUnknownPerson)
		}
		return fail("employmentFrom", absences.CodeUnknownEmployment)
	}
	e, err := employmentOf(found[0])
	if err != nil {
		return uuid.Nil, err
	}
	if !a.covers(PermissionEntitlement, e, time.Date(r.Year, 1, 1, 0, 0, 0, 0, time.UTC)) {
		return fail("employeeNumber", absences.CodeForbidden)
	}
	day := e.LeaveDayMinutes(r.Year)
	ent := absences.Entitlement{Days: r.Days, OnDemandOutside: r.OnDemand}
	if r.CarriedOver != "" {
		v, err := absences.ParseLeaveDuration(r.CarriedOver, day)
		if err != nil {
			return fail("carriedOver", absences.CodeInvalid)
		}
		ent.CarriedOver = &v
	}
	if ent.UsedOutside, err = absences.ParseLeaveDuration(r.UsedOutside, day); err != nil {
		return fail("usedOutside", absences.CodeInvalid)
	}
	current, err := q.EntitlementsOf(ctx, e.ID)
	if err != nil {
		return uuid.Nil, err
	}
	res.Action = "create"
	for _, c := range current {
		if int(c.Year) != r.Year {
			continue
		}
		before := absences.Entitlement{Days: int(c.Days), CarriedOver: intPtr(c.CarriedOverMinutes), UsedOutside: int(c.UsedOutsideMinutes), OnDemandOutside: int(c.OnDemandUsedOutside)}
		res.Action, res.Changes = "unchanged", before.Changes(ent)
		if len(res.Changes) > 0 {
			res.Action = "update"
		}
	}
	if res.Action == "unchanged" {
		return uuid.Nil, nil
	}
	return e.Person, q.SetEntitlement(ctx, entitlementParams(e.ID, r.Year, ent))
}
