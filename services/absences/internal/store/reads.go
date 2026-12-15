package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Biniszer/clockwise/libs/go/infra/events"
	"github.com/Biniszer/clockwise/services/absences/gen/db"
	"github.com/Biniszer/clockwise/services/absences/internal/absences"
)

type LimitBalance struct {
	Type        uuid.UUID
	Unit        absences.Unit
	Used, Limit int
}

type Balance struct {
	Employment uuid.UUID
	Pool       *absences.PoolBalance
	Limits     []LimitBalance
	TimeBank   absences.BankBalance
}

func (s *Store) PersonAbsences(ctx context.Context, actor, person uuid.UUID, year int) ([]View, []Balance, error) {
	var views []View
	var balances []Balance
	err := s.inTx(ctx, func(_ pgx.Tx, q *db.Queries) error {
		w, err := loadWorld(ctx, q)
		if err != nil {
			return err
		}
		rows, err := q.EmploymentsOfPerson(ctx, person)
		if err != nil {
			return err
		}
		a, err := s.access(ctx, q, w, actor)
		if err != nil {
			return err
		}
		allowed := actor == person
		first, last := time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(year, 12, 31, 0, 0, 0, 0, time.UTC)
		for _, r := range rows {
			e, err := employmentOf(r)
			if err != nil {
				return err
			}
			allowed = allowed || a.covers(PermissionApprove, e, last) || a.covers(PermissionEnter, e, last)
			c, _, err := s.evaluation(ctx, q, w, e, first, last)
			if err != nil {
				return err
			}
			b := Balance{Employment: e.ID}
			pool, err := absences.Balance(c, year)
			if err != nil {
				return err
			}
			b.Pool = &pool
			if b.TimeBank, err = absences.TimeBank(c); err != nil {
				return err
			}
			for _, t := range sortedTypes(c.Types) {
				if t.Limit != absences.Annual {
					continue
				}
				unit, used, limit, err := absences.AnnualUsed(c, t, year)
				if err != nil {
					return err
				}
				b.Limits = append(b.Limits, LimitBalance{Type: t.ID, Unit: unit, Used: used, Limit: limit})
			}
			balances = append(balances, b)
			for _, o := range c.Others {
				if o.From.After(last) || o.To.Before(first) {
					continue
				}
				u, err := c.Calendar.Usage(e, o)
				if err != nil {
					return err
				}
				views = append(views, View{Behaviour: c.Types[o.Type].Behaviour, Minutes: u.Total(), Days: u.Days()})
				views[len(views)-1].Row.ID = o.ID
			}
		}
		if !allowed {
			return ErrForbidden
		}
		full, err := q.AbsencesOfPerson(ctx, db.AbsencesOfPersonParams{PersonID: person, Since: first, Until: last})
		if err != nil {
			return err
		}
		byID := map[uuid.UUID]db.Absence{}
		for _, r := range full {
			byID[r.ID] = r
		}
		for i := range views {
			views[i].Row = byID[views[i].Row.ID]
		}
		slices.SortFunc(views, func(x, y View) int {
			if c := x.Row.FromDate.Compare(y.Row.FromDate); c != 0 {
				return c
			}
			return strings.Compare(x.Row.ID.String(), y.Row.ID.String())
		})
		return nil
	})
	return views, balances, err
}

func sortedTypes(types map[uuid.UUID]absences.Type) []absences.Type {
	out := make([]absences.Type, 0, len(types))
	for _, t := range types {
		out = append(out, t)
	}
	slices.SortFunc(out, func(a, b absences.Type) int { return strings.Compare(a.Name, b.Name) })
	return out
}

type PendingItem struct {
	View
	Cancellation        bool
	FirstName, LastName string
	Warnings            []absences.Warning
}

func (s *Store) Pending(ctx context.Context, actor uuid.UUID) ([]PendingItem, error) {
	var out []PendingItem
	err := s.inTx(ctx, func(_ pgx.Tx, q *db.Queries) error {
		w, err := loadWorld(ctx, q)
		if err != nil {
			return err
		}
		a, err := s.access(ctx, q, w, actor)
		if err != nil {
			return err
		}
		if !a.anywhere(PermissionApprove) {
			return ErrForbidden
		}
		rows, err := q.PendingAbsences(ctx)
		if err != nil {
			return err
		}
		var persons []uuid.UUID
		for _, r := range rows {
			if r.PersonID == actor {
				continue
			}
			e, _, err := s.employment(ctx, q, r.EmploymentID)
			if err != nil {
				return err
			}
			if !a.covers(PermissionApprove, e, r.FromDate) {
				continue
			}
			c, _, err := s.evaluation(ctx, q, w, e, r.FromDate, r.ToDate)
			if err != nil {
				return err
			}
			item := PendingItem{View: View{Row: r, Behaviour: c.Types[r.TypeID].Behaviour}, Cancellation: r.State != string(absences.Submitted)}
			res, err := absences.Evaluate(c, absenceOf(r))
			if err != nil {
				return err
			}
			item.Minutes, item.Days = res.Usage.Total(), res.Usage.Days()
			if !item.Cancellation {
				item.Warnings = res.Warnings
			}
			out = append(out, item)
			persons = append(persons, r.PersonID)
		}
		names, err := q.PersonsByIDs(ctx, persons)
		if err != nil {
			return err
		}
		for i := range out {
			for _, n := range names {
				if n.ID == out[i].Row.PersonID {
					out[i].FirstName, out[i].LastName = n.FirstName, n.LastName
				}
			}
		}
		return nil
	})
	return out, err
}

