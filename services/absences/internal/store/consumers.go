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
	"github.com/Biniszer/clockwise/libs/go/infra/push"
	"github.com/Biniszer/clockwise/libs/go/infra/scope"
	"github.com/Biniszer/clockwise/services/absences/gen/db"
	commonv1 "github.com/Biniszer/clockwise/services/absences/gen/proto/clockwise/common/v1"
	orgv1 "github.com/Biniszer/clockwise/services/absences/gen/proto/clockwise/organization/v1"
	schv1 "github.com/Biniszer/clockwise/services/absences/gen/proto/clockwise/schedules/v1"
	wtv1 "github.com/Biniszer/clockwise/services/absences/gen/proto/clockwise/worktime/v1"
	"github.com/Biniszer/clockwise/services/absences/internal/absences"
)

type handler func(ctx context.Context, tx pgx.Tx, q *db.Queries, key string, payload []byte) error

func Handlers() map[string]events.Handler {
	return map[string]events.Handler{
		TopicPersons:        each(byID(person)),
		TopicIdentities:     each(byID(identities)),
		TopicDepartments:    each(byID(department)),
		TopicEmployments:    each(byID(employment)),
		TopicRoles:          each(byID(role)),
		TopicRoleAssignment: each(byID(roleAssignment)),
		TopicHolidays:       each(holidays),
		TopicPlans:          push.Notifying(each(plan), planPerson),
		TopicTimeBank:       push.Notifying(each(byID(timeBank)), timeBankPerson),
	}
}

func each(handle handler) events.Handler {
	return func(ctx context.Context, tx pgx.Tx, batch []events.Received) error {
		q := db.New(tx)
		for _, r := range batch {
			if err := handle(ctx, tx, q, string(r.Key), r.Payload); err != nil {
				return fmt.Errorf("%s %s: %w", r.Topic, r.Key, err)
			}
		}
		return nil
	}
}

func byID(handle func(ctx context.Context, tx pgx.Tx, q *db.Queries, id uuid.UUID, payload []byte) error) handler {
	return func(ctx context.Context, tx pgx.Tx, q *db.Queries, key string, payload []byte) error {
		id, err := uuid.Parse(key)
		if err != nil {
			return err
		}
		return handle(ctx, tx, q, id, payload)
	}
}

func date(d *commonv1.Date) time.Time {
	if d == nil {
		return time.Time{}
	}
	return time.Date(int(d.Year), time.Month(d.Month), int(d.Day), 0, 0, 0, 0, time.UTC)
}

func dropEmployments(ctx context.Context, tx pgx.Tx, q *db.Queries, employments []uuid.UUID) error {
	if len(employments) == 0 {
		return nil
	}
	ids, err := q.DeleteAbsencesOfEmployments(ctx, employments)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := events.Enqueue(ctx, tx, tombstone(id)); err != nil {
			return err
		}
	}
	if err := q.DeleteAuditOf(ctx, ids); err != nil {
		return err
	}
	return q.DeleteEntitlements(ctx, employments)
}

