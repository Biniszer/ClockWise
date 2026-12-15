package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/klauspost/compress/zstd"
	"google.golang.org/protobuf/encoding/protodelim"
	"google.golang.org/protobuf/proto"

	"github.com/Biniszer/clockwise/libs/go/infra/events"
	"github.com/Biniszer/clockwise/libs/go/infra/push"
	"github.com/Biniszer/clockwise/libs/go/infra/scope"
	"github.com/Biniszer/clockwise/services/reports/gen/db"
	commonv1 "github.com/Biniszer/clockwise/services/reports/gen/proto/clockwise/common/v1"
	reportsv1 "github.com/Biniszer/clockwise/services/reports/gen/proto/clockwise/reports/v1"
	"github.com/Biniszer/clockwise/services/reports/internal/reports"
)

const (
	requestType = "clockwise.reports.report-request.v1"
	Retention   = 30 * 24 * time.Hour
	PreviewTTL  = time.Hour
	MaxPreview  = 5
)

var (
	ErrEmptyScope = errors.New("empty scope")
	ErrNotReady   = errors.New("report not ready")
	ErrTooMany    = errors.New("too many rows")
)

type OrderInput struct {
	TemplateID *uuid.UUID
	Definition *reports.Definition
	From, To   time.Time
	Filters    *reports.Filters
	Preview    bool
}

type Item struct {
	Employment uuid.UUID
	Person     uuid.UUID
	Department uuid.UUID
	From, To   time.Time
}

type Job struct {
	ID           uuid.UUID
	OrderedBy    uuid.UUID
	TemplateID   *uuid.UUID
	TemplateName string
	Definition   reports.Definition
	From, To     time.Time
	Preview      bool
	State        string
	ItemCount    int64
	ResultPath   *string
	TablePath    *string
	Rows         *int64
	Error        *string
	OrderedAt    time.Time
	ExpiresAt    time.Time
	Pages        []int64
}

func jobOf(r db.ReportJob) (Job, error) {
	j := Job{ID: r.ID, OrderedBy: r.OrderedBy, TemplateID: r.TemplateID, TemplateName: r.TemplateName, From: r.FromDate, To: r.ToDate,
		Preview: r.Preview, State: r.State, ItemCount: r.ItemCount, ResultPath: r.ResultPath, TablePath: r.TablePath, Rows: r.RowCount,
		Error: r.Error, OrderedAt: r.OrderedAt, ExpiresAt: r.ExpiresAt, Pages: r.Pages}
	if err := json.Unmarshal(r.Definition, &j.Definition); err != nil {
		return Job{}, fmt.Errorf("job %s definition: %w", r.ID, err)
	}
	return j, nil
}

func at[T any](axis []scope.Entry[T], day time.Time) (T, bool) {
	for i := len(axis) - 1; i >= 0; i-- {
		if !axis[i].From.After(day) {
			return axis[i].Value, true
		}
	}
	var zero T
	return zero, false
}

func inDepartment(departments map[uuid.UUID]scope.Department, department, root uuid.UUID, subtree bool, day time.Time) bool {
	for current, steps := department, 0; steps <= len(departments); steps++ {
		if current == root {
			return true
		}
		if !subtree {
			return false
		}
		d, ok := departments[current]
		if !ok {
			return false
		}
		parent, ok := at(d.Parent, day)
		if !ok || parent == nil {
			return false
		}
		current = *parent
	}
	return false
}

func (a access) items(rows []db.ReportEmploymentsRow, from, to time.Time, f reports.Filters) ([]Item, error) {
	targets := make([]scope.Employment, 0, len(rows))
	for _, r := range rows {
		e, err := employmentOf(db.EmploymentsCopy{ID: r.ID, PersonID: r.PersonID, StartDate: r.StartDate, EndDate: r.EndDate,
			Department: r.Department})
		if err != nil {
			return nil, err
		}
		targets = append(targets, e)
	}
	m := a.model(targets)
	departments := make(map[uuid.UUID]scope.Department, len(a.departments))
	for _, d := range a.departments {
		departments[d.ID] = d
	}
	var out []Item
	for _, e := range targets {
		if (len(f.PersonIDs) > 0 && !slices.Contains(f.PersonIDs, e.Person)) ||
			(len(f.EmploymentIDs) > 0 && !slices.Contains(f.EmploymentIDs, e.ID)) {
			continue
		}
		var open *Item
		for day := from; !day.After(to); day = day.AddDate(0, 0, 1) {
			department, _ := at(e.Department, day)
			ok := m.CoversDay(a.actor, PermissionRun, e.ID, day)
			if ok && len(f.Departments) > 0 {
				ok = slices.ContainsFunc(f.Departments, func(d reports.DepartmentFilter) bool {
					return inDepartment(departments, department, d.ID, d.Subtree, day)
				})
			}
			switch {
			case ok && open != nil:
				open.To, open.Department = day, department
			case ok:
				out = append(out, Item{Employment: e.ID, Person: e.Person, Department: department, From: day, To: day})
				open = &out[len(out)-1]
			default:
				open = nil
			}
		}
	}
	return out, nil
}

