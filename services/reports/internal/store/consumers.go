package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	"github.com/Biniszer/clockwise/libs/go/infra/events"
	"github.com/Biniszer/clockwise/libs/go/infra/scope"
	"github.com/Biniszer/clockwise/services/reports/gen/db"
	absv1 "github.com/Biniszer/clockwise/services/reports/gen/proto/clockwise/absences/v1"
	commonv1 "github.com/Biniszer/clockwise/services/reports/gen/proto/clockwise/common/v1"
	orgv1 "github.com/Biniszer/clockwise/services/reports/gen/proto/clockwise/organization/v1"
	worktimev1 "github.com/Biniszer/clockwise/services/reports/gen/proto/clockwise/worktime/v1"
)

type Entry[T any] struct {
	From  time.Time `json:"from"`
	Value T         `json:"value"`
}

type Fraction struct {
	Numerator   int `json:"numerator"`
	Denominator int `json:"denominator"`
}

type handler func(ctx context.Context, tx pgx.Tx, q *db.Queries, id uuid.UUID, payload []byte) error

func Handlers() map[string]events.Handler {
	return map[string]events.Handler{
		TopicPersons:        each(person),
		TopicIdentities:     each(identities),
		TopicDepartments:    each(department),
		TopicEmployments:    each(employment),
		TopicRoles:          each(role),
		TopicRoleAssignment: each(roleAssignment),
		TopicAbsences:       each(absence),
		TopicResults:        Outcomes(),
		TopicClosings:       closings,
	}
}

var CopyKeys = map[string]string{
	TopicPersons: `SELECT id::text FROM persons_copy
UNION SELECT person_id::text FROM identities_copy
UNION SELECT person_id::text FROM employments_copy`,
	TopicIdentities:     `SELECT person_id::text FROM identities_copy`,
	TopicDepartments:    `SELECT id::text FROM departments_copy`,
	TopicEmployments:    `SELECT id::text FROM employments_copy`,
	TopicRoles:          `SELECT id::text FROM roles_copy`,
	TopicRoleAssignment: `SELECT id::text FROM role_assignments_copy`,
	TopicAbsences:       `SELECT id::text FROM absences_copy`,
	TopicClosings:       `SELECT employment_id::text || ':' || to_char(period_from, 'YYYY-MM-DD') FROM closings_copy`,
}

func each(handle handler) events.Handler {
	return func(ctx context.Context, tx pgx.Tx, batch []events.Received) error {
		q := db.New(tx)
		for _, r := range batch {
			id, err := uuid.Parse(string(r.Key))
			if err != nil {
				return fmt.Errorf("%s %s: %w", r.Topic, r.Key, err)
			}
			if err := handle(ctx, tx, q, id, r.Payload); err != nil {
				return fmt.Errorf("%s %s: %w", r.Topic, r.Key, err)
			}
		}
		return nil
	}
}

func date(d *commonv1.Date) time.Time {
	if d == nil {
		return time.Time{}
	}
	return time.Date(int(d.Year), time.Month(d.Month), int(d.Day), 0, 0, 0, 0, time.UTC)
}

func person(ctx context.Context, _ pgx.Tx, q *db.Queries, id uuid.UUID, payload []byte) error {
	if payload != nil {
		var m orgv1.Person
		if err := proto.Unmarshal(payload, &m); err != nil {
			return err
		}
		return q.UpsertPerson(ctx, db.UpsertPersonParams{ID: id, FirstName: m.FirstName, LastName: m.LastName,
			EmployeeNumber: m.EmployeeNumber, Version: m.Version})
	}
	employments, err := q.DeleteEmploymentsOfPerson(ctx, id)
	if err != nil {
		return err
	}
	if err := q.DeleteAbsencesOfEmployments(ctx, employments); err != nil {
		return err
	}
	if err := q.DeletePerson(ctx, id); err != nil {
		return err
	}
	return q.DeleteIdentities(ctx, id)
}

