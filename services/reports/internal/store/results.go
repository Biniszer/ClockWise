package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"
	"google.golang.org/protobuf/proto"

	"github.com/Biniszer/clockwise/libs/go/infra/events"
	"github.com/Biniszer/clockwise/libs/go/infra/push"
	"github.com/Biniszer/clockwise/services/reports/gen/db"
	worktimev1 "github.com/Biniszer/clockwise/services/reports/gen/proto/clockwise/worktime/v1"
	"github.com/Biniszer/clockwise/services/reports/internal/reports"
)

func Outcomes() events.Handler {
	return func(ctx context.Context, tx pgx.Tx, batch []events.Received) error {
		q := db.New(tx)
		var notify []uuid.UUID
		for _, r := range batch {
			if r.Payload == nil {
				continue
			}
			var m worktimev1.ReportOutcome
			if err := proto.Unmarshal(r.Payload, &m); err != nil {
				return err
			}
			id, err := uuid.Parse(m.Id)
			if err != nil {
				return fmt.Errorf("outcome %q: %w", m.Id, err)
			}
			params := db.RecordOutcomeParams{ID: id, State: "running", ResultPath: &m.Path}
			if m.State != worktimev1.ReportState_REPORT_STATE_DONE {
				params = db.RecordOutcomeParams{ID: id, State: "failed", Error: &m.Error}
			}
			owner, err := q.RecordOutcome(ctx, params)
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			notify = append(notify, owner)
		}
		return push.Notify(ctx, tx, notify)
	}
}

func fractions(raw []byte) ([]reports.Entry[float64], error) {
	var axis []Entry[Fraction]
	if err := json.Unmarshal(raw, &axis); err != nil {
		return nil, err
	}
	out := make([]reports.Entry[float64], 0, len(axis))
	for _, f := range axis {
		v := 0.0
		if f.Value.Denominator != 0 {
			v = float64(f.Value.Numerator) / float64(f.Value.Denominator)
		}
		out = append(out, reports.Entry[float64]{From: f.From, Value: v})
	}
	return out, nil
}

func lookup(ctx context.Context, q *db.Queries, j Job) (reports.Lookup, error) {
	l := reports.Lookup{Persons: map[uuid.UUID]reports.Person{}, Employments: map[uuid.UUID]reports.Employment{},
		Departments: map[uuid.UUID]string{}, Absences: map[uuid.UUID][]reports.Absence{}}
	persons, err := q.AllPersons(ctx)
	if err != nil {
		return l, err
	}
	for _, p := range persons {
		number := ""
		if p.EmployeeNumber != nil {
			number = *p.EmployeeNumber
		}
		l.Persons[p.ID] = reports.Person{FirstName: p.FirstName, LastName: p.LastName, EmployeeNumber: number}
	}
	departments, err := q.AllDepartments(ctx)
	if err != nil {
		return l, err
	}
	for _, d := range departments {
		l.Departments[d.ID] = d.Name
	}
	employments, err := q.AllEmployments(ctx)
	if err != nil {
		return l, err
	}
	for _, e := range employments {
		var axis []Entry[uuid.UUID]
		if err := json.Unmarshal(e.Department, &axis); err != nil {
			return l, fmt.Errorf("employment %s departments: %w", e.ID, err)
		}
		re := reports.Employment{Person: e.PersonID}
		for _, d := range axis {
			re.Department = append(re.Department, reports.Entry[uuid.UUID]{From: d.From, Value: d.Value})
		}
		if re.Fte, err = fractions(e.Fte); err != nil {
			return l, fmt.Errorf("employment %s fte: %w", e.ID, err)
		}
		l.Employments[e.ID] = re
	}
	if !slices.ContainsFunc(j.Definition.Columns, func(c reports.Column) bool { return c.Attribute == "absence" }) {
		return l, nil
	}
	absences, err := q.AbsencesBetween(ctx, db.AbsencesBetweenParams{FromDate: j.From, ToDate: j.To})
	if err != nil {
		return l, err
	}
	for _, a := range absences {
		l.Absences[a.EmploymentID] = append(l.Absences[a.EmploymentID], reports.Absence{Behaviour: a.Behaviour, From: a.FromDate, To: a.ToDate})
	}
	return l, nil
}

