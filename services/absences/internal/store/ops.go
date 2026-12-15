package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Biniszer/clockwise/libs/go/infra/push"
	"github.com/Biniszer/clockwise/services/absences/gen/db"
	"github.com/Biniszer/clockwise/services/absences/internal/absences"
)

type Request struct {
	Employment uuid.UUID
	Type       uuid.UUID
	From, To   time.Time
	Start, End *string
	ForDate    *time.Time
	Unit       *absences.Unit
	Note       *string
}

type View struct {
	Row       db.Absence
	Behaviour absences.Behaviour
	Minutes   int
	Days      int
}

func (s *Store) Types(ctx context.Context, actor uuid.UUID) ([]absences.Type, error) {
	q := db.New(s.pool)
	types, err := allTypes(ctx, q)
	if err != nil {
		return nil, err
	}
	w, err := loadWorld(ctx, q)
	if err != nil {
		return nil, err
	}
	a, err := s.access(ctx, q, w, actor)
	if err != nil {
		return nil, err
	}
	privileged := a.anywhere(PermissionEnter) || a.anywhere(PermissionConfigure)
	var out []absences.Type
	rows, err := q.ListTypes(ctx)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		t := types[r.ID]
		if privileged || (t.Active && t.EmployeeRequest) {
			out = append(out, t)
		}
	}
	return out, nil
}

func (s *Store) SaveType(ctx context.Context, actor uuid.UUID, t absences.Type, create bool) (absences.Type, error) {
	if err := t.Validate(); err != nil {
		return absences.Type{}, err
	}
	err := s.inTx(ctx, func(_ pgx.Tx, q *db.Queries) error {
		w, err := loadWorld(ctx, q)
		if err != nil {
			return err
		}
		a, err := s.access(ctx, q, w, actor)
		if err != nil {
			return err
		}
		if !a.anywhere(PermissionConfigure) {
			return ErrForbidden
		}
		params, err := json.Marshal(t.Params)
		if err != nil {
			return err
		}
		if create {
			t.ID = uuid.Must(uuid.NewV7())
			return q.InsertType(ctx, db.InsertTypeParams{ID: t.ID, Name: t.Name, Behaviour: string(t.Behaviour),
				EmployeeRequest: t.EmployeeRequest, Active: t.Active, LimitKind: string(t.Limit), LimitParams: params})
		}
		n, err := q.UpdateType(ctx, db.UpdateTypeParams{ID: t.ID, Name: t.Name, Behaviour: string(t.Behaviour),
			EmployeeRequest: t.EmployeeRequest, Active: t.Active, LimitKind: string(t.Limit), LimitParams: params})
		if err == nil && n == 0 {
			return ErrUnknownType
		}
		return err
	})
	return t, err
}

func (s *Store) SetEntitlement(ctx context.Context, actor, employment uuid.UUID, year int, ent absences.Entitlement) error {
	return s.inTx(ctx, func(tx pgx.Tx, q *db.Queries) error {
		e, w, err := s.employment(ctx, q, employment)
		if err != nil {
			return err
		}
		a, err := s.access(ctx, q, w, actor)
		if err != nil {
			return err
		}
		if !a.covers(PermissionEntitlement, e, time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC)) {
			return ErrForbidden
		}
		if err := q.SetEntitlement(ctx, entitlementParams(employment, year, ent)); err != nil {
			return err
		}
		return push.Notify(ctx, tx, []uuid.UUID{e.Person})
	})
}

func (s *Store) employment(ctx context.Context, q *db.Queries, id uuid.UUID) (absences.Employment, world, error) {
	row, err := q.GetEmployment(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return absences.Employment{}, world{}, fmt.Errorf("%w: %s", ErrUnknownEmployment, id)
	}
	if err != nil {
		return absences.Employment{}, world{}, err
	}
	e, err := employmentOf(row)
	if err != nil {
		return absences.Employment{}, world{}, err
	}
	w, err := loadWorld(ctx, q)
	return e, w, err
}

