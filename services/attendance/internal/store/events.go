package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Biniszer/clockwise/libs/go/infra/events"
	attv1 "github.com/Biniszer/clockwise/services/attendance/gen/proto/clockwise/attendance/v1"
	"github.com/Biniszer/clockwise/services/attendance/internal/attendance"
)

const (
	Source              = "attendance"
	TopicEvents         = "attendance.events"
	TopicPersons        = "organization.persons"
	TopicIdentities     = "organization.identities"
	TopicBadges         = "organization.badges"
	TopicBadgeKeys      = "organization.badge-keys"
	TopicDevices        = "organization.devices"
	TopicDepartments    = "organization.departments"
	TopicEmployments    = "organization.employments"
	TopicRoles          = "organization.roles"
	TopicRoleAssignment = "organization.role-assignments"
	attendanceEventType = "clockwise.attendance.attendance_event.v1"
)

var kinds = map[attendance.Kind]attv1.AttendanceEventKind{
	"in":              attv1.AttendanceEventKind_ATTENDANCE_EVENT_KIND_IN,
	"out":             attv1.AttendanceEventKind_ATTENDANCE_EVENT_KIND_OUT,
	"private_out":     attv1.AttendanceEventKind_ATTENDANCE_EVENT_KIND_PRIVATE_OUT,
	"private_return":  attv1.AttendanceEventKind_ATTENDANCE_EVENT_KIND_PRIVATE_RETURN,
	"business_out":    attv1.AttendanceEventKind_ATTENDANCE_EVENT_KIND_BUSINESS_OUT,
	"business_return": attv1.AttendanceEventKind_ATTENDANCE_EVENT_KIND_BUSINESS_RETURN,
	"break_start":     attv1.AttendanceEventKind_ATTENDANCE_EVENT_KIND_BREAK_START,
	"break_end":       attv1.AttendanceEventKind_ATTENDANCE_EVENT_KIND_BREAK_END,
}

var sources = map[attendance.Source]attv1.AttendanceSource{
	attendance.SourceKiosk:  attv1.AttendanceSource_ATTENDANCE_SOURCE_KIOSK,
	attendance.SourceMobile: attv1.AttendanceSource_ATTENDANCE_SOURCE_MOBILE,
	attendance.SourceWeb:    attv1.AttendanceSource_ATTENDANCE_SOURCE_WEB,
}

var flags = map[string]attv1.AttendanceFlag{
	string(attendance.FlagDrift):         attv1.AttendanceFlag_ATTENDANCE_FLAG_DRIFT,
	string(attendance.FlagUncertainTime): attv1.AttendanceFlag_ATTENDANCE_FLAG_UNCERTAIN_TIME,
	string(attendance.FlagBadgeRevoked):  attv1.AttendanceFlag_ATTENDANCE_FLAG_BADGE_REVOKED,
	string(attendance.FlagUnknownBadge):  attv1.AttendanceFlag_ATTENDANCE_FLAG_UNKNOWN_BADGE,
	string(attendance.FlagMultiDevice):   attv1.AttendanceFlag_ATTENDANCE_FLAG_MULTI_DEVICE,
}

func timestamp(t *time.Time) *timestamppb.Timestamp {
	if t == nil {
		return nil
	}
	return timestamppb.New(*t)
}

func optionalID(id *uuid.UUID) *string {
	if id == nil {
		return nil
	}
	s := id.String()
	return &s
}

func eventOf(ev attendance.Event) (events.Event, error) {
	msg := &attv1.AttendanceEvent{
		Id: ev.ID.String(), PersonId: ev.PersonID.String(), Kind: kinds[ev.Kind], At: timestamppb.New(ev.At),
		DeviceTime: timestamp(ev.DeviceTime), ReceivedAt: timestamppb.New(ev.ReceivedAt), Source: sources[ev.Source],
		Remote: ev.Remote, DeviceId: optionalID(ev.DeviceID), BadgeId: optionalID(ev.BadgeID), KeyId: optionalID(ev.KeyID),
		Version: ev.Version,
	}
	for _, f := range ev.Flags {
		msg.Flags = append(msg.Flags, flags[f])
	}
	payload, err := proto.Marshal(msg)
	if err != nil {
		return events.Event{}, fmt.Errorf("encode attendance event %s: %w", ev.ID, err)
	}
	return events.Event{
		Topic: TopicEvents, Type: attendanceEventType, Source: Source, Key: []byte(ev.ID.String()),
		ID: uuid.Must(uuid.NewV7()), Payload: payload,
	}, nil
}

func tombstone(id uuid.UUID) events.Event {
	return events.Event{
		Topic: TopicEvents, Type: attendanceEventType, Source: Source, Key: []byte(id.String()), ID: uuid.Must(uuid.NewV7()),
	}
}

func EnsureTopics(ctx context.Context, client *kgo.Client) error {
	compact := "compact"
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	results, err := kadm.NewClient(client).CreateTopics(ctx, -1, -1, map[string]*string{"cleanup.policy": &compact}, TopicEvents)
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

func optionalTime(t *timestamppb.Timestamp) *time.Time {
	if t == nil {
		return nil
	}
	v := t.AsTime().UTC()
	return &v
}
