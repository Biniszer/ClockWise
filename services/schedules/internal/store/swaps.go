package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Biniszer/clockwise/libs/go/infra/push"
	"github.com/Biniszer/clockwise/services/schedules/gen/db"
	"github.com/Biniszer/clockwise/services/schedules/internal/schedules"
)

var (
	ErrUnknownSwap    = errors.New("unknown swap")
	ErrStale          = errors.New("swap stale")
	ErrInvalidState   = errors.New("invalid state")
	ErrReasonRequired = errors.New("reason required")
)

type SwapBlockedError struct{ Code string }

func (e *SwapBlockedError) Error() string { return "swap blocked: " + e.Code }

type Swap struct {
	Row   db.Swap
	Stale bool
}

type swapPlan struct {
	p       *plans
	result  schedules.Layer
	changed []schedules.Key
	days    map[schedules.Key]schedules.Day
}

func (p *plans) published(e schedules.Employment, d time.Time) (schedules.Day, bool) {
	day, ok := p.row(e, d).published[d.Format(time.DateOnly)]
	return day, ok
}

func versionKey(e uuid.UUID, d time.Time) string { return e.String() + ":" + d.Format("2006-01") }

func (p *plans) versions(sw db.Swap) map[string]int64 {
	out := map[string]int64{}
	for _, k := range swapKeys(sw) {
		out[versionKey(k.Employment, k.Date)] = p.row(p.employments[k.Employment], k.Date).version
	}
	return out
}

func swapKeys(sw db.Swap) []schedules.Key {
	keys := []schedules.Key{{Employment: sw.RequesterEmployment, Date: sw.RequesterDate}, {Employment: sw.PartnerEmployment, Date: sw.RequesterDate}}
	if sw.PartnerDate != nil {
		keys = append(keys, schedules.Key{Employment: sw.RequesterEmployment, Date: *sw.PartnerDate}, schedules.Key{Employment: sw.PartnerEmployment, Date: *sw.PartnerDate})
	}
	return keys
}

func (s *Store) planSwap(p *plans, sw db.Swap) (swapPlan, error) {
	a, b := p.employments[sw.RequesterEmployment], p.employments[sw.PartnerEmployment]
	x := sw.RequesterDate
	future := func(e schedules.Employment, d time.Time) (schedules.Day, error) {
		loc, err := p.zones.Of(e, d)
		if err != nil {
			return schedules.Day{}, err
		}
		day, ok := p.published(e, d)
		if !ok || len(day.Shifts) == 0 || !d.After(schedules.Date(s.now().In(loc))) {
			return schedules.Day{}, &SwapBlockedError{Code: "not_future_published"}
		}
		return day, nil
	}
	sameDepartment := func(d time.Time) error {
		da, okA := schedules.At(a.Department, d)
		db, okB := schedules.At(b.Department, d)
		if !okA || !okB || da != db || !a.ActiveOn(d) || !b.ActiveOn(d) {
			return &SwapBlockedError{Code: "not_same_department"}
		}
		return nil
	}
	free := func(e schedules.Employment, d time.Time) error {
		if day, ok := p.published(e, d); ok && len(day.Shifts) > 0 {
			return &SwapBlockedError{Code: "collision"}
		}
		return nil
	}
	off := schedules.Day{DayType: schedules.DayOff, Shifts: []schedules.Shift{}, Changed: true}
	dayA, err := future(a, x)
	if err != nil {
		return swapPlan{}, err
	}
	if err := sameDepartment(x); err != nil {
		return swapPlan{}, err
	}
	days := map[schedules.Key]schedules.Day{}
	if sw.PartnerDate == nil {
		if err := free(b, x); err != nil {
			return swapPlan{}, err
		}
		days[schedules.Key{Employment: a.ID, Date: x}] = off
		dayA.Changed = true
		days[schedules.Key{Employment: b.ID, Date: x}] = dayA
	} else {
		y := *sw.PartnerDate
		dayB, err := future(b, y)
		if err != nil {
			return swapPlan{}, err
		}
		if err := sameDepartment(y); err != nil {
			return swapPlan{}, err
		}
		if !x.Equal(y) {
			if err := free(b, x); err != nil {
				return swapPlan{}, err
			}
			if err := free(a, y); err != nil {
				return swapPlan{}, err
			}
			days[schedules.Key{Employment: a.ID, Date: x}] = off
			days[schedules.Key{Employment: b.ID, Date: y}] = off
		}
		dayA.Changed, dayB.Changed = true, true
		days[schedules.Key{Employment: b.ID, Date: x}] = dayA
		days[schedules.Key{Employment: a.ID, Date: y}] = dayB
	}
	result := schedules.Layer{}
	for _, person := range []uuid.UUID{a.Person, b.Person} {
		published, _, err := p.layers(person)
		if err != nil {
			return swapPlan{}, err
		}
		for k, d := range published {
			result[k] = d
		}
	}
	var changed []schedules.Key
	for k, d := range days {
		result[k] = d
		changed = append(changed, k)
	}
	if len(schedules.Collisions(changed, result, result.Intervals())) > 0 {
		return swapPlan{}, &SwapBlockedError{Code: "collision"}
	}
	return swapPlan{p: p, result: result, changed: changed, days: days}, nil
}