func identities(ctx context.Context, _ pgx.Tx, q *db.Queries, id uuid.UUID, payload []byte) error {
	if payload == nil {
		return q.DeleteIdentities(ctx, id)
	}
	var m orgv1.Identities
	if err := proto.Unmarshal(payload, &m); err != nil {
		return err
	}
	return q.UpsertIdentities(ctx, db.UpsertIdentitiesParams{PersonID: id, Subjects: append([]string{}, m.Subjects...), Version: m.Version})
}

func department(ctx context.Context, _ pgx.Tx, q *db.Queries, id uuid.UUID, payload []byte) error {
	if payload == nil {
		return q.DeleteDepartment(ctx, id)
	}
	var m orgv1.Department
	if err := proto.Unmarshal(payload, &m); err != nil {
		return err
	}
	parents := []Entry[*uuid.UUID]{}
	for _, p := range m.Parent {
		e := Entry[*uuid.UUID]{From: date(p.From)}
		if p.ParentId != nil {
			v, err := uuid.Parse(*p.ParentId)
			if err != nil {
				return err
			}
			e.Value = &v
		}
		parents = append(parents, e)
	}
	parent, err := json.Marshal(parents)
	if err != nil {
		return err
	}
	return q.UpsertDepartment(ctx, db.UpsertDepartmentParams{ID: id, Name: m.Name, Parent: parent, Version: m.Version})
}

func employment(ctx context.Context, _ pgx.Tx, q *db.Queries, id uuid.UUID, payload []byte) error {
	if payload == nil {
		if err := q.DeleteAbsencesOfEmployments(ctx, []uuid.UUID{id}); err != nil {
			return err
		}
		return q.DeleteEmployment(ctx, id)
	}
	var m orgv1.Employment
	if err := proto.Unmarshal(payload, &m); err != nil {
		return err
	}
	person, err := uuid.Parse(m.PersonId)
	if err != nil {
		return err
	}
	departments := []Entry[uuid.UUID]{}
	for _, d := range m.Department {
		v, err := uuid.Parse(d.DepartmentId)
		if err != nil {
			return err
		}
		departments = append(departments, Entry[uuid.UUID]{From: date(d.From), Value: v})
	}
	fte := []Entry[Fraction]{}
	for _, f := range m.Fte {
		fte = append(fte, Entry[Fraction]{From: date(f.From),
			Value: Fraction{Numerator: int(f.GetFte().GetNumerator()), Denominator: int(f.GetFte().GetDenominator())}})
	}
	department, err := json.Marshal(departments)
	if err != nil {
		return err
	}
	fraction, err := json.Marshal(fte)
	if err != nil {
		return err
	}
	var end *time.Time
	if m.EndDate != nil {
		e := date(m.EndDate)
		end = &e
	}
	return q.UpsertEmployment(ctx, db.UpsertEmploymentParams{ID: id, PersonID: person, StartDate: date(m.StartDate), EndDate: end,
		Department: department, Fte: fraction, Version: m.Version})
}

func role(ctx context.Context, _ pgx.Tx, q *db.Queries, id uuid.UUID, payload []byte) error {
	if payload == nil {
		return q.DeleteRole(ctx, id)
	}
	var m orgv1.Role
	if err := proto.Unmarshal(payload, &m); err != nil {
		return err
	}
	return q.UpsertRole(ctx, db.UpsertRoleParams{ID: id, Permissions: append([]string{}, m.Permissions...), Version: m.Version})
}

func scopeOf(s *orgv1.Scope) (scope.Scope, error) {
	switch k := s.GetKind().(type) {
	case *orgv1.Scope_Self:
		return scope.Scope{Kind: scope.Self}, nil
	case *orgv1.Scope_Organization:
		return scope.Scope{Kind: scope.Organization}, nil
	case *orgv1.Scope_Departments:
		out := scope.Scope{Kind: scope.OfDepartments}
		for _, d := range k.Departments.GetEntries() {
			id, err := uuid.Parse(d.DepartmentId)
			if err != nil {
				return scope.Scope{}, err
			}
			out.Departments = append(out.Departments, scope.DepartmentScope{Department: id, IncludeSubtree: d.IncludeSubtree})
		}
		return out, nil
	default:
		return scope.Scope{}, fmt.Errorf("unknown scope %T", k)
	}
}