func candidate(r Request, person uuid.UUID) absences.Absence {
	return absences.Absence{ID: uuid.Must(uuid.NewV7()), Employment: r.Employment, Person: person, Type: r.Type,
		From: absences.Date(r.From), To: absences.Date(r.To), Start: r.Start, End: r.End, ForDate: r.ForDate, Unit: r.Unit,
		State: absences.Submitted}
}

func (s *Store) evaluate(ctx context.Context, q *db.Queries, w world, e absences.Employment, a absences.Absence) (absences.Result, absences.Type, error) {
	c, _, err := s.evaluation(ctx, q, w, e, a.From, a.To)
	if err != nil {
		return absences.Result{}, absences.Type{}, err
	}
	t, ok := c.Types[a.Type]
	if !ok {
		return absences.Result{}, absences.Type{}, fmt.Errorf("%w: %s", ErrUnknownType, a.Type)
	}
	r, err := absences.Evaluate(c, a)
	return r, t, err
}

func (s *Store) Preview(ctx context.Context, actor uuid.UUID, req Request) (absences.Result, error) {
	var out absences.Result
	err := s.inTx(ctx, func(_ pgx.Tx, q *db.Queries) error {
		e, w, err := s.employment(ctx, q, req.Employment)
		if err != nil {
			return err
		}
		a, err := s.access(ctx, q, w, actor)
		if err != nil {
			return err
		}
		if e.Person != actor && !a.covers(PermissionEnter, e, req.From) {
			return ErrForbidden
		}
		out, _, err = s.evaluate(ctx, q, w, e, candidate(req, e.Person))
		return err
	})
	return out, err
}

func (s *Store) RequestAbsence(ctx context.Context, actor uuid.UUID, req Request) (View, []absences.Warning, error) {
	var view View
	var warnings []absences.Warning
	err := s.inTx(ctx, func(tx pgx.Tx, q *db.Queries) error {
		if err := lockEmployments(ctx, tx, []uuid.UUID{req.Employment}); err != nil {
			return err
		}
		e, w, err := s.employment(ctx, q, req.Employment)
		if err != nil {
			return err
		}
		if e.Person != actor {
			return ErrForbidden
		}
		c := candidate(req, e.Person)
		r, t, err := s.evaluate(ctx, q, w, e, c)
		if err != nil {
			return err
		}
		if !t.Active || !t.EmployeeRequest {
			return ErrNotForEmployees
		}
		if len(r.Blocks) > 0 {
			return &BlockedError{Code: r.Blocks[0]}
		}
		view, err = s.insert(ctx, tx, q, w, e, t, c, req.Note, actor, nil, r)
		warnings = r.Warnings
		return err
	})
	return view, warnings, err
}

func (s *Store) insert(ctx context.Context, tx pgx.Tx, q *db.Queries, w world, e absences.Employment, t absences.Type, a absences.Absence,
	note *string, actor uuid.UUID, decided *uuid.UUID, r absences.Result,
) (View, error) {
	now := s.now()
	var decidedAt *time.Time
	if decided != nil {
		a.State = absences.Approved
		decidedAt = &now
	}
	var unit *string
	if a.Unit != nil {
		u := string(*a.Unit)
		unit = &u
	}
	if err := q.InsertAbsence(ctx, db.InsertAbsenceParams{
		ID: a.ID, EmploymentID: e.ID, PersonID: e.Person, TypeID: t.ID, FromDate: a.From, ToDate: a.To, StartTime: a.Start, EndTime: a.End,
		ForDate: a.ForDate, Unit: unit, Note: note, State: string(a.State), SubmittedBy: actor, SubmittedAt: now, DecidedBy: decided, DecidedAt: decidedAt,
	}); err != nil {
		return View{}, fmt.Errorf("insert absence: %w", err)
	}
	row := db.Absence{ID: a.ID, EmploymentID: e.ID, PersonID: e.Person, TypeID: t.ID, FromDate: a.From, ToDate: a.To, StartTime: a.Start,
		EndTime: a.End, ForDate: a.ForDate, Unit: unit, Note: note, State: string(a.State), SubmittedBy: actor, SubmittedAt: now,
		DecidedBy: decided, DecidedAt: decidedAt, Version: 1}
	action := "submit"
	if decided != nil {
		action = "enter"
	}
	if err := audit(ctx, q, a.ID, actor, now, action, nil, r.Warnings); err != nil {
		return View{}, err
	}
	if err := publish(ctx, tx, w, e, t, row); err != nil {
		return View{}, err
	}
	if err := push.Notify(ctx, tx, []uuid.UUID{e.Person}); err != nil {
		return View{}, err
	}
	return View{Row: row, Behaviour: t.Behaviour, Minutes: r.Usage.Total(), Days: r.Usage.Days()}, nil
}