func (s *Store) build(ctx context.Context, q *db.Queries, j Job) ([]int64, int64, error) {
	compiled, err := reports.Compile(j.Definition)
	if err != nil {
		return nil, 0, err
	}
	l, err := lookup(ctx, q, j)
	if err != nil {
		return nil, 0, err
	}
	result, err := s.files.Get(ctx, *j.ResultPath)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = result.Close() }()
	pr, pw := io.Pipe()
	var g errgroup.Group
	g.Go(func() error {
		err := s.files.Put(ctx, TablePath(j.ID), pr)
		_ = pr.CloseWithError(err)
		return err
	})
	pager := reports.NewPager(pw)
	b := reports.NewBuilder(compiled, l, pager.Add)
	rows, err := func() (int64, error) {
		if err := reports.ReadResults(result, b.Result); err != nil {
			return 0, err
		}
		rows, err := b.Finish()
		if err != nil {
			return 0, err
		}
		return rows, pager.Close()
	}()
	_ = pw.CloseWithError(err)
	if werr := g.Wait(); err == nil {
		err = werr
	}
	return pager.Offsets, rows, err
}

func (s *Store) BuildNext(ctx context.Context) (bool, error) {
	found := false
	err := s.inTx(ctx, func(tx pgx.Tx, q *db.Queries) error {
		r, err := q.ClaimBuild(ctx)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		j, err := jobOf(r)
		if err != nil {
			return err
		}
		pages, rows, err := s.build(ctx, q, j)
		if err != nil {
			msg := err.Error()
			if ferr := q.FailBuild(ctx, db.FailBuildParams{ID: j.ID, Error: &msg}); ferr != nil {
				return ferr
			}
		} else {
			path := TablePath(j.ID)
			if err := q.FinishBuild(ctx, db.FinishBuildParams{ID: j.ID, TablePath: &path, Pages: pages, RowCount: &rows}); err != nil {
				return err
			}
		}
		return push.Notify(ctx, tx, []uuid.UUID{j.OrderedBy})
	})
	return found, err
}

func (s *Store) Expire(ctx context.Context) (int, error) {
	q := db.New(s.pool)
	rows, err := q.ExpiredJobs(ctx, s.now())
	if err != nil {
		return 0, err
	}
	for _, r := range rows {
		keys := []string{ItemsPath(r.ID)}
		for _, p := range []*string{r.ResultPath, r.TablePath} {
			if p != nil {
				keys = append(keys, *p)
			}
		}
		if err := s.files.Delete(ctx, keys...); err != nil {
			return 0, err
		}
		if err := q.DeleteJob(ctx, r.ID); err != nil {
			return 0, err
		}
	}
	return len(rows), nil
}

func (s *Store) Rows(ctx context.Context, actor, id uuid.UUID, from, limit int64) (Job, []reports.Row, error) {
	j, err := s.Job(ctx, actor, id)
	if err != nil {
		return Job{}, nil, err
	}
	if j.State != "done" || j.TablePath == nil {
		return Job{}, nil, ErrNotReady
	}
	var out []reports.Row
	for page := from / reports.PageRows; page < int64(len(j.Pages))-1 && int64(len(out)) < limit; page++ {
		frame, err := s.files.Range(ctx, *j.TablePath, j.Pages[page], j.Pages[page+1])
		if err != nil {
			return Job{}, nil, err
		}
		rows, err := reports.DecodePage(frame)
		if err != nil {
			return Job{}, nil, err
		}
		skip := max(0, from-page*reports.PageRows)
		for _, r := range rows[min(skip, int64(len(rows))):] {
			if int64(len(out)) == limit {
				break
			}
			out = append(out, r)
		}
	}
	return j, out, nil
}

func (s *Store) Table(ctx context.Context, actor, id uuid.UUID, maxRows int64) (Job, io.ReadCloser, error) {
	j, err := s.Job(ctx, actor, id)
	if err != nil {
		return Job{}, nil, err
	}
	if j.State != "done" || j.TablePath == nil {
		return Job{}, nil, ErrNotReady
	}
	if maxRows > 0 && j.Rows != nil && *j.Rows > maxRows {
		return Job{}, nil, ErrTooMany
	}
	body, err := s.files.Get(ctx, *j.TablePath)
	return j, body, err
}
