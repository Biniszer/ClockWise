package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/Biniszer/clockwise/libs/go/infra/scope"
	"github.com/Biniszer/clockwise/services/reports/gen/db"
	"github.com/Biniszer/clockwise/services/reports/internal/reports"
)

const (
	PermissionExport         = "export.run"
	PermissionExportTemplate = "export.template.manage"
	MaxExports               = 2
)

var (
	ErrBusy           = errors.New("export busy")
	ErrNothingChanged = errors.New("nothing changed")
)

type BlockedItem struct {
	Employment uuid.UUID
	Person     uuid.UUID
	Reason     string
}

type ExportBlockedError struct{ Items []BlockedItem }

func (e *ExportBlockedError) Error() string {
	return fmt.Sprintf("%d employments block the export", len(e.Items))
}

type NothingChangedError struct{ Previous uuid.UUID }

func (e *NothingChangedError) Error() string {
	return "nothing changed since export " + e.Previous.String()
}

func (e *NothingChangedError) Unwrap() error { return ErrNothingChanged }

type ExportTemplate struct {
	ID         uuid.UUID
	Name       string
	Definition reports.ExportDefinition
	Version    int64
}

type ExportTemplateInput struct {
	Name       string
	Definition reports.ExportDefinition
}

type Export struct {
	ID               uuid.UUID
	TemplateID       uuid.UUID
	TemplateName     string
	Definition       reports.ExportDefinition
	PeriodContaining time.Time
	Filters          reports.Filters
	Author           uuid.UUID
	CreatedAt        time.Time
	Path             string
	Items            int64
	Corrects         *uuid.UUID
}

func exportTemplateOf(r db.ExportTemplate) (ExportTemplate, error) {
	t := ExportTemplate{ID: r.ID, Name: r.Name, Version: r.Version}
	if err := json.Unmarshal(r.Definition, &t.Definition); err != nil {
		return ExportTemplate{}, fmt.Errorf("export template %s: %w", r.ID, err)
	}
	return t, nil
}

func exportOf(r db.Export) (Export, error) {
	x := Export{ID: r.ID, TemplateID: r.TemplateID, TemplateName: r.TemplateName, PeriodContaining: r.PeriodContaining,
		Author: r.AuthorID, CreatedAt: r.CreatedAt, Path: r.Path, Items: r.ItemCount, Corrects: r.Corrects}
	if err := json.Unmarshal(r.Definition, &x.Definition); err != nil {
		return Export{}, fmt.Errorf("export %s definition: %w", r.ID, err)
	}
	if err := json.Unmarshal(r.Filters, &x.Filters); err != nil {
		return Export{}, fmt.Errorf("export %s filters: %w", r.ID, err)
	}
	return x, nil
}

func (s *Store) exportAccess(ctx context.Context, q *db.Queries, actor uuid.UUID, manage bool) (access, error) {
	a, err := loadAccess(ctx, q, actor, s.today())
	if err != nil {
		return access{}, err
	}
	if !a.holds(PermissionExportTemplate) && (manage || !a.holds(PermissionExport)) {
		return access{}, ErrForbidden
	}
	return a, nil
}

func (s *Store) ExportTemplates(ctx context.Context, actor uuid.UUID) ([]ExportTemplate, error) {
	var out []ExportTemplate
	err := s.inTx(ctx, func(_ pgx.Tx, q *db.Queries) error {
		if _, err := s.exportAccess(ctx, q, actor, false); err != nil {
			return err
		}
		rows, err := q.AllExportTemplates(ctx)
		if err != nil {
			return err
		}
		for _, r := range rows {
			t, err := exportTemplateOf(r)
			if err != nil {
				return err
			}
			out = append(out, t)
		}
		return nil
	})
	return out, err
}