func person(ctx context.Context, tx pgx.Tx, q *db.Queries, id uuid.UUID, payload []byte) error {
	if payload != nil {
		var m orgv1.Person
		if err := proto.Unmarshal(payload, &m); err != nil {
			return err
		}
		return q.UpsertPerson(ctx, db.UpsertPersonParams{ID: id, FirstName: m.FirstName, LastName: m.LastName, Version: m.Version, EmployeeNumber: m.EmployeeNumber})
	}
	employments, err := q.DeleteEmploymentsOfPerson(ctx, id)
	if err != nil {
		return err
	}
	if err := dropEmployments(ctx, tx, q, employments); err != nil {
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
	return q.UpsertIdentities(ctx, db.UpsertIdentitiesParams{PersonID: id, Subjects: append([]string{}, m.Subjects...), Version: m.Version, Blocked: m.Blocked})
}

func department(ctx context.Context, _ pgx.Tx, q *db.Queries, id uuid.UUID, payload []byte) error {
	if payload == nil {
		return q.DeleteDepartment(ctx, id)
	}
	var m orgv1.Department
	if err := proto.Unmarshal(payload, &m); err != nil {
		return err
	}
	parents := []absences.Entry[*uuid.UUID]{}
	for _, p := range m.Parent {
		e := absences.Entry[*uuid.UUID]{From: date(p.From)}
		if p.ParentId != nil {
			v, err := uuid.Parse(*p.ParentId)
			if err != nil {
				return err
			}
			e.Value = &v
		}
		parents = append(parents, e)
	}
	tz := []absences.Entry[*string]{}
	for _, z := range m.TimeZone {
		tz = append(tz, absences.Entry[*string]{From: date(z.From), Value: z.TimeZone})
	}
	parent, err := json.Marshal(parents)
	if err != nil {
		return err
	}
	zone, err := json.Marshal(tz)
	if err != nil {
		return err
	}
	return q.UpsertDepartment(ctx, db.UpsertDepartmentParams{ID: id, Parent: parent, TimeZone: zone, Version: m.Version})
}

func employment(ctx context.Context, tx pgx.Tx, q *db.Queries, id uuid.UUID, payload []byte) error {
	if payload == nil {
		if err := dropEmployments(ctx, tx, q, []uuid.UUID{id}); err != nil {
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
	departments := []absences.Entry[uuid.UUID]{}
	for _, d := range m.Department {
		v, err := uuid.Parse(d.DepartmentId)
		if err != nil {
			return err
		}
		departments = append(departments, absences.Entry[uuid.UUID]{From: date(d.From), Value: v})
	}
	fte := []absences.Entry[absences.Fraction]{}
	for _, f := range m.Fte {
		fte = append(fte, absences.Entry[absences.Fraction]{From: date(f.From),
			Value: absences.Fraction{Numerator: int(f.GetFte().GetNumerator()), Denominator: int(f.GetFte().GetDenominator())}})
	}
	norm := []absences.Entry[int]{}
	for _, n := range m.FullTimeNorm {
		norm = append(norm, absences.Entry[int]{From: date(n.From), Value: int(n.DailyMinutes)})
	}
	raw := make([][]byte, 3)
	for i, v := range []any{departments, fte, norm} {
		if raw[i], err = json.Marshal(v); err != nil {
			return err
		}
	}
	var end *time.Time
	if m.EndDate != nil {
		e := date(m.EndDate)
		end = &e
	}
	return q.UpsertEmployment(ctx, db.UpsertEmploymentParams{ID: id, PersonID: person, StartDate: date(m.StartDate), EndDate: end,
		Department: raw[0], Fte: raw[1], Norm: raw[2], Version: m.Version})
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

func holidays(ctx context.Context, _ pgx.Tx, q *db.Queries, key string, payload []byte) error {
	var year int32
	if _, err := fmt.Sscanf(key, "%d", &year); err != nil {
		return fmt.Errorf("holidays key: %w", err)
	}
	if payload == nil {
		return q.DeleteHolidays(ctx, year)
	}
	var m orgv1.Holidays
	if err := proto.Unmarshal(payload, &m); err != nil {
		return err
	}
	dates := make([]time.Time, 0, len(m.Days))
	for _, d := range m.Days {
		dates = append(dates, date(d.Date))
	}
	return q.UpsertHolidays(ctx, db.UpsertHolidaysParams{Year: year, Dates: dates, Version: m.Version})
}

func plan(ctx context.Context, _ pgx.Tx, q *db.Queries, key string, payload []byte) error {
	e, m, ok := strings.Cut(key, ":")
	if !ok {
		return fmt.Errorf("plan key %q", key)
	}
	employment, err := uuid.Parse(e)
	if err != nil {
		return err
	}
	month, err := time.Parse("2006-01", m)
	if err != nil {
		return err
	}
	if payload == nil {
		return q.DeletePlan(ctx, db.DeletePlanParams{EmploymentID: employment, Month: month})
	}
	var p schv1.PlanMonth
	if err := proto.Unmarshal(payload, &p); err != nil {
		return err
	}
	person, err := uuid.Parse(p.PersonId)
	if err != nil {
		return err
	}
	minutes := map[string]int{}
	for _, d := range p.Days {
		total := 0
		for _, s := range d.Shifts {
			total += int(s.End.AsTime().Sub(s.Start.AsTime()) / time.Minute)
			if s.BreakMinutes != nil {
				total -= int(*s.BreakMinutes)
			}
		}
		minutes[date(d.Date).Format(time.DateOnly)] = total
	}
	raw, err := json.Marshal(minutes)
	if err != nil {
		return err
	}
	return q.UpsertPlan(ctx, db.UpsertPlanParams{EmploymentID: employment, Month: month, PersonID: person, Minutes: raw, Version: p.Version})
}

func planPerson(r events.Received) (uuid.UUID, bool) {
	if r.Payload == nil {
		return uuid.Nil, false
	}
	var m schv1.PlanMonth
	if err := proto.Unmarshal(r.Payload, &m); err != nil {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(m.PersonId)
	return id, err == nil
}

func timeBank(ctx context.Context, _ pgx.Tx, q *db.Queries, id uuid.UUID, payload []byte) error {
	if payload == nil {
		return q.DeleteTimeBank(ctx, id)
	}
	var m wtv1.TimeBank
	if err := proto.Unmarshal(payload, &m); err != nil {
		return err
	}
	person, err := uuid.Parse(m.PersonId)
	if err != nil {
		return err
	}
	return q.UpsertTimeBank(ctx, db.UpsertTimeBankParams{EmploymentID: id, PersonID: person, BalanceMinutes: m.BalanceMinutes,
		AsOf: date(m.AsOf), Version: m.Version})
}

func timeBankPerson(r events.Received) (uuid.UUID, bool) {
	if r.Payload == nil {
		return uuid.Nil, false
	}
	var m wtv1.TimeBank
	if err := proto.Unmarshal(r.Payload, &m); err != nil {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(m.PersonId)
	return id, err == nil
}
