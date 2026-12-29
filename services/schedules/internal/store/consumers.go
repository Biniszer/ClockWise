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
	"github.com/Biniszer/clockwise/services/schedules/gen/db"
	absv1 "github.com/Biniszer/clockwise/services/schedules/gen/proto/clockwise/absences/v1"
	commonv1 "github.com/Biniszer/clockwise/services/schedules/gen/proto/clockwise/common/v1"
	orgv1 "github.com/Biniszer/clockwise/services/schedules/gen/proto/clockwise/organization/v1"
	wtv1 "github.com/Biniszer/clockwise/services/schedules/gen/proto/clockwise/worktime/v1"
	"github.com/Biniszer/clockwise/services/schedules/internal/schedules"
)

func Handlers() map[string]events.Handler {
	return map[string]events.Handler{
		TopicPersons:        each(person),
		TopicIdentities:     each(identities),
		TopicDepartments:    each(department),
		TopicEmployments:    each(employment),
		TopicRoles:          each(role),
		TopicRoleAssignment: each(roleAssignment),
		TopicHolidays:       raw(holidays),
		TopicAbsences:       push.Notifying(raw(absenceCopy), personOf(func() personed { return &absv1.Absence{} })),
		TopicNorms:          push.Notifying(raw(norm), personOf(func() personed { return &wtv1.PeriodNorm{} })),
	}
}