func (sp swapPlan) warnings() ([]schedules.Warning, error) {
	ws, err := schedules.Rest(sp.changed, sp.result, sp.p.zone)
	if err != nil {
		return nil, err
	}
	day, err := sp.p.extras.DayWarnings(sp.changed, sp.result, sp.p.employments, sp.p.zone)
	if err != nil {
		return nil, err
	}
	ws = append(ws, day...)
	schedules.Sort(ws)
	return dedupe(ws), nil
}

func (s *Store) loadSwap(ctx context.Context, q *db.Queries, tx pgx.Tx, sw db.Swap) (*plans, world, error) {
	persons := []uuid.UUID{sw.RequesterPerson, sw.PartnerPerson}
	if tx != nil {
		if err := lockPersons(ctx, tx, persons); err != nil {
			return nil, world{}, err
		}
	}
	w, err := loadWorld(ctx, q)
	if err != nil {
		return nil, world{}, err
	}
	from, to := sw.RequesterDate, sw.RequesterDate
	if sw.PartnerDate != nil {
		from, to = span([]schedules.Key{{Date: from}, {Date: *sw.PartnerDate}})
	}
	p, err := loadPlans(ctx, q, w, persons, from, to)
	return p, w, err
}

func stale(p *plans, sw db.Swap) (bool, error) {
	var saved map[string]int64
	if err := json.Unmarshal(sw.PlansVersion, &saved); err != nil {
		return false, err
	}
	for k, v := range p.versions(sw) {
		if saved[k] != v {
			return true, nil
		}
	}
	return false, nil
}

type SwapInput struct {
	Kind               string
	Requester, Partner uuid.UUID
	RequesterDate      time.Time
	PartnerDate        *time.Time
}