func protoDate(t time.Time) *commonv1.Date {
	return &commonv1.Date{Year: int32(t.Year()), Month: int32(t.Month()), Day: int32(t.Day())} //nolint:gosec
}

func itemsFile(items []Item) ([]byte, error) {
	var buf bytes.Buffer
	z, err := zstd.NewWriter(&buf)
	if err != nil {
		return nil, err
	}
	for _, it := range items {
		if _, err := protodelim.MarshalTo(z, &reportsv1.ReportItem{EmploymentId: it.Employment.String(),
			From: protoDate(it.From), To: protoDate(it.To)}); err != nil {
			return nil, err
		}
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func ItemsPath(id uuid.UUID) string { return "report-requests/" + id.String() + ".pb.zst" }

func TablePath(id uuid.UUID) string { return "report-tables/" + id.String() + ".json.zst" }

func (s *Store) Order(ctx context.Context, actor uuid.UUID, in OrderInput) (uuid.UUID, error) {
	if in.To.Before(in.From) {
		return uuid.Nil, &reports.InvalidError{Code: "validation", Detail: "to before from"}
	}
	var (
		def      reports.Definition
		name     string
		compiled reports.Compiled
		items    []Item
	)
	err := s.inTx(ctx, func(_ pgx.Tx, q *db.Queries) error {
		a, err := loadAccess(ctx, q, actor, s.today())
		if err != nil {
			return err
		}
		if !a.holds(PermissionRun) {
			return ErrForbidden
		}
		filters := reports.Filters{}
		if in.TemplateID != nil {
			r, err := q.GetTemplate(ctx, *in.TemplateID)
			if errors.Is(err, pgx.ErrNoRows) || (err == nil && r.OwnerID != actor && !r.Shared) {
				return ErrNotFound
			}
			if err != nil {
				return err
			}
			t, err := templateOf(r)
			if err != nil {
				return err
			}
			def, name, filters = t.Definition, t.Name, t.Definition.Filters
		} else {
			def, name = *in.Definition, "preview"
		}
		if in.Filters != nil {
			filters = *in.Filters
		}
		if compiled, err = reports.Compile(def); err != nil {
			return err
		}
		rows, err := q.ReportEmployments(ctx, db.ReportEmploymentsParams{FromDate: in.From, ToDate: in.To})
		if err != nil {
			return err
		}
		items, err = a.items(rows, in.From, in.To, filters)
		return err
	})
	if err != nil {
		return uuid.Nil, err
	}
	if len(items) == 0 {
		return uuid.Nil, ErrEmptyScope
	}
	if def.Grouping == reports.GroupingDepartment {
		slices.SortStableFunc(items, func(x, y Item) int { return bytes.Compare(x.Department[:], y.Department[:]) })
	}
	id := uuid.Must(uuid.NewV7())
	file, err := itemsFile(items)
	if err != nil {
		return uuid.Nil, err
	}
	if err := s.files.Put(ctx, ItemsPath(id), bytes.NewReader(file)); err != nil {
		return uuid.Nil, err
	}
	payload, err := proto.Marshal(&reportsv1.ReportRequest{Id: id.String(), ItemsPath: ItemsPath(id), ItemCount: int64(len(items)),
		Columns: compiled.Columns, Level: compiled.Level})
	if err != nil {
		return uuid.Nil, err
	}
	raw, err := json.Marshal(def)
	if err != nil {
		return uuid.Nil, err
	}
	ttl := Retention
	if in.Preview {
		ttl = PreviewTTL
	}
	err = s.inTx(ctx, func(tx pgx.Tx, q *db.Queries) error {
		if err := q.InsertJob(ctx, db.InsertJobParams{ID: id, OrderedBy: actor, TemplateID: in.TemplateID, TemplateName: name,
			Definition: raw, FromDate: in.From, ToDate: in.To, Preview: in.Preview, ItemCount: int64(len(items)),
			ExpiresAt: s.now().Add(ttl)}); err != nil {
			return err
		}
		if err := events.Enqueue(ctx, tx, events.Event{Topic: TopicRequests, Type: requestType, Source: Source,
			Key: []byte(id.String()), ID: uuid.Must(uuid.NewV7()), Payload: payload}); err != nil {
			return err
		}
		return push.Notify(ctx, tx, []uuid.UUID{actor})
	})
	return id, err
}

func (s *Store) Job(ctx context.Context, actor, id uuid.UUID) (Job, error) {
	r, err := db.New(s.pool).GetJob(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && r.OrderedBy != actor) {
		return Job{}, ErrNotFound
	}
	if err != nil {
		return Job{}, err
	}
	return jobOf(r)
}

func (s *Store) Jobs(ctx context.Context, actor uuid.UUID, before *uuid.UUID, limit int) ([]Job, error) {
	rows, err := db.New(s.pool).JobsOf(ctx, db.JobsOfParams{OrderedBy: actor, Before: before, PageSize: int32(limit)}) //nolint:gosec
	if err != nil {
		return nil, err
	}
	out := make([]Job, 0, len(rows))
	for _, r := range rows {
		j, err := jobOf(r)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, nil
}
