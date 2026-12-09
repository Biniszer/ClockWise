package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Biniszer/clockwise/libs/go/infra/events"
	"github.com/Biniszer/clockwise/libs/go/infra/push"
	"github.com/Biniszer/clockwise/services/schedules/gen/db"
	"github.com/Biniszer/clockwise/services/schedules/internal/schedules"
)

type month struct {
	employment uuid.UUID
	start      time.Time
}

type row struct {
	person    uuid.UUID
	published map[string]schedules.Day
	draft     map[string]schedules.Day
	version   int64
	dirty     bool
	bump      bool
}

type plans struct {
	employments map[uuid.UUID]schedules.Employment
	rows        map[month]*row
	zones       *schedules.Zones
	extras      schedules.Extras
}

func loadPlans(ctx context.Context, q *db.Queries, w world, persons []uuid.UUID, from, to time.Time) (*plans, error) {
	rows, err := q.EmploymentsOfPersons(ctx, persons)
	if err != nil {
		return nil, fmt.Errorf("load employments: %w", err)
	}
	employments, err := employmentsOf(rows)
	if err != nil {
		return nil, err
	}
	extras, from, to, err := loadExtras(ctx, q, persons, employments, from, to)
	if err != nil {
		return nil, err
	}
	months, err := q.PlanMonthsOfPersons(ctx, db.PlanMonthsOfPersonsParams{
		Persons: persons, Since: schedules.MonthOf(from.AddDate(0, 0, -7)), Until: schedules.MonthOf(to.AddDate(0, 0, 7)),
	})
	if err != nil {
		return nil, fmt.Errorf("load plans: %w", err)
	}
	p := &plans{employments: employments, rows: map[month]*row{}, zones: w.zones, extras: extras}
	for _, m := range months {
		r := &row{person: m.PersonID, version: m.Version}
		if err := json.Unmarshal(m.Published, &r.published); err != nil {
			return nil, fmt.Errorf("plan %s %s: %w", m.EmploymentID, m.Month.Format("2006-01"), err)
		}
		if err := json.Unmarshal(m.Draft, &r.draft); err != nil {
			return nil, fmt.Errorf("plan %s %s: %w", m.EmploymentID, m.Month.Format("2006-01"), err)
		}
		p.rows[month{m.EmploymentID, m.Month}] = r
	}
	return p, nil
}

func (p *plans) row(e schedules.Employment, date time.Time) *row {
	k := month{e.ID, schedules.MonthOf(date)}
	r, ok := p.rows[k]
	if !ok {
		r = &row{person: e.Person, published: map[string]schedules.Day{}, draft: map[string]schedules.Day{}}
		p.rows[k] = r
	}
	return r
}

func (p *plans) zone(k schedules.Key) (*time.Location, error) {
	e, ok := p.employments[k.Employment]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnknownEmployment, k.Employment)
	}
	return p.zones.Of(e, k.Date)
}

func (p *plans) layers(person uuid.UUID) (published, draft schedules.Layer, err error) {
	published, draft = schedules.Layer{}, schedules.Layer{}
	for m, r := range p.rows {
		if r.person != person {
			continue
		}
		for date, d := range r.published {
			k, err := key(m.employment, date)
			if err != nil {
				return nil, nil, err
			}
			published[k] = d
		}
		for date, d := range r.draft {
			k, err := key(m.employment, date)
			if err != nil {
				return nil, nil, err
			}
			loc, err := p.zone(k)
			if err != nil {
				return nil, nil, err
			}
			if draft[k], err = d.Resolve(k.Date, loc); err != nil {
				return nil, nil, fmt.Errorf("draft %s %s: %w", k.Employment, date, err)
			}
		}
	}
	return published, draft, nil
}

func key(employment uuid.UUID, date string) (schedules.Key, error) {
	d, err := time.Parse(time.DateOnly, date)
	if err != nil {
		return schedules.Key{}, fmt.Errorf("plan date %q: %w", date, err)
	}
	return schedules.Key{Employment: employment, Date: d}, nil
}