func (s *Store) RequestSwap(ctx context.Context, actor uuid.UUID, in SwapInput) (Swap, []schedules.Warning, error) {
	var out Swap
	var ws []schedules.Warning
	err := s.inTx(ctx, func(tx pgx.Tx, q *db.Queries) error {
		rows, err := q.EmploymentsByIDs(ctx, []uuid.UUID{in.Requester, in.Partner})
		if err != nil {
			return err
		}
		emps, err := employmentsOf(rows)
		if err != nil {
			return err
		}
		a, okA := emps[in.Requester]
		b, okB := emps[in.Partner]
		if !okA || !okB {
			return ErrUnknownEmployment
		}
		if a.Person != actor {
			return ErrForbidden
		}
		if b.Person == actor || (in.Kind == "swap") != (in.PartnerDate != nil) {
			return &SwapBlockedError{Code: "invalid_swap"}
		}
		sw := db.Swap{ID: uuid.Must(uuid.NewV7()), Kind: in.Kind, RequesterEmployment: a.ID, RequesterPerson: a.Person,
			RequesterDate: schedules.Date(in.RequesterDate), PartnerEmployment: b.ID, PartnerPerson: b.Person, CreatedAt: s.now()}
		if in.PartnerDate != nil {
			d := schedules.Date(*in.PartnerDate)
			sw.PartnerDate = &d
		}
		p, _, err := s.loadSwap(ctx, q, tx, sw)
		if err != nil {
			return err
		}
		sp, err := s.planSwap(p, sw)
		if err != nil {
			return err
		}
		if ws, err = sp.warnings(); err != nil {
			return err
		}
		if sw.PlansVersion, err = json.Marshal(p.versions(sw)); err != nil {
			return err
		}
		out = Swap{Row: sw}
		out.Row.State = "requested"
		if err := q.InsertSwap(ctx, db.InsertSwapParams{ID: sw.ID, Kind: sw.Kind, RequesterEmployment: sw.RequesterEmployment,
			RequesterPerson: sw.RequesterPerson, RequesterDate: sw.RequesterDate, PartnerEmployment: sw.PartnerEmployment,
			PartnerPerson: sw.PartnerPerson, PartnerDate: sw.PartnerDate, PlansVersion: sw.PlansVersion, CreatedAt: sw.CreatedAt}); err != nil {
			return err
		}
		return push.Notify(ctx, tx, []uuid.UUID{sw.RequesterPerson, sw.PartnerPerson})
	})
	return out, ws, err
}

func (s *Store) swapStep(ctx context.Context, id uuid.UUID, step func(tx pgx.Tx, q *db.Queries, sw *db.Swap, p *plans, w world) ([]schedules.Warning, error)) (Swap, []schedules.Warning, error) {
	var out Swap
	var ws []schedules.Warning
	err := s.inTx(ctx, func(tx pgx.Tx, q *db.Queries) error {
		sw, err := q.GetSwapForUpdate(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: %s", ErrUnknownSwap, id)
		}
		if err != nil {
			return err
		}
		p, w, err := s.loadSwap(ctx, q, tx, sw)
		if err != nil {
			return err
		}
		if ws, err = step(tx, q, &sw, p, w); err != nil {
			return err
		}
		if err := q.UpdateSwap(ctx, db.UpdateSwapParams{ID: sw.ID, State: sw.State, Reason: sw.Reason, DecidedAt: sw.DecidedAt, DecidedBy: sw.DecidedBy}); err != nil {
			return err
		}
		out = Swap{Row: sw}
		return push.Notify(ctx, tx, []uuid.UUID{sw.RequesterPerson, sw.PartnerPerson})
	})
	return out, ws, err
}

func (s *Store) AnswerSwap(ctx context.Context, actor, id uuid.UUID, accept bool) (Swap, []schedules.Warning, error) {
	return s.swapStep(ctx, id, func(_ pgx.Tx, _ *db.Queries, sw *db.Swap, p *plans, _ world) ([]schedules.Warning, error) {
		if sw.PartnerPerson != actor {
			return nil, ErrForbidden
		}
		if sw.State != "requested" {
			return nil, ErrInvalidState
		}
		if old, err := stale(p, *sw); err != nil || old {
			return nil, errors.Join(err, ErrStale)
		}
		if !accept {
			sw.State = "rejected_by_partner"
			return nil, nil
		}
		sp, err := s.planSwap(p, *sw)
		if err != nil {
			return nil, err
		}
		sw.State = "accepted"
		return sp.warnings()
	})
}