func (s *Store) ExportTemplate(ctx context.Context, actor, id uuid.UUID) (ExportTemplate, error) {
	var out ExportTemplate
	err := s.inTx(ctx, func(_ pgx.Tx, q *db.Queries) error {
		if _, err := s.exportAccess(ctx, q, actor, false); err != nil {
			return err
		}
		r, err := q.GetExportTemplate(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		out, err = exportTemplateOf(r)
		return err
	})
	return out, err
}

func (s *Store) SaveExportTemplate(ctx context.Context, actor uuid.UUID, id *uuid.UUID, expected int64, in ExportTemplateInput) (ExportTemplate, error) {
	if _, err := in.Definition.Compile(); err != nil {
		return ExportTemplate{}, err
	}
	raw, err := json.Marshal(in.Definition)
	if err != nil {
		return ExportTemplate{}, err
	}
	var out ExportTemplate
	err = s.inTx(ctx, func(_ pgx.Tx, q *db.Queries) error {
		if _, err := s.exportAccess(ctx, q, actor, true); err != nil {
			return err
		}
		var r db.ExportTemplate
		var err error
		if id == nil {
			r, err = q.InsertExportTemplate(ctx, db.InsertExportTemplateParams{ID: uuid.Must(uuid.NewV7()), Name: in.Name, Definition: raw})
		} else {
			if _, err := q.GetExportTemplate(ctx, *id); errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			r, err = q.UpdateExportTemplate(ctx, db.UpdateExportTemplateParams{ID: *id, Name: in.Name, Definition: raw, Expected: expected})
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrStaleVersion
			}
		}
		if err != nil {
			return err
		}
		out, err = exportTemplateOf(r)
		return err
	})
	return out, err
}

func (s *Store) DeleteExportTemplate(ctx context.Context, actor, id uuid.UUID, expected int64) error {
	return s.inTx(ctx, func(_ pgx.Tx, q *db.Queries) error {
		if _, err := s.exportAccess(ctx, q, actor, true); err != nil {
			return err
		}
		if _, err := q.GetExportTemplate(ctx, id); errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		n, err := q.DeleteExportTemplate(ctx, db.DeleteExportTemplateParams{ID: id, Expected: expected})
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrStaleVersion
		}
		return nil
	})
}

type ExportInput struct {
	TemplateID       uuid.UUID
	PeriodContaining time.Time
	Filters          reports.Filters
}

type plan struct {
	template ExportTemplate
	included []uuid.UUID
	versions map[uuid.UUID]int64
	previous *db.Export
}