func (p *plans) save(ctx context.Context, tx pgx.Tx, q *db.Queries) ([]PublishedMonth, error) {
	var out []PublishedMonth
	var persons []uuid.UUID
	for m, r := range p.rows {
		if !r.dirty {
			continue
		}
		persons = append(persons, r.person)
		if r.bump {
			r.version++
		}
		published, err := json.Marshal(r.published)
		if err != nil {
			return nil, err
		}
		draft, err := json.Marshal(r.draft)
		if err != nil {
			return nil, err
		}
		if err := q.UpsertPlanMonth(ctx, db.UpsertPlanMonthParams{
			EmploymentID: m.employment, Month: m.start, PersonID: r.person, Published: published, Draft: draft, Version: r.version,
		}); err != nil {
			return nil, fmt.Errorf("save plan %s %s: %w", m.employment, m.start.Format("2006-01"), err)
		}
		if r.bump {
			ev, err := monthEvent(m.employment, r.person, m.start, r.published, r.version)
			if err != nil {
				return nil, err
			}
			if err := events.Enqueue(ctx, tx, ev); err != nil {
				return nil, err
			}
			out = append(out, PublishedMonth{Employment: m.employment, Month: m.start, Version: r.version})
		}
	}
	slices.SortFunc(out, func(a, b PublishedMonth) int {
		if c := slices.Compare(a.Employment[:], b.Employment[:]); c != 0 {
			return c
		}
		return a.Month.Compare(b.Month)
	})
	return out, push.Notify(ctx, tx, persons)
}

type DraftInput struct {
	Employment uuid.UUID
	Date       time.Time
	Day        schedules.Day
}

func within(e schedules.Employment, day time.Time) time.Time {
	if day.Before(e.Start) {
		return e.Start
	}
	if e.End != nil && day.After(*e.End) {
		return *e.End
	}
	return day
}

func (s *Store) authorize(c checker, p *plans, permission string, k schedules.Key) error {
	if !c.covers(permission, k.Employment, within(p.employments[k.Employment], k.Date)) {
		return ErrForbidden
	}
	loc, err := p.zone(k)
	if err != nil {
		return err
	}
	if s.past(loc, k.Date) && !c.covers(PermissionEditPast, k.Employment, within(p.employments[k.Employment], k.Date)) {
		return ErrPastDay
	}
	return nil
}

func (s *Store) prepare(ctx context.Context, q *db.Queries, tx pgx.Tx, actor uuid.UUID, keys []schedules.Key) (*plans, checker, error) {
	ids := make([]uuid.UUID, 0, len(keys))
	for _, k := range keys {
		ids = append(ids, k.Employment)
	}
	rows, err := q.EmploymentsByIDs(ctx, ids)
	if err != nil {
		return nil, checker{}, fmt.Errorf("load employments: %w", err)
	}
	targets, err := employmentsOf(rows)
	if err != nil {
		return nil, checker{}, err
	}
	persons := make([]uuid.UUID, 0, len(targets))
	for _, k := range keys {
		e, ok := targets[k.Employment]
		if !ok {
			return nil, checker{}, fmt.Errorf("%w: %s", ErrUnknownEmployment, k.Employment)
		}
		persons = append(persons, e.Person)
	}
	if err := lockPersons(ctx, tx, persons); err != nil {
		return nil, checker{}, err
	}
	w, err := loadWorld(ctx, q)
	if err != nil {
		return nil, checker{}, err
	}
	a, err := s.access(ctx, q, w, actor)
	if err != nil {
		return nil, checker{}, err
	}
	from, to := span(keys)
	p, err := loadPlans(ctx, q, w, persons, from, to)
	if err != nil {
		return nil, checker{}, err
	}
	return p, a.checker(p.employments), nil
}

func span(keys []schedules.Key) (time.Time, time.Time) {
	from, to := keys[0].Date, keys[0].Date
	for _, k := range keys {
		if k.Date.Before(from) {
			from = k.Date
		}
		if k.Date.After(to) {
			to = k.Date
		}
	}
	return from, to
}

func (s *Store) SaveDrafts(ctx context.Context, actor uuid.UUID, inputs []DraftInput) ([]schedules.Warning, error) {
	keys := make([]schedules.Key, len(inputs))
	for i, in := range inputs {
		keys[i] = schedules.Key{Employment: in.Employment, Date: schedules.Date(in.Date)}
	}
	var warnings []schedules.Warning
	err := s.inTx(ctx, func(tx pgx.Tx, q *db.Queries) error {
		p, c, err := s.prepare(ctx, q, tx, actor, keys)
		if err != nil {
			return err
		}
		for i, in := range inputs {
			k := keys[i]
			if err := s.authorize(c, p, PermissionEdit, k); err != nil {
				return err
			}
			loc, err := p.zone(k)
			if err != nil {
				return err
			}
			resolved, err := in.Day.Resolve(k.Date, loc)
			var invalid *schedules.InvalidDayError
			if errors.As(err, &invalid) {
				return &DayError{Index: i, Err: invalid}
			}
			if err != nil {
				return err
			}
			r := p.row(p.employments[k.Employment], k.Date)
			r.draft[k.Date.Format(time.DateOnly)] = resolved.Local()
			r.dirty = true
		}
		if warnings, err = p.draftWarnings(keys, c); err != nil {
			return err
		}
		_, err = p.save(ctx, tx, q)
		return err
	})
	return warnings, err
}