func audit(ctx context.Context, q *db.Queries, absence, actor uuid.UUID, at time.Time, action string, reason *string, ws []absences.Warning) error {
	raw, err := json.Marshal(ws)
	if err != nil {
		return err
	}
	if raw == nil || string(raw) == "null" {
		raw = []byte("[]")
	}
	if err := q.InsertAudit(ctx, db.InsertAuditParams{ID: uuid.Must(uuid.NewV7()), AbsenceID: absence, ActorPersonID: actor, At: at,
		Action: action, Reason: reason, Warnings: raw}); err != nil {
		return fmt.Errorf("audit %s: %w", absence, err)
	}
	return nil
}

type Entry struct {
	Request
	Employments []uuid.UUID
	Department  *uuid.UUID
}

func (s *Store) Enter(ctx context.Context, actor uuid.UUID, en Entry) ([]View, []absences.Warning, error) {
	var views []View
	var warnings []absences.Warning
	err := s.inTx(ctx, func(tx pgx.Tx, q *db.Queries) error {
		w, err := loadWorld(ctx, q)
		if err != nil {
			return err
		}
		a, err := s.access(ctx, q, w, actor)
		if err != nil {
			return err
		}
		targets, skip, err := s.entryTargets(ctx, q, w, a, en)
		if err != nil {
			return err
		}
		ids := make([]uuid.UUID, 0, len(targets))
		for _, e := range targets {
			ids = append(ids, e.ID)
		}
		if err := lockEmployments(ctx, tx, ids); err != nil {
			return err
		}
		for _, e := range targets {
			req := en.Request
			req.Employment = e.ID
			c := candidate(req, e.Person)
			r, t, err := s.evaluate(ctx, q, w, e, c)
			if err != nil {
				return err
			}
			if len(r.Blocks) > 0 {
				if skip {
					continue
				}
				return &BlockedError{Code: r.Blocks[0]}
			}
			v, err := s.insert(ctx, tx, q, w, e, t, c, req.Note, actor, &actor, r)
			if err != nil {
				return err
			}
			views = append(views, v)
			warnings = append(warnings, r.Warnings...)
		}
		return nil
	})
	return views, warnings, err
}