func (s *Store) planExport(ctx context.Context, tx pgx.Tx, q *db.Queries, actor uuid.UUID, in ExportInput, filters []byte) (plan, error) {
	a, err := loadAccess(ctx, q, actor, s.today())
	if err != nil {
		return plan{}, err
	}
	if !a.holds(PermissionExport) {
		return plan{}, ErrForbidden
	}
	r, err := q.GetExportTemplate(ctx, in.TemplateID)
	if errors.Is(err, pgx.ErrNoRows) {
		return plan{}, ErrNotFound
	}
	if err != nil {
		return plan{}, err
	}
	p := plan{versions: map[uuid.UUID]int64{}}
	if p.template, err = exportTemplateOf(r); err != nil {
		return plan{}, err
	}
	rows, err := tx.Query(ctx, `SELECT e.id, e.person_id, e.start_date, e.end_date, e.department, c.period_from, c.period_to, c.state, c.version
		FROM employments_copy e
		LEFT JOIN closings_copy c ON c.employment_id = e.id AND c.period_from <= $1 AND c.period_to >= $1
		WHERE e.start_date <= $1 AND (e.end_date IS NULL OR e.end_date >= $1)`, in.PeriodContaining)
	if err != nil {
		return plan{}, err
	}
	defer rows.Close()
	departments := make(map[uuid.UUID]scope.Department, len(a.departments))
	for _, d := range a.departments {
		departments[d.ID] = d
	}
	var blocked []BlockedItem
	for rows.Next() {
		var c struct {
			ID, PersonID         uuid.UUID
			StartDate            time.Time
			EndDate              *time.Time
			Department           []byte
			PeriodFrom, PeriodTo *time.Time
			State                *string
			Version              *int64
		}
		if err := rows.Scan(&c.ID, &c.PersonID, &c.StartDate, &c.EndDate, &c.Department, &c.PeriodFrom, &c.PeriodTo, &c.State, &c.Version); err != nil {
			return plan{}, err
		}
		end := in.PeriodContaining
		if c.PeriodTo != nil {
			end = *c.PeriodTo
		}
		e, err := employmentOf(db.EmploymentsCopy{ID: c.ID, PersonID: c.PersonID, StartDate: c.StartDate, EndDate: c.EndDate, Department: c.Department})
		if err != nil {
			return plan{}, err
		}
		if !a.model([]scope.Employment{e}).CoversPeriod(actor, PermissionExport, e.ID, end) ||
			(len(in.Filters.PersonIDs) > 0 && !slices.Contains(in.Filters.PersonIDs, e.Person)) ||
			(len(in.Filters.EmploymentIDs) > 0 && !slices.Contains(in.Filters.EmploymentIDs, e.ID)) {
			continue
		}
		if len(in.Filters.Departments) > 0 {
			department, _ := at(e.Department, end)
			if !slices.ContainsFunc(in.Filters.Departments, func(d reports.DepartmentFilter) bool {
				return inDepartment(departments, department, d.ID, d.Subtree, end)
			}) {
				continue
			}
		}
		switch {
		case c.State == nil:
			blocked = append(blocked, BlockedItem{Employment: e.ID, Person: e.Person, Reason: "not_closed"})
		case *c.State != "closed":
			blocked = append(blocked, BlockedItem{Employment: e.ID, Person: e.Person, Reason: *c.State})
		default:
			p.included = append(p.included, e.ID)
			p.versions[e.ID] = *c.Version
		}
	}
	if err := rows.Err(); err != nil {
		return plan{}, err
	}
	if len(blocked) > 0 {
		slices.SortFunc(blocked, func(x, y BlockedItem) int { return slices.Compare(x.Employment[:], y.Employment[:]) })
		return plan{}, &ExportBlockedError{Items: blocked}
	}
	if len(p.included) == 0 {
		return plan{}, ErrEmptyScope
	}
	previous, err := q.LatestExport(ctx, db.LatestExportParams{TemplateID: in.TemplateID, PeriodContaining: in.PeriodContaining, Filters: filters})
	if err != nil {
		return plan{}, err
	}
	if len(previous) == 1 {
		var used map[uuid.UUID]int64
		if err := json.Unmarshal(previous[0].Closings, &used); err != nil {
			return plan{}, err
		}
		if maps.Equal(used, p.versions) {
			return plan{}, &NothingChangedError{Previous: previous[0].ID}
		}
		p.previous = &previous[0]
	}
	return p, nil
}

func (s *Store) exportRows(ctx context.Context, d reports.ExportDefinition, day time.Time, included []uuid.UUID, failed *error) func(func(reports.ExportLine) bool) {
	return func(yield func(reports.ExportLine) bool) {
		rows, err := s.pool.Query(ctx, `SELECT p.employee_number, p.first_name, p.last_name, c.period_from, c.period_to, c.measures,
				c.bank_balance, c.bank_payout
			FROM closings_copy c JOIN persons_copy p ON p.id = c.person_id
			WHERE c.employment_id = ANY($1) AND c.period_from <= $2 AND c.period_to >= $2
			ORDER BY p.employee_number NULLS LAST, p.last_name, p.first_name, c.employment_id`, included, day)
		if err != nil {
			*failed = err
			return
		}
		defer rows.Close()
		for rows.Next() {
			var r reports.ExportRow
			var number *string
			var measures []byte
			if err := rows.Scan(&number, &r.FirstName, &r.LastName, &r.PeriodFrom, &r.PeriodTo, &measures, &r.BankBalance, &r.BankPayout); err != nil {
				*failed = err
				return
			}
			if number != nil {
				r.EmployeeNumber = *number
			}
			if err := json.Unmarshal(measures, &r.Measures); err != nil {
				*failed = err
				return
			}
			if !yield(d.Line(r)) {
				return
			}
		}
		*failed = rows.Err()
	}
}

