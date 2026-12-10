package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Biniszer/clockwise/libs/go/infra/localtime"
	"github.com/Biniszer/clockwise/libs/go/infra/push"
	"github.com/Biniszer/clockwise/libs/go/infra/scope"
	"github.com/Biniszer/clockwise/services/schedules/gen/db"
	"github.com/Biniszer/clockwise/services/schedules/internal/schedules"
)

const PermissionTemplates = "schedule.template.manage"

var (
	ErrUnknownTemplate = errors.New("unknown template")
	ErrDayPublished    = errors.New("day published")
)

func (a Access) anywhere(permission string) bool {
	all, ids := scope.New(a.departments, a.own, a.grants, a.today).Departments(a.actor, permission, a.today)
	return all || len(ids) > 0
}

type Template struct {
	ID   uuid.UUID
	Name string
	Days []schedules.Day
}

func validateDays(days []schedules.Day) error {
	for i, d := range days {
		if _, err := d.Resolve(time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC), time.UTC); err != nil {
			var invalid *schedules.InvalidDayError
			if errors.As(err, &invalid) {
				return &DayError{Index: i, Err: invalid}
			}
			return err
		}
	}
	return nil
}

func (s *Store) allowed(ctx context.Context, actor uuid.UUID, permissions ...string) error {
	return s.inTx(ctx, func(_ pgx.Tx, q *db.Queries) error {
		w, err := loadWorld(ctx, q)
		if err != nil {
			return err
		}
		a, err := s.access(ctx, q, w, actor)
		if err != nil {
			return err
		}
		for _, p := range permissions {
			if a.anywhere(p) {
				return nil
			}
		}
		return ErrForbidden
	})
}

func (s *Store) Templates(ctx context.Context, actor uuid.UUID) ([]Template, error) {
	if err := s.allowed(ctx, actor, PermissionTemplates, PermissionEdit); err != nil {
		return nil, err
	}
	rows, err := db.New(s.pool).ListTemplates(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Template, 0, len(rows))
	for _, r := range rows {
		t := Template{ID: r.ID, Name: r.Name}
		if err := json.Unmarshal(r.Days, &t.Days); err != nil {
			return nil, fmt.Errorf("template %s: %w", r.ID, err)
		}
		out = append(out, t)
	}
	return out, nil
}

func (s *Store) SaveTemplate(ctx context.Context, actor uuid.UUID, t Template, create bool) (Template, error) {
	if err := validateDays(t.Days); err != nil {
		return Template{}, err
	}
	if err := s.allowed(ctx, actor, PermissionTemplates); err != nil {
		return Template{}, err
	}
	days := make([]schedules.Day, 0, len(t.Days))
	for _, d := range t.Days {
		days = append(days, d.Local())
	}
	t.Days = days
	raw, err := json.Marshal(days)
	if err != nil {
		return Template{}, err
	}
	q := db.New(s.pool)
	if create {
		t.ID = uuid.Must(uuid.NewV7())
		return t, q.InsertTemplate(ctx, db.InsertTemplateParams{ID: t.ID, Name: t.Name, Days: raw, CreatedBy: actor})
	}
	n, err := q.UpdateTemplate(ctx, db.UpdateTemplateParams{ID: t.ID, Name: t.Name, Days: raw})
	if err == nil && n == 0 {
		err = ErrUnknownTemplate
	}
	return t, err
}

func (s *Store) DeleteTemplate(ctx context.Context, actor, id uuid.UUID) error {
	if err := s.allowed(ctx, actor, PermissionTemplates); err != nil {
		return err
	}
	n, err := db.New(s.pool).DeleteTemplate(ctx, id)
	if err == nil && n == 0 {
		err = ErrUnknownTemplate
	}
	return err
}

type Offset struct {
	Employment uuid.UUID
	Offset     int
}

func (s *Store) ApplyTemplate(ctx context.Context, actor, id uuid.UUID, from, to, cycleStart time.Time, offsets []Offset) ([]schedules.Warning, error) {
	dates, err := days(from, to)
	if err != nil {
		return nil, err
	}
	row, err := db.New(s.pool).GetTemplate(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrUnknownTemplate
	}
	if err != nil {
		return nil, err
	}
	var cycle []schedules.Day
	if err := json.Unmarshal(row.Days, &cycle); err != nil {
		return nil, err
	}
	start := schedules.Date(cycleStart)
	var inputs []DraftInput
	for _, o := range offsets {
		for _, d := range dates {
			n := int(d.Sub(start).Hours()/24) + o.Offset
			i := ((n % len(cycle)) + len(cycle)) % len(cycle)
			inputs = append(inputs, DraftInput{Employment: o.Employment, Date: d, Day: cycle[i]})
		}
	}
	return s.SaveDrafts(ctx, actor, inputs)
}