func (s *Store) entryTargets(ctx context.Context, q *db.Queries, w world, a access, en Entry) ([]absences.Employment, bool, error) {
	from := absences.Date(en.From)
	if en.Department == nil {
		rows, err := q.EmploymentsByIDs(ctx, en.Employments)
		if err != nil {
			return nil, false, err
		}
		if len(rows) != len(en.Employments) || len(rows) == 0 {
			return nil, false, ErrUnknownEmployment
		}
		var out []absences.Employment
		for _, r := range rows {
			e, err := employmentOf(r)
			if err != nil {
				return nil, false, err
			}
			if !a.covers(PermissionEnter, e, from) {
				return nil, false, ErrForbidden
			}
			out = append(out, e)
		}
		return out, false, nil
	}
	department := *en.Department
	if !w.zones.Has(department) {
		return nil, false, fmt.Errorf("%w: %s", ErrUnknownDepartment, department)
	}
	if !a.department(PermissionEnter, department) {
		return nil, false, ErrForbidden
	}
	var subtree []uuid.UUID
	for _, d := range w.departments {
		if w.zones.Within(d.ID, department, from) {
			subtree = append(subtree, d.ID)
		}
	}
	rows, err := q.EmploymentsInDepartments(ctx, db.EmploymentsInDepartmentsParams{Since: from, Until: absences.Date(en.To), Departments: subtree})
	if err != nil {
		return nil, false, err
	}
	var out []absences.Employment
	for _, r := range rows {
		e, err := employmentOf(r)
		if err != nil {
			return nil, false, err
		}
		if !e.ActiveOn(from) || !a.covers(PermissionEnter, e, from) {
			continue
		}
		out = append(out, e)
	}
	return out, true, nil
}

type transition func(row *db.Absence, e absences.Employment, a access, q *db.Queries, w world) (action string, publish bool, warnings []absences.Warning, err error)

func (s *Store) transition(ctx context.Context, actor, id uuid.UUID, reason *string, step transition) (View, []absences.Warning, error) {
	var view View
	var warnings []absences.Warning
	err := s.inTx(ctx, func(tx pgx.Tx, q *db.Queries) error {
		row, err := q.GetAbsenceForUpdate(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: %s", ErrUnknownAbsence, id)
		}
		if err != nil {
			return err
		}
		if err := lockEmployments(ctx, tx, []uuid.UUID{row.EmploymentID}); err != nil {
			return err
		}
		e, w, err := s.employment(ctx, q, row.EmploymentID)
		if err != nil {
			return err
		}
		a, err := s.access(ctx, q, w, actor)
		if err != nil {
			return err
		}
		action, publishes, ws, err := step(&row, e, a, q, w)
		if err != nil {
			return err
		}
		warnings = ws
		now := s.now()
		if publishes {
			row.Version++
			row.DecidedBy, row.DecidedAt = &actor, &now
		}
		if err := q.UpdateAbsence(ctx, db.UpdateAbsenceParams{ID: row.ID, State: row.State, Cancellation: row.Cancellation, Reason: row.Reason,
			DecidedBy: row.DecidedBy, DecidedAt: row.DecidedAt, Version: row.Version}); err != nil {
			return fmt.Errorf("update absence: %w", err)
		}
		if err := push.Notify(ctx, tx, []uuid.UUID{row.PersonID}); err != nil {
			return err
		}
		if err := audit(ctx, q, row.ID, actor, now, action, reason, ws); err != nil {
			return err
		}
		t, err := q.GetType(ctx, row.TypeID)
		if err != nil {
			return err
		}
		at, err := typeOf(t)
		if err != nil {
			return err
		}
		if publishes {
			if err := publish(ctx, tx, w, e, at, row); err != nil {
				return err
			}
		}
		view = View{Row: row, Behaviour: at.Behaviour}
		return nil
	})
	return view, warnings, err
}

func ptr[T any](v T) *T { return &v }

func (s *Store) Withdraw(ctx context.Context, actor, id uuid.UUID) (View, error) {
	v, _, err := s.transition(ctx, actor, id, nil, func(row *db.Absence, _ absences.Employment, _ access, _ *db.Queries, _ world) (string, bool, []absences.Warning, error) {
		if row.PersonID != actor && row.SubmittedBy != actor {
			return "", false, nil, ErrForbidden
		}
		if row.State != string(absences.Submitted) {
			return "", false, nil, ErrInvalidState
		}
		row.State = string(absences.Withdrawn)
		return "withdraw", true, nil, nil
	})
	return v, err
}