func Sources() []events.Source {
	return []events.Source{{Topic: TopicAbsences, Tables: []string{"absences"}, Page: absencesPage}}
}

func absencesPage(ctx context.Context, tx pgx.Tx, since time.Time, after string, limit int) ([]events.Event, string, error) {
	at, k, err := events.ParseCursor(since, after)
	if err != nil {
		return nil, "", err
	}
	from := uuid.Nil
	if k != "" {
		if from, err = uuid.Parse(k); err != nil {
			return nil, "", fmt.Errorf("cursor %q: %w", after, err)
		}
	}
	q := db.New(tx)
	rows, err := q.AbsencesAfter(ctx, db.AbsencesAfterParams{AfterChangedAt: at, AfterID: from, MaxRows: int32(limit)}) //nolint:gosec
	if err != nil {
		return nil, "", err
	}
	w, err := loadWorld(ctx, q)
	if err != nil {
		return nil, "", err
	}
	types, err := allTypes(ctx, q)
	if err != nil {
		return nil, "", err
	}
	page := make([]events.Event, 0, len(rows))
	last := ""
	for _, r := range rows {
		er, err := q.GetEmployment(ctx, r.EmploymentID)
		if err != nil {
			return nil, "", fmt.Errorf("employment of absence %s: %w", r.ID, err)
		}
		e, err := employmentOf(er)
		if err != nil {
			return nil, "", err
		}
		ev, err := absenceEvent(w, e, types[r.TypeID], r)
		if err != nil {
			return nil, "", err
		}
		page = append(page, ev)
		last = events.Cursor(r.ChangedAt, r.ID.String())
	}
	return page, last, nil
}

var CopyKeys = map[string]string{
	TopicPersons: `SELECT id::text FROM persons_copy
UNION SELECT person_id::text FROM identities_copy
UNION SELECT person_id::text FROM employments_copy
UNION SELECT DISTINCT person_id::text FROM absences`,
	TopicIdentities:  `SELECT person_id::text FROM identities_copy`,
	TopicDepartments: `SELECT id::text FROM departments_copy`,
	TopicEmployments: `SELECT id::text FROM employments_copy
UNION SELECT DISTINCT employment_id::text FROM absences`,
	TopicRoles:          `SELECT id::text FROM roles_copy`,
	TopicRoleAssignment: `SELECT id::text FROM role_assignments_copy`,
	TopicHolidays:       `SELECT year::text FROM holidays_copy`,
	TopicPlans:          `SELECT employment_id::text || ':' || to_char(month, 'YYYY-MM') FROM plans_copy`,
	TopicTimeBank:       `SELECT employment_id::text FROM time_bank_copy`,
}

func (s *Store) Watch(ctx context.Context, actor uuid.UUID, persons []uuid.UUID) error {
	others := slices.DeleteFunc(slices.Clone(persons), func(p uuid.UUID) bool { return p == actor })
	if len(others) == 0 {
		return nil
	}
	return s.inTx(ctx, func(_ pgx.Tx, q *db.Queries) error {
		w, err := loadWorld(ctx, q)
		if err != nil {
			return err
		}
		rows, err := q.EmploymentsOfPersons(ctx, others)
		if err != nil {
			return fmt.Errorf("load employments: %w", err)
		}
		a, err := s.access(ctx, q, w, actor)
		if err != nil {
			return err
		}
		allowed := map[uuid.UUID]bool{}
		for _, r := range rows {
			e, err := employmentOf(r)
			if err != nil {
				return err
			}
			allowed[e.Person] = allowed[e.Person] || a.covers(PermissionApprove, e, a.today) || a.covers(PermissionEnter, e, a.today)
		}
		for _, p := range others {
			if !allowed[p] {
				return ErrForbidden
			}
		}
		return nil
	})
}