func (s *Store) RunExport(ctx context.Context, actor uuid.UUID, in ExportInput) (Export, error) {
	select {
	case s.exporting <- struct{}{}:
		defer func() { <-s.exporting }()
	default:
		return Export{}, ErrBusy
	}
	filters, err := json.Marshal(in.Filters)
	if err != nil {
		return Export{}, err
	}
	var p plan
	if err := s.inTx(ctx, func(tx pgx.Tx, q *db.Queries) error {
		var err error
		p, err = s.planExport(ctx, tx, q, actor, in, filters)
		return err
	}); err != nil {
		return Export{}, err
	}
	id := uuid.Must(uuid.NewV7())
	path := "exports/" + id.String() + "." + p.template.Definition.Format
	data := reports.ExportData{ExportID: id.String(), PeriodContaining: in.PeriodContaining.Format(time.DateOnly)}
	var corrects *uuid.UUID
	if p.previous != nil {
		corrects = &p.previous.ID
		data.Corrects = p.previous.ID.String()
	}
	var failed error
	data.Rows = s.exportRows(ctx, p.template.Definition, in.PeriodContaining, p.included, &failed)
	pr, pw := io.Pipe()
	var g errgroup.Group
	g.Go(func() error {
		err := s.files.Put(ctx, path, pr)
		_ = pr.CloseWithError(err)
		return err
	})
	err = reports.WriteExport(pw, p.template.Definition, data)
	if err == nil {
		err = failed
	}
	_ = pw.CloseWithError(err)
	if werr := g.Wait(); err == nil {
		err = werr
	}
	if err != nil {
		return Export{}, err
	}
	definition, err := json.Marshal(p.template.Definition)
	if err != nil {
		return Export{}, err
	}
	versions, err := json.Marshal(p.versions)
	if err != nil {
		return Export{}, err
	}
	r, err := db.New(s.pool).InsertExport(ctx, db.InsertExportParams{ID: id, TemplateID: p.template.ID, TemplateName: p.template.Name,
		Definition: definition, PeriodContaining: in.PeriodContaining, Filters: filters, AuthorID: actor, CreatedAt: s.now(), Path: path,
		ItemCount: int64(len(p.included)), Corrects: corrects, Closings: versions})
	if err != nil {
		return Export{}, err
	}
	return exportOf(r)
}

func (s *Store) exportReader(ctx context.Context, actor uuid.UUID) error {
	return s.inTx(ctx, func(_ pgx.Tx, q *db.Queries) error {
		_, err := s.exportAccess(ctx, q, actor, false)
		return err
	})
}

func (s *Store) Export(ctx context.Context, actor, id uuid.UUID) (Export, error) {
	if err := s.exportReader(ctx, actor); err != nil {
		return Export{}, err
	}
	r, err := db.New(s.pool).GetExport(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Export{}, ErrNotFound
	}
	if err != nil {
		return Export{}, err
	}
	return exportOf(r)
}

func (s *Store) Exports(ctx context.Context, actor uuid.UUID, before *uuid.UUID, limit int) ([]Export, error) {
	if err := s.exportReader(ctx, actor); err != nil {
		return nil, err
	}
	rows, err := db.New(s.pool).ListExports(ctx, db.ListExportsParams{Before: before, PageSize: int32(limit)}) //nolint:gosec
	if err != nil {
		return nil, err
	}
	out := make([]Export, 0, len(rows))
	for _, r := range rows {
		x, err := exportOf(r)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, nil
}

func (s *Store) ExportFile(ctx context.Context, actor, id uuid.UUID) (Export, io.ReadCloser, error) {
	x, err := s.Export(ctx, actor, id)
	if err != nil {
		return Export{}, nil, err
	}
	body, err := s.files.Get(ctx, x.Path)
	return x, body, err
}