func (s *Store) DiscardDrafts(ctx context.Context, actor uuid.UUID, keys []schedules.Key) error {
	for i := range keys {
		keys[i].Date = schedules.Date(keys[i].Date)
	}
	return s.inTx(ctx, func(tx pgx.Tx, q *db.Queries) error {
		p, c, err := s.prepare(ctx, q, tx, actor, keys)
		if err != nil {
			return err
		}
		for _, k := range keys {
			if err := s.authorize(c, p, PermissionEdit, k); err != nil {
				return err
			}
			r := p.row(p.employments[k.Employment], k.Date)
			delete(r.draft, k.Date.Format(time.DateOnly))
			r.dirty = true
		}
		_, err = p.save(ctx, tx, q)
		return err
	})
}

func byPerson(p *plans, keys []schedules.Key) map[uuid.UUID][]schedules.Key {
	out := map[uuid.UUID][]schedules.Key{}
	for _, k := range keys {
		person := p.employments[k.Employment].Person
		if !slices.Contains(out[person], k) {
			out[person] = append(out[person], k)
		}
	}
	return out
}

func (p *plans) draftWarnings(keys []schedules.Key, c checker) ([]schedules.Warning, error) {
	var out []schedules.Warning
	for person, targets := range byPerson(p, keys) {
		published, draft, err := p.layers(person)
		if err != nil {
			return nil, err
		}
		effective := published.Over(draft)
		mine := schedules.Layer{}
		for _, k := range targets {
			if d, ok := effective[k]; ok {
				mine[k] = d
			}
		}
		planned := slices.Collect(maps.Keys(mine))
		out = append(out, mask(schedules.Collisions(planned, mine, append(published.Intervals(), draft.Intervals()...)), c)...)
		rest, err := schedules.Rest(planned, effective, p.zone)
		if err != nil {
			return nil, err
		}
		out = append(out, rest...)
		out = append(out, schedules.Outside(planned, p.employments)...)
		day, err := p.extras.DayWarnings(planned, mine, p.employments, p.zone)
		if err != nil {
			return nil, err
		}
		out = append(out, day...)
	}
	schedules.Sort(out)
	return dedupe(out), nil
}

func dedupe(ws []schedules.Warning) []schedules.Warning {
	out := make([]schedules.Warning, 0, len(ws))
	seen := map[string]bool{}
	for _, w := range ws {
		b, _ := json.Marshal(w)
		if !seen[string(b)] {
			seen[string(b)] = true
			out = append(out, w)
		}
	}
	return out
}

func mask(ws []schedules.Warning, c checker) []schedules.Warning {
	for i, w := range ws {
		if w.Other != nil && !c.covers(PermissionEdit, *w.Other, w.Date) {
			ws[i].Other = nil
		}
	}
	return ws
}

type PublishedMonth struct {
	Employment uuid.UUID
	Month      time.Time
	Version    int64
}

func (s *Store) Publish(ctx context.Context, actor, department uuid.UUID, from, to time.Time, accept bool) ([]PublishedMonth, error) {
	dates, err := days(from, to)
	if err != nil {
		return nil, err
	}
	var out []PublishedMonth
	err = s.inTx(ctx, func(tx pgx.Tx, q *db.Queries) error {
		w, err := loadWorld(ctx, q)
		if err != nil {
			return err
		}
		if !w.ids[department] {
			return fmt.Errorf("%w: %s", ErrUnknownDepartment, department)
		}
		a, err := s.access(ctx, q, w, actor)
		if err != nil {
			return err
		}
		if !a.department(PermissionPublish, department) {
			return ErrForbidden
		}
		candidates, err := inDepartment(ctx, q, w, department, dates)
		if err != nil {
			return err
		}
		if len(candidates) == 0 {
			return nil
		}
		p, c, err := s.prepare(ctx, q, tx, actor, candidates)
		if err != nil {
			return err
		}
		var targets []schedules.Key
		for _, k := range candidates {
			if _, ok := p.row(p.employments[k.Employment], k.Date).draft[k.Date.Format(time.DateOnly)]; !ok {
				continue
			}
			if !c.covers(PermissionPublish, k.Employment, within(p.employments[k.Employment], k.Date)) {
				continue
			}
			if err := s.authorize(c, p, PermissionPublish, k); err != nil {
				return err
			}
			targets = append(targets, k)
		}
		if len(targets) == 0 {
			return nil
		}
		if err := p.publish(ctx, q, actor, targets, accept, c, s.now()); err != nil {
			return err
		}
		out, err = p.save(ctx, tx, q)
		return err
	})
	return out, err
}

