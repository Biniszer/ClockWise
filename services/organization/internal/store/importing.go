package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Biniszer/clockwise/libs/go/infra/events"
	"github.com/Biniszer/clockwise/services/organization/gen/db"
	"github.com/Biniszer/clockwise/services/organization/internal/organization"
)

type ImportAction string

const (
	ImportCreate    ImportAction = "create"
	ImportUpdate    ImportAction = "update"
	ImportUnchanged ImportAction = "unchanged"
	ImportError     ImportAction = "error"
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
	Action         ImportAction
	Changes        []string
	Errors         []organization.FieldError
}

type ImportOutcome struct {
	Rows     []ImportedRow
	Counts   ImportCounts
	Accounts []AccountRequest
}

type ImportOptions struct {
	CreateAccounts bool
	Apply          bool
	Acknowledged   ImportCounts
}

var errPreviewOnly = errors.New("preview only")

func (s *Store) Import(ctx context.Context, rows []organization.ImportRow, opt ImportOptions) (ImportOutcome, error) {
	var out ImportOutcome
	err := s.inTxWith(ctx, func(tx pgx.Tx) error {
		q := db.New(tx)
		if err := q.LockDepartmentTree(ctx); err != nil {
			return fmt.Errorf("lock department tree: %w", err)
		}
		departments, err := allDepartments(ctx, q)
		if err != nil {
			return err
		}
		seen := map[[2]string]bool{}
		for _, r := range rows {
			res := ImportedRow{Row: r.Row, EmployeeNumber: r.EmployeeNumber, Errors: r.Errors}
			key := [2]string{r.EmployeeNumber, r.From.String()}
			if len(res.Errors) == 0 && seen[key] {
				res.Errors = append(res.Errors, organization.FieldError{Field: "from", Code: organization.CodeDuplicateRow})
			}
			seen[key] = true
			department, ok := organization.ResolveDepartment(departments, r.Department, r.From)
			if len(res.Errors) == 0 && !ok {
				res.Errors = append(res.Errors, organization.FieldError{Field: "department", Code: organization.CodeUnknownDepartment})
			}
			if len(res.Errors) == 0 {
				if err := s.importInSavepoint(ctx, tx, r, department, opt, &res, &out); err != nil {
					return err
				}
			}
			if len(res.Errors) > 0 {
				res.Action, res.Changes = ImportError, nil
			}
			switch res.Action {
			case ImportCreate:
				out.Counts.Create++
			case ImportUpdate:
				out.Counts.Update++
			case ImportUnchanged:
				out.Counts.Unchanged++
			case ImportError:
				out.Counts.Error++
			}
			out.Rows = append(out.Rows, res)
		}
		switch {
		case !opt.Apply || out.Counts.Error > 0:
			return errPreviewOnly
		case out.Counts != opt.Acknowledged:
			return organization.ErrImportChanged
		}
		return nil
	})
	if errors.Is(err, errPreviewOnly) {
		err = nil
	}
	return out, err
}