func (s *Store) DecideSwap(ctx context.Context, actor, id uuid.UUID, approve bool, reason *string) (Swap, []schedules.Warning, error) {
	if !approve && (reason == nil || *reason == "") {
		return Swap{}, nil, ErrReasonRequired
	}
	return s.swapStep(ctx, id, func(tx pgx.Tx, q *db.Queries, sw *db.Swap, p *plans, w world) ([]schedules.Warning, error) {
		if sw.RequesterPerson == actor || sw.PartnerPerson == actor {
			return nil, ErrForbidden
		}
		a, err := s.access(ctx, q, w, actor)
		if err != nil {
			return nil, err
		}
		c := a.checker(p.employments)
		for _, k := range swapKeys(*sw) {
			if !c.covers(PermissionPublish, k.Employment, within(p.employments[k.Employment], k.Date)) {
				return nil, ErrForbidden
			}
		}
		if sw.State != "accepted" {
			return nil, ErrInvalidState
		}
		now := s.now()
		sw.DecidedAt, sw.DecidedBy = &now, &actor
		if !approve {
			sw.State, sw.Reason = "rejected", reason
			return nil, nil
		}
		if old, err := stale(p, *sw); err != nil || old {
			return nil, errors.Join(err, ErrStale)
		}
		sp, err := s.planSwap(p, *sw)
		if err != nil {
			return nil, err
		}
		ws, err := sp.warnings()
		if err != nil {
			return nil, err
		}
		for k, d := range sp.days {
			r := p.row(p.employments[k.Employment], k.Date)
			date := k.Date.Format(time.DateOnly)
			before, had := r.published[date]
			r.published[date] = d
			delete(r.draft, date)
			r.dirty, r.bump = true, true
			var b *schedules.Day
			if had {
				b = &before
			}
			after := d
			if err := audit(ctx, q, actor, now, "swap", k, b, &after, warningsOf(ws, k)); err != nil {
				return nil, err
			}
		}
		if _, err := p.save(ctx, tx, q); err != nil {
			return nil, err
		}
		sw.State = "approved"
		return ws, nil
	})
}

func (s *Store) WithdrawSwap(ctx context.Context, actor, id uuid.UUID) (Swap, error) {
	sw, _, err := s.swapStep(ctx, id, func(_ pgx.Tx, _ *db.Queries, sw *db.Swap, _ *plans, _ world) ([]schedules.Warning, error) {
		if sw.RequesterPerson != actor && sw.PartnerPerson != actor {
			return nil, ErrForbidden
		}
		if sw.State != "requested" && sw.State != "accepted" {
			return nil, ErrInvalidState
		}
		sw.State = "withdrawn"
		return nil, nil
	})
	return sw, err
}

type PendingSwap struct {
	Swap
	Warnings []schedules.Warning
}

func (s *Store) PendingSwaps(ctx context.Context, actor uuid.UUID) ([]PendingSwap, error) {
	var out []PendingSwap
	err := s.readTx(ctx, func(q *db.Queries) error {
		rows, err := q.OpenSwaps(ctx)
		if err != nil {
			return err
		}
		w, err := loadWorld(ctx, q)
		if err != nil {
			return err
		}
		a, err := s.access(ctx, q, w, actor)
		if err != nil {
			return err
		}
		for _, sw := range rows {
			partner := sw.State == "requested" && sw.PartnerPerson == actor
			party := sw.RequesterPerson == actor || sw.PartnerPerson == actor
			if !partner && (sw.State != "accepted" || party) {
				continue
			}
			p, _, err := s.loadSwap(ctx, q, nil, sw)
			if err != nil {
				return err
			}
			if !partner {
				c := a.checker(p.employments)
				covered := true
				for _, k := range swapKeys(sw) {
					covered = covered && c.covers(PermissionPublish, k.Employment, within(p.employments[k.Employment], k.Date))
				}
				if !covered {
					continue
				}
			}
			old, err := stale(p, sw)
			if err != nil {
				return err
			}
			item := PendingSwap{Swap: Swap{Row: sw, Stale: old}}
			if !old {
				if sp, err := s.planSwap(p, sw); err == nil {
					if item.Warnings, err = sp.warnings(); err != nil {
						return err
					}
				}
			}
			out = append(out, item)
		}
		return nil
	})
	return out, err
}

