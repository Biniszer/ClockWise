package http

import (
	"testing"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	absv1 "github.com/Biniszer/clockwise/services/reports/gen/proto/clockwise/absences/v1"
	orgv1 "github.com/Biniszer/clockwise/services/reports/gen/proto/clockwise/organization/v1"
	worktimev1 "github.com/Biniszer/clockwise/services/reports/gen/proto/clockwise/worktime/v1"
	"github.com/Biniszer/clockwise/services/reports/internal/store"
)

func approved(id, employment uuid.UUID, state absv1.AbsenceState, version int64) *absv1.Absence {
	return &absv1.Absence{Id: id.String(), EmploymentId: employment.String(), Behaviour: absv1.AbsenceBehaviour_ABSENCE_BEHAVIOUR_SICK,
		Span:  &absv1.Absence_Days{Days: &absv1.DaySpan{From: pdate(2026, 3, 2), To: pdate(2026, 3, 4)}},
		State: state, Version: version}
}

func TestCopiesKeepOnlyApprovedAbsencesAndDropThemWithThePerson(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	person, employment, department, absence := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	number := "E-17"
	e.feed(store.TopicPersons, person, &orgv1.Person{Id: person.String(), FirstName: "Anna", LastName: "Nowak", EmployeeNumber: &number, Version: 1})
	e.feed(store.TopicDepartments, department, &orgv1.Department{Id: department.String(), Name: "Magazyn", Version: 1})
	e.feed(store.TopicEmployments, employment, &orgv1.Employment{Id: employment.String(), PersonId: person.String(), StartDate: pdate(2020, 1, 1),
		Department: []*orgv1.DepartmentEntry{{From: pdate(2020, 1, 1), DepartmentId: department.String()}}, Version: 1})
	e.feed(store.TopicAbsences, absence, approved(absence, employment, absv1.AbsenceState_ABSENCE_STATE_SUBMITTED, 1))
	if n := e.count(`SELECT count(*) FROM absences_copy`); n != 0 {
		t.Fatalf("submitted absence copied: %d", n)
	}
	e.feed(store.TopicAbsences, absence, approved(absence, employment, absv1.AbsenceState_ABSENCE_STATE_APPROVED, 2))
	if n := e.count(`SELECT count(*) FROM absences_copy WHERE behaviour = 'sick' AND from_date = '2026-03-02' AND to_date = '2026-03-04'`); n != 1 {
		t.Fatalf("approved absence not copied: %d", n)
	}
	if n := e.count(`SELECT count(*) FROM persons_copy WHERE employee_number = 'E-17'`); n != 1 {
		t.Fatal("employee number not copied")
	}
	if n := e.count(`SELECT count(*) FROM departments_copy WHERE name = 'Magazyn'`); n != 1 {
		t.Fatal("department name not copied")
	}

	e.feed(store.TopicPersons, person, nil)

	if n := e.count(`SELECT (SELECT count(*) FROM absences_copy) + (SELECT count(*) FROM employments_copy) + (SELECT count(*) FROM persons_copy)`); n != 0 {
		t.Fatalf("%d rows left after the person tombstone", n)
	}
}

func TestACancelledAbsenceLeavesTheCopy(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	employment, absence := uuid.New(), uuid.New()
	e.feed(store.TopicAbsences, absence, approved(absence, employment, absv1.AbsenceState_ABSENCE_STATE_APPROVED, 2))
	e.feed(store.TopicAbsences, absence, approved(absence, employment, absv1.AbsenceState_ABSENCE_STATE_CANCELLED, 1))
	if n := e.count(`SELECT count(*) FROM absences_copy`); n != 1 {
		t.Fatal("an older cancellation removed a newer approval")
	}
	e.feed(store.TopicAbsences, absence, approved(absence, employment, absv1.AbsenceState_ABSENCE_STATE_CANCELLED, 3))
	if n := e.count(`SELECT count(*) FROM absences_copy`); n != 0 {
		t.Fatal("cancelled absence kept")
	}
}

func TestClosingsCopyKeepsTheNewestVersionAndDropsOnTombstone(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	employment, person := uuid.New(), uuid.New()
	key := employment.String() + ":2026-03-01"
	closing := func(state worktimev1.ClosingState, worked, version int64) []byte {
		raw, err := proto.Marshal(&worktimev1.Closing{EmploymentId: employment.String(), PersonId: person.String(),
			PeriodFrom: pdate(2026, 3, 1), PeriodTo: pdate(2026, 3, 31), State: state, Measures: map[string]int64{"worked": worked},
			BankBalanceMinutes: 30, Version: version})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	e.feedKey(store.TopicClosings, key, closing(worktimev1.ClosingState_CLOSING_STATE_CHANGED_AFTER_CLOSE, 9000, 2))
	e.feedKey(store.TopicClosings, key, closing(worktimev1.ClosingState_CLOSING_STATE_CLOSED, 9600, 1))
	if n := e.count(`SELECT count(*) FROM closings_copy WHERE state = 'changed_after_close' AND (measures->>'worked')::int = 9000
		AND period_to = '2026-03-31' AND bank_balance = 30`); n != 1 {
		t.Fatal("closing copy not at the newest version")
	}
	e.feedKey(store.TopicClosings, key, nil)
	if n := e.count(`SELECT count(*) FROM closings_copy`); n != 0 {
		t.Fatal("closing kept after its tombstone")
	}
}