func (s *Store) importRow(ctx context.Context, q *db.Queries, publish func(events.Event, error) error, r organization.ImportRow,
	department uuid.UUID, opt ImportOptions, res *ImportedRow, out *ImportOutcome) error {
	fail := func(field string, err error) error {
		code := organization.CodeInvalid
		var ruleErr *organization.RuleError
		switch {
		case errors.As(err, &ruleErr):
			code = ruleErr.Code
		case errors.Is(err, organization.ErrLoginTaken):
			code = "login_taken"
		case errors.Is(err, organization.ErrLoginImmutable):
			code = "login_immutable"
		case errors.Is(err, organization.ErrEmployeeNumberTaken):
			code = "employee_number_taken"
		default:
			var invalid *organization.InvalidError
			if !errors.As(err, &invalid) {
				return err
			}
		}
		res.Errors = append(res.Errors, organization.FieldError{Field: field, Code: code})
		return nil
	}
	p, created, changes, err := importPerson(ctx, q, publish, r)
	if err != nil {
		return fail("employeeNumber", err)
	}
	if r.Login != "" && opt.CreateAccounts && !p.Account.HasAccount() {
		if err := freeLogin(ctx, q, p.ID, r.Login, out.Accounts); err != nil {
			return fail("login", err)
		}
		claimed := slices.ContainsFunc(out.Accounts, func(c AccountRequest) bool { return c.PersonID == p.ID })
		if !claimed && (p.Account != organization.AccountPending || p.Login.Value != r.Login) {
			out.Accounts = append(out.Accounts, AccountRequest{PersonID: p.ID, Login: r.Login, Email: emailOf(r, p.Email)})
			changes = append(changes, "account")
		}
	} else if r.Login != "" && p.Account.HasAccount() && p.Login.Value != r.Login {
		return fail("login", organization.ErrLoginImmutable)
	}
	employmentChanges, err := importEmployment(ctx, q, publish, p.ID, r, department)
	if err != nil {
		return fail("employment", err)
	}
	changes = append(changes, employmentChanges...)
	switch {
	case created:
		res.Action = ImportCreate
	case len(changes) > 0:
		res.Action, res.Changes = ImportUpdate, changes
	default:
		res.Action = ImportUnchanged
	}
	return nil
}

func freeLogin(ctx context.Context, q *db.Queries, person uuid.UUID, login string, claimed []AccountRequest) error {
	if err := organization.CheckLogin(login); err != nil {
		return err
	}
	for _, c := range claimed {
		if (c.Login == login) != (c.PersonID == person) {
			return organization.ErrLoginTaken
		}
	}
	taken, err := q.LoginTaken(ctx, db.LoginTakenParams{Login: login, PersonID: person})
	if err != nil {
		return fmt.Errorf("check login: %w", err)
	}
	if taken {
		return organization.ErrLoginTaken
	}
	return nil
}

func importPerson(ctx context.Context, q *db.Queries, publish func(events.Event, error) error, r organization.ImportRow) (
	organization.Person, bool, []string, error) {
	id, err := q.LockPersonByEmployeeNumber(ctx, &r.EmployeeNumber)
	if errors.Is(err, pgx.ErrNoRows) {
		data, err := organization.CheckPersonData(organization.PersonData{
			FirstName: r.FirstName, LastName: r.LastName, Email: emailOf(r, organization.Opt[string]{}),
			EmployeeNumber: organization.Some(r.EmployeeNumber),
		})
		if err != nil {
			return organization.Person{}, false, nil, err
		}
		p := organization.Person{ID: newID(), PersonData: data, Account: organization.AccountNone, Version: 1}
		err = q.InsertPerson(ctx, db.InsertPersonParams{
			ID: p.ID, FirstName: p.FirstName, LastName: p.LastName,
			Email: p.Email.Ptr(), EmployeeNumber: p.EmployeeNumber.Ptr(), Version: p.Version,
		})
		if uniqueViolation(err, "persons_employee_number_key") {
			return organization.Person{}, false, nil, organization.ErrEmployeeNumberTaken
		}
		if err != nil {
			return organization.Person{}, false, nil, fmt.Errorf("insert person: %w", err)
		}
		return p, true, nil, publish(personEvent(p))
	}
	if err != nil {
		return organization.Person{}, false, nil, fmt.Errorf("load person %s: %w", r.EmployeeNumber, err)
	}
	p, err := lockPerson(ctx, q, id)
	if errors.Is(err, organization.ErrNotFound) {
		return organization.Person{}, false, nil, organization.ErrEmployeeNumberTaken
	}
	if err != nil {
		return organization.Person{}, false, nil, err
	}
	data, err := organization.CheckPersonData(organization.PersonData{
		FirstName: r.FirstName, LastName: r.LastName, Email: emailOf(r, p.Email), EmployeeNumber: p.EmployeeNumber,
	})
	if err != nil {
		return organization.Person{}, false, nil, err
	}
	var changes []string
	for _, c := range []struct {
		field   string
		changed bool
	}{{"firstName", data.FirstName != p.FirstName}, {"lastName", data.LastName != p.LastName}, {"email", data.Email != p.Email}} {
		if c.changed {
			changes = append(changes, c.field)
		}
	}
	if len(changes) == 0 {
		return p, false, nil, nil
	}
	p.PersonData, p.Version = data, p.Version+1
	if err := q.UpdatePerson(ctx, db.UpdatePersonParams{
		ID: p.ID, FirstName: p.FirstName, LastName: p.LastName,
		Email: p.Email.Ptr(), EmployeeNumber: p.EmployeeNumber.Ptr(), Version: p.Version,
	}); err != nil {
		return organization.Person{}, false, nil, fmt.Errorf("update person: %w", err)
	}
	return p, false, changes, publish(personEvent(p))
}