func (s *Store) CopyPeriod(ctx context.Context, actor uuid.UUID, employments []uuid.UUID, department *uuid.UUID, sourceFrom, sourceTo, targetFrom time.Time) ([]schedules.Warning, error) {
	dates, err := days(sourceFrom, sourceTo)
	if err != nil {
		return nil, err
	}
	shift := int(schedules.Date(targetFrom).Sub(dates[0]).Hours() / 24)
	var inputs []DraftInput
	err = s.readTx(ctx, func(q *db.Queries) error {
		w, err := loadWorld(ctx, q)
		if err != nil {
			return err
		}
		if department != nil {
			if !w.ids[*department] {
				return fmt.Errorf("%w: %s", ErrUnknownDepartment, *department)
			}
			keys, err := inDepartment(ctx, q, w, *department, dates)
			if err != nil {
				return err
			}
			employments = employmentIDs(keys)
		}
		rows, err := q.EmploymentsByIDs(ctx, employments)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		var persons []uuid.UUID
		for _, r := range rows {
			persons = append(persons, r.PersonID)
		}
		p, err := loadPlans(ctx, q, w, persons, dates[0], dates[len(dates)-1])
		if err != nil {
			return err
		}
		for _, r := range rows {
			for _, d := range dates {
				day, ok := p.row(p.employments[r.ID], d).published[d.Format(time.DateOnly)]
				if !ok {
					continue
				}
				local := day.Local()
				local.Changed = false
				inputs = append(inputs, DraftInput{Employment: r.ID, Date: d.AddDate(0, 0, shift), Day: local})
			}
		}
		return nil
	})
	if err != nil || len(inputs) == 0 {
		return nil, err
	}
	return s.SaveDrafts(ctx, actor, inputs)
}

func (s *Store) SetAvailability(ctx context.Context, person uuid.UUID, day time.Time, start, end, note *string) error {
	day = schedules.Date(day)
	if (start == nil) != (end == nil) {
		return &DayError{Err: &schedules.InvalidDayError{Code: "invalid_availability", Detail: "startTime and endTime together"}}
	}
	if start != nil {
		sh, sm, err1 := localtime.Clock(*start)
		eh, em, err2 := localtime.Clock(*end)
		if err1 != nil || err2 != nil || eh*60+em <= sh*60+sm {
			return &DayError{Err: &schedules.InvalidDayError{Code: "invalid_availability", Detail: "times within one day, end after start"}}
		}
	}
	return s.inTx(ctx, func(tx pgx.Tx, q *db.Queries) error {
		if err := lockPersons(ctx, tx, []uuid.UUID{person}); err != nil {
			return err
		}
		if err := s.dayPublished(ctx, q, person, day); err != nil {
			return err
		}
		if err := q.UpsertAvailability(ctx, db.UpsertAvailabilityParams{PersonID: person, Date: day, StartTime: start, EndTime: end, Note: note}); err != nil {
			return err
		}
		return push.Notify(ctx, tx, []uuid.UUID{person})
	})
}

func (s *Store) ClearAvailability(ctx context.Context, person uuid.UUID, day time.Time) error {
	day = schedules.Date(day)
	return s.inTx(ctx, func(tx pgx.Tx, q *db.Queries) error {
		if err := lockPersons(ctx, tx, []uuid.UUID{person}); err != nil {
			return err
		}
		if err := s.dayPublished(ctx, q, person, day); err != nil {
			return err
		}
		if err := q.DeleteAvailability(ctx, db.DeleteAvailabilityParams{PersonID: person, Date: day}); err != nil {
			return err
		}
		return push.Notify(ctx, tx, []uuid.UUID{person})
	})
}

func (s *Store) dayPublished(ctx context.Context, q *db.Queries, person uuid.UUID, day time.Time) error {
	w, err := loadWorld(ctx, q)
	if err != nil {
		return err
	}
	p, err := loadPlans(ctx, q, w, []uuid.UUID{person}, day, day)
	if err != nil {
		return err
	}
	for _, e := range p.employments {
		if _, ok := p.row(e, day).published[day.Format(time.DateOnly)]; ok {
			return ErrDayPublished
		}
	}
	return nil
}