func (s *Store) swapsOf(ctx context.Context, q *db.Queries, person uuid.UUID) ([]Swap, error) {
	rows, err := q.SwapsOfPerson(ctx, person)
	if err != nil {
		return nil, err
	}
	out := make([]Swap, 0, len(rows))
	for _, sw := range rows {
		item := Swap{Row: sw}
		if sw.State == "requested" || sw.State == "accepted" {
			p, _, err := s.loadSwap(ctx, q, nil, sw)
			if err != nil {
				return nil, err
			}
			if item.Stale, err = stale(p, sw); err != nil {
				return nil, err
			}
		}
		out = append(out, item)
	}
	return out, nil
}

type Candidate struct {
	Employment, Person  uuid.UUID
	FirstName, LastName string
}

func (s *Store) SwapCandidates(ctx context.Context, actor, employment uuid.UUID, day time.Time) ([]Candidate, error) {
	day = schedules.Date(day)
	var out []Candidate
	err := s.readTx(ctx, func(q *db.Queries) error {
		row, err := q.EmploymentsByIDs(ctx, []uuid.UUID{employment})
		if err != nil {
			return err
		}
		if len(row) == 0 {
			return ErrUnknownEmployment
		}
		a, err := employmentOf(row[0])
		if err != nil {
			return err
		}
		if a.Person != actor {
			return ErrForbidden
		}
		department, ok := schedules.At(a.Department, day)
		if !ok {
			return ErrUnknownDepartment
		}
		w, err := loadWorld(ctx, q)
		if err != nil {
			return err
		}
		mine, err := loadPlans(ctx, q, w, []uuid.UUID{actor}, day, day)
		if err != nil {
			return err
		}
		dayA, ok := mine.published(a, day)
		if !ok || len(dayA.Shifts) == 0 {
			return &SwapBlockedError{Code: "not_future_published"}
		}
		rows, err := q.EmploymentsInDepartments(ctx, db.EmploymentsInDepartmentsParams{Since: day, Until: day, Departments: []uuid.UUID{department}})
		if err != nil {
			return err
		}
		byPerson := map[uuid.UUID]uuid.UUID{}
		for _, r := range rows {
			e, err := employmentOf(r)
			if err != nil {
				return err
			}
			if d, ok := schedules.At(e.Department, day); ok && d == department && e.Person != actor && e.ActiveOn(day) {
				byPerson[e.Person] = e.ID
			}
		}
		persons := slices.Collect(func(yield func(uuid.UUID) bool) {
			for p := range byPerson {
				if !yield(p) {
					return
				}
			}
		})
		if len(persons) == 0 {
			return nil
		}
		p, err := loadPlans(ctx, q, w, persons, day, day)
		if err != nil {
			return err
		}
		names, err := q.PersonsByIDs(ctx, persons)
		if err != nil {
			return err
		}
		mineKey := schedules.Key{Employment: a.ID, Date: day}
		for _, n := range names {
			published, _, err := p.layers(n.ID)
			if err != nil {
				return err
			}
			if len(schedules.Collisions([]schedules.Key{mineKey}, schedules.Layer{mineKey: dayA}, published.Intervals())) > 0 {
				continue
			}
			out = append(out, Candidate{Employment: byPerson[n.ID], Person: n.ID, FirstName: n.FirstName, LastName: n.LastName})
		}
		slices.SortFunc(out, func(x, y Candidate) int {
			if x.LastName != y.LastName {
				if x.LastName < y.LastName {
					return -1
				}
				return 1
			}
			return slices.Compare(x.Person[:], y.Person[:])
		})
		return nil
	})
	return out, err
}