func emailOf(r organization.ImportRow, current organization.Opt[string]) organization.Opt[string] {
	switch {
	case r.Email == nil:
		return current
	case *r.Email == "":
		return organization.Opt[string]{}
	}
	return organization.Some(*r.Email)
}

func importEmployment(ctx context.Context, q *db.Queries, publish func(events.Event, error) error, personID uuid.UUID,
	r organization.ImportRow, department uuid.UUID) ([]string, error) {
	rows, err := q.EmploymentsOfPerson(ctx, personID)
	if err != nil {
		return nil, fmt.Errorf("load employments of %s: %w", personID, err)
	}
	var existing *db.Employment
	for i := range rows {
		if dateOf(rows[i].StartDate) == r.From {
			existing = &rows[i]
		}
	}
	if existing == nil {
		end := organization.Opt[organization.Date]{}
		if r.To != nil {
			end = *r.To
		}
		e, err := organization.NewEmployment(newID(), personID, r.From, end, department, r.Fte, organization.DefaultNorm, organization.Opt[int]{})
		if err != nil {
			return nil, err
		}
		if err := departmentsStarted(ctx, q, e); err != nil {
			return nil, err
		}
		axes, err := json.Marshal(e.Axes)
		if err != nil {
			return nil, fmt.Errorf("encode employment: %w", err)
		}
		if err := q.InsertEmployment(ctx, db.InsertEmploymentParams{
			ID: e.ID, PersonID: e.PersonID, StartDate: e.Start.Time(), EndDate: timePtr(e.End), Axes: axes, Version: e.Version,
		}); err != nil {
			return nil, fmt.Errorf("insert employment: %w", err)
		}
		return []string{"employment"}, publish(employmentEvent(e))
	}
	row, err := q.LockEmployment(ctx, existing.ID)
	if err != nil {
		return nil, fmt.Errorf("lock employment %s: %w", existing.ID, err)
	}
	e, err := employment(row)
	if err != nil {
		return nil, err
	}
	changes, err := e.ApplyImport(department, r.Fte, r.To)
	if err != nil || len(changes) == 0 {
		return nil, err
	}
	if err := departmentsStarted(ctx, q, e); err != nil {
		return nil, err
	}
	e.Version++
	axes, err := json.Marshal(e.Axes)
	if err != nil {
		return nil, fmt.Errorf("encode employment: %w", err)
	}
	if err := q.UpdateEmployment(ctx, db.UpdateEmploymentParams{
		ID: e.ID, StartDate: e.Start.Time(), EndDate: timePtr(e.End), Axes: axes, Version: e.Version,
	}); err != nil {
		return nil, fmt.Errorf("update employment: %w", err)
	}
	return changes, publish(employmentEvent(e))
}

func (s *Store) importInSavepoint(ctx context.Context, tx pgx.Tx, r organization.ImportRow, department uuid.UUID,
	opt ImportOptions, res *ImportedRow, out *ImportOutcome) error {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return fmt.Errorf("savepoint: %w", err)
	}
	publish := func(e events.Event, err error) error {
		if err != nil {
			return err
		}
		return enqueue(ctx, sp, e)
	}
	requested := len(out.Accounts)
	if err := s.importRow(ctx, db.New(sp), publish, r, department, opt, res, out); err != nil {
		_ = sp.Rollback(ctx)
		return err
	}
	if len(res.Errors) > 0 {
		out.Accounts = out.Accounts[:requested]
		return sp.Rollback(ctx)
	}
	return sp.Commit(ctx)
}