func roleAssignment(ctx context.Context, _ pgx.Tx, q *db.Queries, id uuid.UUID, payload []byte) error {
	if payload == nil {
		return q.DeleteRoleAssignment(ctx, id)
	}
	var m orgv1.RoleAssignment
	if err := proto.Unmarshal(payload, &m); err != nil {
		return err
	}
	employment, err := uuid.Parse(m.EmploymentId)
	if err != nil {
		return err
	}
	var person *uuid.UUID
	if m.PersonId != nil {
		holder, err := uuid.Parse(*m.PersonId)
		if err != nil {
			return err
		}
		person = &holder
	}
	roleID, err := uuid.Parse(m.RoleId)
	if err != nil {
		return err
	}
	sc, err := scopeOf(m.Scope)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(sc)
	if err != nil {
		return err
	}
	return q.UpsertRoleAssignment(ctx, db.UpsertRoleAssignmentParams{ID: id, EmploymentID: employment, PersonID: person, RoleID: roleID, Scope: raw, Version: m.Version})
}

func absence(ctx context.Context, _ pgx.Tx, q *db.Queries, id uuid.UUID, payload []byte) error {
	if payload == nil {
		return q.DropAbsence(ctx, id)
	}
	var m absv1.Absence
	if err := proto.Unmarshal(payload, &m); err != nil {
		return err
	}
	if m.State != absv1.AbsenceState_ABSENCE_STATE_APPROVED {
		return q.DeleteAbsence(ctx, db.DeleteAbsenceParams{ID: id, Version: m.Version})
	}
	employment, err := uuid.Parse(m.EmploymentId)
	if err != nil {
		return err
	}
	var from, to time.Time
	switch s := m.Span.(type) {
	case *absv1.Absence_Days:
		from, to = date(s.Days.From), date(s.Days.To)
	case *absv1.Absence_Hours:
		day := s.Hours.Start.AsTime().UTC().Truncate(24 * time.Hour)
		from, to = day, day
	default:
		return fmt.Errorf("absence without span")
	}
	behaviour := strings.ToLower(strings.TrimPrefix(m.Behaviour.String(), "ABSENCE_BEHAVIOUR_"))
	return q.UpsertAbsence(ctx, db.UpsertAbsenceParams{ID: id, EmploymentID: employment, Behaviour: behaviour,
		FromDate: from, ToDate: to, Version: m.Version})
}

func closings(ctx context.Context, tx pgx.Tx, batch []events.Received) error {
	q := db.New(tx)
	for _, r := range batch {
		e, day, ok := strings.Cut(string(r.Key), ":")
		if !ok {
			return fmt.Errorf("closing key %q", r.Key)
		}
		employment, err := uuid.Parse(e)
		if err != nil {
			return fmt.Errorf("closing key %q: %w", r.Key, err)
		}
		from, err := time.Parse(time.DateOnly, day)
		if err != nil {
			return fmt.Errorf("closing key %q: %w", r.Key, err)
		}
		if r.Payload == nil {
			if err := q.DeleteClosing(ctx, db.DeleteClosingParams{EmploymentID: employment, PeriodFrom: from}); err != nil {
				return err
			}
			continue
		}
		var m worktimev1.Closing
		if err := proto.Unmarshal(r.Payload, &m); err != nil {
			return err
		}
		person, err := uuid.Parse(m.PersonId)
		if err != nil {
			return err
		}
		measures, err := json.Marshal(m.Measures)
		if err != nil {
			return err
		}
		var closedAt *time.Time
		if m.ClosedAt != nil {
			t := m.ClosedAt.AsTime()
			closedAt = &t
		}
		if err := q.UpsertClosing(ctx, db.UpsertClosingParams{EmploymentID: employment, PeriodFrom: from, PeriodTo: date(m.PeriodTo),
			PersonID: person, State: strings.ToLower(strings.TrimPrefix(m.State.String(), "CLOSING_STATE_")), Measures: measures,
			BankBalance: m.BankBalanceMinutes, BankPayout: m.BankPayoutMinutes, ClosedAt: closedAt, Version: m.Version}); err != nil {
			return err
		}
	}
	return nil
}
