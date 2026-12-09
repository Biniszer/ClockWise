package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Biniszer/clockwise/libs/go/infra/events"
	commonv1 "github.com/Biniszer/clockwise/services/schedules/gen/proto/clockwise/common/v1"
	schv1 "github.com/Biniszer/clockwise/services/schedules/gen/proto/clockwise/schedules/v1"
	"github.com/Biniszer/clockwise/services/schedules/internal/schedules"
)

const (
	Source              = "schedules"
	TopicPlans          = "schedules.plans"
	TopicPersons        = "organization.persons"
	TopicIdentities     = "organization.identities"
	TopicDepartments    = "organization.departments"
	TopicEmployments    = "organization.employments"
	TopicRoles          = "organization.roles"
	TopicRoleAssignment = "organization.role-assignments"
	TopicHolidays       = "organization.holidays"
	TopicAbsences       = "absences.absences"
	TopicNorms          = "worktime.period-norms"
	planMonthType       = "clockwise.schedules.plan_month.v1"
)

var dayTypes = map[schedules.DayType]schv1.DayType{
	schedules.Work:          schv1.DayType_DAY_TYPE_WORK,
	schedules.DayOff:        schv1.DayType_DAY_TYPE_DAY_OFF,
	schedules.SundayHoliday: schv1.DayType_DAY_TYPE_SUNDAY_HOLIDAY,
}

func protoDate(t time.Time) *commonv1.Date {
	return &commonv1.Date{Year: int32(t.Year()), Month: int32(t.Month()), Day: int32(t.Day())} //nolint:gosec
}

func planKey(employment uuid.UUID, month time.Time) []byte {
	return []byte(employment.String() + ":" + month.Format("2006-01"))
}

func monthEvent(employment, person uuid.UUID, month time.Time, published map[string]schedules.Day, version int64) (events.Event, error) {
	msg := &schv1.PlanMonth{EmploymentId: employment.String(), PersonId: person.String(), Month: protoDate(month), Version: version}
	for _, date := range slices.Sorted(maps.Keys(published)) {
		d, err := time.Parse(time.DateOnly, date)
		if err != nil {
			return events.Event{}, fmt.Errorf("plan date %q: %w", date, err)
		}
		day := published[date]
		plan := &schv1.DayPlan{Date: protoDate(d), DayType: dayTypes[day.DayType]}
		for _, s := range day.Shifts {
			if s.From == nil || s.To == nil {
				return events.Event{}, fmt.Errorf("published shift %s %s without instants", employment, date)
			}
			shift := &schv1.Shift{Start: timestamppb.New(*s.From), End: timestamppb.New(*s.To)}
			if s.BreakMinutes != nil {
				b := int32(*s.BreakMinutes) //nolint:gosec
				shift.BreakMinutes = &b
			}
			plan.Shifts = append(plan.Shifts, shift)
		}
		msg.Days = append(msg.Days, plan)
	}
	payload, err := proto.Marshal(msg)
	if err != nil {
		return events.Event{}, fmt.Errorf("encode plan month %s %s: %w", employment, month.Format("2006-01"), err)
	}
	return events.Event{
		Topic: TopicPlans, Type: planMonthType, Source: Source, Key: planKey(employment, month),
		ID: uuid.Must(uuid.NewV7()), Payload: payload,
	}, nil
}

func tombstone(employment uuid.UUID, month time.Time) events.Event {
	return events.Event{
		Topic: TopicPlans, Type: planMonthType, Source: Source, Key: planKey(employment, month), ID: uuid.Must(uuid.NewV7()),
	}
}

func EnsureTopics(ctx context.Context, client *kgo.Client) error {
	compact := "compact"
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	results, err := kadm.NewClient(client).CreateTopics(ctx, -1, -1, map[string]*string{"cleanup.policy": &compact}, TopicPlans)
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