func inDepartment(ctx context.Context, q *db.Queries, w world, department uuid.UUID, dates []time.Time) ([]schedules.Key, error) {
	var subtree []uuid.UUID
	for _, d := range w.departments {
		for _, day := range dates {
			if w.zones.Within(d.ID, department, day) {
				subtree = append(subtree, d.ID)
				break
			}
		}
	}
	rows, err := q.EmploymentsInDepartments(ctx, db.EmploymentsInDepartmentsParams{
		Since: dates[0], Until: dates[len(dates)-1], Departments: subtree,
	})
	if err != nil {
		return nil, fmt.Errorf("employments of department %s: %w", department, err)
	}
	var keys []schedules.Key
	for _, r := range rows {
		e, err := employmentOf(r)
		if err != nil {
			return nil, err
		}
		for _, day := range dates {
			if d, ok := schedules.At(e.Department, day); ok && w.zones.Within(d, department, day) {
				keys = append(keys, schedules.Key{Employment: e.ID, Date: day})
			}
		}
	}
	return keys, nil
}

func (p *plans) publish(ctx context.Context, q *db.Queries, actor uuid.UUID, targets []schedules.Key, accept bool, c checker, now time.Time) error {
	type change struct {
		key           schedules.Key
		before, after *schedules.Day
	}
	var changes []change
	var blocking, warnings []schedules.Warning
	for person, keys := range byPerson(p, targets) {
		published, draft, err := p.layers(person)
		if err != nil {
			return err
		}
		next := schedules.Layer{}
		var changed []schedules.Key
		for _, k := range keys {
			d := draft[k]
			before, had := published[k]
			if had && before.Local().SameAs(d.Local()) {
				r := p.row(p.employments[k.Employment], k.Date)
				delete(r.draft, k.Date.Format(time.DateOnly))
				r.dirty = true
				continue
			}
			d.Changed = had
			next[k] = d
			changed = append(changed, k)
			after := d
			ch := change{key: k, after: &after}
			if had {
				b := before
				ch.before = &b
			}
			changes = append(changes, ch)
		}
		if len(changed) == 0 {
			continue
		}
		result := published.Over(next)
		blocking = append(blocking, mask(schedules.Collisions(changed, result, result.Intervals()), c)...)
		rest, err := schedules.Rest(changed, result, p.zone)
		if err != nil {
			return err
		}
		warnings = append(warnings, rest...)
		warnings = append(warnings, schedules.Outside(changed, p.employments)...)
		day, err := p.extras.DayWarnings(changed, result, p.employments, p.zone)
		if err != nil {
			return err
		}
		warnings = append(warnings, day...)
		warnings = append(warnings, p.extras.PeriodWarnings(changed, result)...)
		late, err := p.late(changed, now)
		if err != nil {
			return err
		}
		warnings = append(warnings, late...)
	}
	if len(blocking) > 0 {
		schedules.Sort(blocking)
		return &CollisionError{Warnings: dedupe(blocking)}
	}
	schedules.Sort(warnings)
	warnings = dedupe(warnings)
	if len(warnings) > 0 && !accept {
		return &WarningsError{Warnings: warnings}
	}
	for _, ch := range changes {
		k := ch.key
		e := p.employments[k.Employment]
		r := p.row(e, k.Date)
		date := k.Date.Format(time.DateOnly)
		r.published[date] = *ch.after
		delete(r.draft, date)
		r.dirty, r.bump = true, true
		kind := "publish"
		loc, err := p.zones.Of(e, k.Date)
		if err != nil {
			return err
		}
		if k.Date.Before(schedules.Date(now.In(loc))) {
			kind = "publish_past"
		}
		if err := audit(ctx, q, actor, now, kind, k, ch.before, ch.after, warningsOf(warnings, k)); err != nil {
			return err
		}
	}
	return nil
}

func warningsOf(ws []schedules.Warning, k schedules.Key) []schedules.Warning {
	out := []schedules.Warning{}
	for _, w := range ws {
		if w.Employment == k.Employment && w.Date.Equal(k.Date) {
			out = append(out, w)
		}
	}
	return out
}

func audit(ctx context.Context, q *db.Queries, actor uuid.UUID, at time.Time, kind string, k schedules.Key, before, after *schedules.Day, ws []schedules.Warning) error {
	var b []byte
	if before != nil {
		var err error
		if b, err = json.Marshal(before); err != nil {
			return err
		}
	}
	a, err := json.Marshal(after)
	if err != nil {
		return err
	}
	wj, err := json.Marshal(ws)
	if err != nil {
		return err
	}
	if err := q.InsertAudit(ctx, db.InsertAuditParams{
		ID: uuid.Must(uuid.NewV7()), EmploymentID: k.Employment, Date: k.Date, ActorPersonID: actor, At: at,
		Kind: kind, Before: b, After: a, Warnings: wj,
	}); err != nil {
		return fmt.Errorf("audit %s %s: %w", k.Employment, k.Date.Format(time.DateOnly), err)
	}
	return nil
}