func (s *Store) RequestCancellation(ctx context.Context, actor, id uuid.UUID) (View, error) {
	v, _, err := s.transition(ctx, actor, id, nil, func(row *db.Absence, e absences.Employment, _ access, _ *db.Queries, w world) (string, bool, []absences.Warning, error) {
		if row.PersonID != actor {
			return "", false, nil, ErrForbidden
		}
		loc, err := (absences.Calendar{Zones: w.zones}).Location(e, row.FromDate)
		if err != nil {
			return "", false, nil, err
		}
		if row.State != string(absences.Approved) || (row.Cancellation != nil && *row.Cancellation == "requested") ||
			!row.FromDate.After(absences.Date(s.now().In(loc))) {
			return "", false, nil, ErrInvalidState
		}
		row.Cancellation, row.Reason = ptr("requested"), nil
		return "request_cancellation", false, nil, nil
	})
	return v, err
}

func (s *Store) Decide(ctx context.Context, actor, id uuid.UUID, approve bool, reason *string) (View, []absences.Warning, error) {
	if !approve && (reason == nil || *reason == "") {
		return View{}, nil, ErrReasonRequired
	}
	return s.transition(ctx, actor, id, reason, func(row *db.Absence, e absences.Employment, a access, q *db.Queries, w world) (string, bool, []absences.Warning, error) {
		if !a.covers(PermissionApprove, e, row.FromDate) {
			return "", false, nil, ErrForbidden
		}
		if row.PersonID == actor {
			return "", false, nil, ErrOwnRequest
		}
		switch {
		case row.State == string(absences.Submitted) && approve:
			r, _, err := s.evaluate(ctx, q, w, e, absenceOf(*row))
			if err != nil {
				return "", false, nil, err
			}
			if len(r.Blocks) > 0 {
				return "", false, nil, &BlockedError{Code: r.Blocks[0]}
			}
			row.State = string(absences.Approved)
			return "approve", true, r.Warnings, nil
		case row.State == string(absences.Submitted):
			row.State, row.Reason = string(absences.Rejected), reason
			return "reject", true, nil, nil
		case row.Cancellation != nil && *row.Cancellation == "requested" && approve:
			row.State, row.Cancellation = string(absences.Cancelled), nil
			return "approve_cancellation", true, nil, nil
		case row.Cancellation != nil && *row.Cancellation == "requested":
			row.Cancellation, row.Reason = ptr("rejected"), reason
			return "reject_cancellation", false, nil, nil
		default:
			return "", false, nil, ErrInvalidState
		}
	})
}

func (s *Store) Cancel(ctx context.Context, actor, id uuid.UUID, reason string) (View, error) {
	if reason == "" {
		return View{}, ErrReasonRequired
	}
	v, _, err := s.transition(ctx, actor, id, &reason, func(row *db.Absence, e absences.Employment, a access, _ *db.Queries, _ world) (string, bool, []absences.Warning, error) {
		if !a.covers(PermissionApprove, e, row.FromDate) && !a.covers(PermissionEnter, e, row.FromDate) {
			return "", false, nil, ErrForbidden
		}
		if row.State != string(absences.Approved) {
			return "", false, nil, ErrInvalidState
		}
		row.State, row.Cancellation, row.Reason = string(absences.Cancelled), nil, &reason
		return "cancel", true, nil, nil
	})
	return v, err
}

func entitlementParams(employment uuid.UUID, year int, ent absences.Entitlement) db.SetEntitlementParams {
	p := db.SetEntitlementParams{EmploymentID: employment, Year: int32(year), Days: int32(ent.Days), //nolint:gosec
		UsedOutsideMinutes: int32(ent.UsedOutside), OnDemandUsedOutside: int32(ent.OnDemandOutside)} //nolint:gosec
	if ent.CarriedOver != nil {
		v := int32(*ent.CarriedOver) //nolint:gosec
		p.CarriedOverMinutes = &v
	}
	return p
}