func each(handle func(ctx context.Context, tx pgx.Tx, q *db.Queries, key uuid.UUID, payload []byte) error) events.Handler {
	return func(ctx context.Context, tx pgx.Tx, batch []events.Received) error {
		q := db.New(tx)
		for _, r := range batch {
			key, err := uuid.ParseBytes(r.Key)
			if err != nil {
				return fmt.Errorf("%s key %q: %w", r.Topic, r.Key, err)
			}
			if err := handle(ctx, tx, q, key, r.Payload); err != nil {
				return fmt.Errorf("%s %s: %w", r.Topic, key, err)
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

func dropPlans(ctx context.Context, tx pgx.Tx, q *db.Queries, rows []db.DeletePlansOfPersonRow) error {
	var employments []uuid.UUID
	for _, r := range rows {
		employments = append(employments, r.EmploymentID)
		if r.Version == 0 {
			continue
		}
		if err := events.Enqueue(ctx, tx, tombstone(r.EmploymentID, r.Month)); err != nil {
			return err
		}
	}
	if len(employments) == 0 {
		return nil
	}
	return q.DeleteAuditOfEmployments(ctx, employments)
}

func person(ctx context.Context, tx pgx.Tx, q *db.Queries, id uuid.UUID, payload []byte) error {
	if payload != nil {
		var m orgv1.Person
		if err := proto.Unmarshal(payload, &m); err != nil {
			return err
		}
		return q.UpsertPerson(ctx, db.UpsertPersonParams{ID: id, FirstName: m.FirstName, LastName: m.LastName, Version: m.Version})
	}
	rows, err := q.DeletePlansOfPerson(ctx, id)
	if err != nil {
		return err
	}
	if err := dropPlans(ctx, tx, q, rows); err != nil {
		return err
	}
	for _, step := range []func(context.Context, uuid.UUID) error{q.DeletePerson, q.DeleteIdentities, q.DeleteEmploymentsOfPerson, q.DeleteAvailabilityOfPerson, q.DeleteSwapsOfPerson} {
		if err := step(ctx, id); err != nil {
			return err
		}
	}
	return nil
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
	parents := []schedules.Entry[*uuid.UUID]{}
	for _, p := range m.Parent {
		e := schedules.Entry[*uuid.UUID]{From: date(p.From)}
		if p.ParentId != nil {
			v, err := uuid.Parse(*p.ParentId)
			if err != nil {
				return err
			}
			e.Value = &v
		}
		parents = append(parents, e)
	}
	zones := []schedules.Entry[*string]{}
	for _, z := range m.TimeZone {
		zones = append(zones, schedules.Entry[*string]{From: date(z.From), Value: z.TimeZone})
	}
	parent, err := json.Marshal(parents)
	if err != nil {
		return err
	}
	zone, err := json.Marshal(zones)
	if err != nil {
		return err
	}
	return q.UpsertDepartment(ctx, db.UpsertDepartmentParams{
		ID: id, Name: m.Name, StartDate: date(m.StartDate), Parent: parent, TimeZone: zone, Version: m.Version,
	})
}

func employment(ctx context.Context, tx pgx.Tx, q *db.Queries, id uuid.UUID, payload []byte) error {
	if payload == nil {
		rows, err := q.DeletePlansOfEmployment(ctx, id)
		if err != nil {
			return err
		}
		dropped := make([]db.DeletePlansOfPersonRow, 0, len(rows))
		for _, r := range rows {
			dropped = append(dropped, db.DeletePlansOfPersonRow(r))
		}
		if err := dropPlans(ctx, tx, q, dropped); err != nil {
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
	departments := []schedules.Entry[uuid.UUID]{}
	for _, d := range m.Department {
		v, err := uuid.Parse(d.DepartmentId)
		if err != nil {
			return err
		}
		departments = append(departments, schedules.Entry[uuid.UUID]{From: date(d.From), Value: v})
	}
	axis, err := json.Marshal(departments)
	if err != nil {
		return err
	}
	var end *time.Time
	if m.EndDate != nil {
		e := date(m.EndDate)
		end = &e
	}
	return q.UpsertEmployment(ctx, db.UpsertEmploymentParams{
		ID: id, PersonID: person, StartDate: date(m.StartDate), EndDate: end, Department: axis, Version: m.Version,
	})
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
	return q.UpsertRoleAssignment(ctx, db.UpsertRoleAssignmentParams{
		ID: id, EmploymentID: employment, PersonID: person, RoleID: roleID, Scope: raw, Version: m.Version,
	})
}

func raw(handle func(ctx context.Context, q *db.Queries, key string, payload []byte) error) events.Handler {
	return func(ctx context.Context, tx pgx.Tx, batch []events.Received) error {
		q := db.New(tx)
		for _, r := range batch {
			if err := handle(ctx, q, string(r.Key), r.Payload); err != nil {
				return fmt.Errorf("%s %s: %w", r.Topic, r.Key, err)
			}
		}
		return nil
	}
}

func holidays(ctx context.Context, q *db.Queries, key string, payload []byte) error {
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

var absenceStates = map[absv1.AbsenceState]string{
	absv1.AbsenceState_ABSENCE_STATE_SUBMITTED: "submitted",
	absv1.AbsenceState_ABSENCE_STATE_APPROVED:  "approved",
}

func absenceCopy(ctx context.Context, q *db.Queries, key string, payload []byte) error {
	id, err := uuid.Parse(key)
	if err != nil {
		return err
	}
	var m absv1.Absence
	if payload != nil {
		if err := proto.Unmarshal(payload, &m); err != nil {
			return err
		}
	}
	state, live := absenceStates[m.State]
	if payload == nil || !live {
		return q.DeleteAbsence(ctx, id)
	}
	params := db.UpsertAbsenceParams{ID: id, Behaviour: strings.ToLower(strings.TrimPrefix(m.Behaviour.String(), "ABSENCE_BEHAVIOUR_")),
		State: state, Version: m.Version}
	for _, f := range []struct {
		s string
		v *uuid.UUID
	}{{m.EmploymentId, &params.EmploymentID}, {m.PersonId, &params.PersonID}, {m.TypeId, &params.TypeID}} {
		if *f.v, err = uuid.Parse(f.s); err != nil {
			return err
		}
	}
	switch span := m.Span.(type) {
	case *absv1.Absence_Days:
		params.FromDate, params.ToDate = date(span.Days.From), date(span.Days.To)
	case *absv1.Absence_Hours:
		start, end := span.Hours.Start.AsTime(), span.Hours.End.AsTime()
		params.StartsAt, params.EndsAt = &start, &end
		params.FromDate, params.ToDate = schedules.Date(start).AddDate(0, 0, -1), schedules.Date(end).AddDate(0, 0, 1)
	default:
		return fmt.Errorf("absence %s without span", id)
	}
	return q.UpsertAbsence(ctx, params)
}

func norm(ctx context.Context, q *db.Queries, key string, payload []byte) error {
	e, f, ok := strings.Cut(key, ":")
	if !ok {
		return fmt.Errorf("period norm key %q", key)
	}
	employment, err := uuid.Parse(e)
	if err != nil {
		return err
	}
	from, err := time.Parse(time.DateOnly, f)
	if err != nil {
		return err
	}
	if payload == nil {
		return q.DeleteNorm(ctx, db.DeleteNormParams{EmploymentID: employment, FromDate: from})
	}
	var m wtv1.PeriodNorm
	if err := proto.Unmarshal(payload, &m); err != nil {
		return err
	}
	person, err := uuid.Parse(m.PersonId)
	if err != nil {
		return err
	}
	return q.UpsertNorm(ctx, db.UpsertNormParams{EmploymentID: employment, FromDate: date(m.From), ToDate: date(m.To), PersonID: person,
		NormMinutes: m.NormMinutes, Version: m.Version})
}

type personed interface {
	proto.Message
	GetPersonId() string
}

func personOf(empty func() personed) func(events.Received) (uuid.UUID, bool) {
	return func(r events.Received) (uuid.UUID, bool) {
		if r.Payload == nil {
			return uuid.Nil, false
		}
		m := empty()
		if err := proto.Unmarshal(r.Payload, m); err != nil {
			return uuid.Nil, false
		}
		id, err := uuid.Parse(m.GetPersonId())
		return id, err == nil
	}
}
