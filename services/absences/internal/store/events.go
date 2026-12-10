package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Biniszer/clockwise/libs/go/infra/events"
	"github.com/Biniszer/clockwise/services/absences/gen/db"
	absv1 "github.com/Biniszer/clockwise/services/absences/gen/proto/clockwise/absences/v1"
	commonv1 "github.com/Biniszer/clockwise/services/absences/gen/proto/clockwise/common/v1"
	"github.com/Biniszer/clockwise/services/absences/internal/absences"
)

const (
	Source              = "absences"
	TopicAbsences       = "absences.absences"
	TopicPersons        = "organization.persons"
	TopicIdentities     = "organization.identities"
	TopicDepartments    = "organization.departments"
	TopicEmployments    = "organization.employments"
	TopicRoles          = "organization.roles"
	TopicRoleAssignment = "organization.role-assignments"
	TopicHolidays       = "organization.holidays"
	TopicPlans          = "schedules.plans"
	TopicTimeBank       = "worktime.time-bank"
	absenceType         = "clockwise.absences.absence.v1"
)

var behaviours = map[absences.Behaviour]absv1.AbsenceBehaviour{
	absences.AnnualLeave:        absv1.AbsenceBehaviour_ABSENCE_BEHAVIOUR_ANNUAL_LEAVE,
	absences.PaidAbsence:        absv1.AbsenceBehaviour_ABSENCE_BEHAVIOUR_PAID_ABSENCE,
	absences.Sick:               absv1.AbsenceBehaviour_ABSENCE_BEHAVIOUR_SICK,
	absences.UnpaidAbsence:      absv1.AbsenceBehaviour_ABSENCE_BEHAVIOUR_UNPAID_ABSENCE,
	absences.Unexcused:          absv1.AbsenceBehaviour_ABSENCE_BEHAVIOUR_UNEXCUSED,
	absences.TimeOffOvertime1:   absv1.AbsenceBehaviour_ABSENCE_BEHAVIOUR_TIME_OFF_OVERTIME_1_1,
	absences.TimeOffOvertime15:  absv1.AbsenceBehaviour_ABSENCE_BEHAVIOUR_TIME_OFF_OVERTIME_1_5,
	absences.DayOffCompensation: absv1.AbsenceBehaviour_ABSENCE_BEHAVIOUR_DAY_OFF_COMPENSATION,
	absences.WorkEquivalent:     absv1.AbsenceBehaviour_ABSENCE_BEHAVIOUR_WORK_EQUIVALENT,
}

var states = map[string]absv1.AbsenceState{
	string(absences.Submitted): absv1.AbsenceState_ABSENCE_STATE_SUBMITTED,
	string(absences.Approved):  absv1.AbsenceState_ABSENCE_STATE_APPROVED,
	string(absences.Rejected):  absv1.AbsenceState_ABSENCE_STATE_REJECTED,
	string(absences.Withdrawn): absv1.AbsenceState_ABSENCE_STATE_WITHDRAWN,
	string(absences.Cancelled): absv1.AbsenceState_ABSENCE_STATE_CANCELLED,
}

func protoDate(t time.Time) *commonv1.Date {
	return &commonv1.Date{Year: int32(t.Year()), Month: int32(t.Month()), Day: int32(t.Day())} //nolint:gosec
}

func absenceEvent(w world, e absences.Employment, t absences.Type, row db.Absence) (events.Event, error) {
	msg := &absv1.Absence{Id: row.ID.String(), EmploymentId: row.EmploymentID.String(), PersonId: row.PersonID.String(),
		TypeId: row.TypeID.String(), Behaviour: behaviours[t.Behaviour], State: states[row.State], Version: row.Version}
	a := absenceOf(row)
	if a.Hourly() {
		from, to, err := (absences.Calendar{Zones: w.zones}).Instants(e, a)
		if err != nil {
			return events.Event{}, fmt.Errorf("absence %s instants: %w", row.ID, err)
		}
		msg.Span = &absv1.Absence_Hours{Hours: &absv1.HourSpan{Start: timestamppb.New(from), End: timestamppb.New(to)}}
	} else {
		msg.Span = &absv1.Absence_Days{Days: &absv1.DaySpan{From: protoDate(row.FromDate), To: protoDate(row.ToDate)}}
	}
	if row.ForDate != nil {
		msg.ForDate = protoDate(*row.ForDate)
	}
	payload, err := proto.Marshal(msg)
	if err != nil {
		return events.Event{}, fmt.Errorf("encode absence %s: %w", row.ID, err)
	}
	return events.Event{Topic: TopicAbsences, Type: absenceType, Source: Source, Key: []byte(row.ID.String()),
		ID: uuid.Must(uuid.NewV7()), Payload: payload}, nil
}

func publish(ctx context.Context, tx pgx.Tx, w world, e absences.Employment, t absences.Type, row db.Absence) error {
	ev, err := absenceEvent(w, e, t, row)
	if err != nil {
		return err
	}
	return events.Enqueue(ctx, tx, ev)
}

func tombstone(id uuid.UUID) events.Event {
	return events.Event{Topic: TopicAbsences, Type: absenceType, Source: Source, Key: []byte(id.String()), ID: uuid.Must(uuid.NewV7())}
}

func EnsureTopics(ctx context.Context, client *kgo.Client) error {
	compact := "compact"
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	results, err := kadm.NewClient(client).CreateTopics(ctx, -1, -1, map[string]*string{"cleanup.policy": &compact}, TopicAbsences)
	if err != nil {
		return fmt.Errorf("create topics: %w", err)
	}
	for _, r := range results.Sorted() {
		if r.Err != nil && !strings.Contains(r.Err.Error(), "TOPIC_ALREADY_EXISTS") {
			return fmt.Errorf("create topic %s: %w", r.Topic, r.Err)
		}
	}
	return nil
}
