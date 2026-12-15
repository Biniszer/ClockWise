package store

import (
	"context"
	"strings"
	"time"

	"fmt"
	"strconv"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Biniszer/clockwise/libs/go/infra/events"
	commonv1 "github.com/Biniszer/clockwise/services/organization/gen/proto/clockwise/common/v1"
	orgv1 "github.com/Biniszer/clockwise/services/organization/gen/proto/clockwise/organization/v1"
	"github.com/Biniszer/clockwise/services/organization/internal/organization"
)

const (
	Source               = "organization"
	TopicPersons         = "organization.persons"
	TopicEmployments     = "organization.employments"
	TopicDepartments     = "organization.departments"
	TopicRoles           = "organization.roles"
	TopicRoleAssignments = "organization.role-assignments"
	TopicHolidays        = "organization.holidays"
	TopicIdentities      = "organization.identities"
	TopicBadges          = "organization.badges"
	TopicBadgeKeys       = "organization.badge-keys"
	TopicDevices         = "organization.devices"
)

var Topics = []string{TopicPersons, TopicEmployments, TopicDepartments, TopicRoles, TopicRoleAssignments, TopicHolidays, TopicIdentities, TopicBadges, TopicBadgeKeys, TopicDevices}

func event(topic, entity, key string, msg proto.Message) (events.Event, error) {
	e := events.Event{
		Topic:  topic,
		Type:   "clockwise.organization." + entity + ".v1",
		Source: Source,
		Key:    []byte(key),
		ID:     uuid.Must(uuid.NewV7()),
	}
	if msg == nil {
		return e, nil
	}
	payload, err := proto.Marshal(msg)
	if err != nil {
		return events.Event{}, fmt.Errorf("encode %s %s: %w", entity, key, err)
	}
	e.Payload = payload
	return e, nil
}

func pbDate(d organization.Date) *commonv1.Date {
	t := d.Time()
	return &commonv1.Date{Year: int32(t.Year()), Month: int32(t.Month()), Day: int32(t.Day())} //nolint:gosec
}

func personEvent(p organization.Person) (events.Event, error) {
	return event(TopicPersons, "person", p.ID.String(), &orgv1.Person{
		Id:             p.ID.String(),
		FirstName:      p.FirstName,
		LastName:       p.LastName,
		Email:          p.Email.Ptr(),
		EmployeeNumber: p.EmployeeNumber.Ptr(),
		Version:        p.Version,
		AccountState:   accountStates[p.Account],
		Login:          p.Login.Ptr(),
	})
}

var accountStates = map[organization.AccountState]orgv1.AccountState{
	organization.AccountNone:    orgv1.AccountState_ACCOUNT_STATE_NONE,
	organization.AccountPending: orgv1.AccountState_ACCOUNT_STATE_PENDING,
	organization.AccountInvited: orgv1.AccountState_ACCOUNT_STATE_INVITED,
	organization.AccountFailed:  orgv1.AccountState_ACCOUNT_STATE_FAILED,
	organization.AccountActive:  orgv1.AccountState_ACCOUNT_STATE_ACTIVE,
	organization.AccountBlocked: orgv1.AccountState_ACCOUNT_STATE_BLOCKED,
}

func identitiesEvent(person uuid.UUID, subjects []string, version int64, blocked bool) (events.Event, error) {
	return event(TopicIdentities, "identities", person.String(), &orgv1.Identities{
		PersonId: person.String(), Subjects: subjects, Version: version, Blocked: blocked,
	})
}

func employmentEvent(e organization.Employment) (events.Event, error) {
	fractions, err := e.Fractions()
	if err != nil {
		return events.Event{}, err
	}
	msg := &orgv1.Employment{Id: e.ID.String(), PersonId: e.PersonID.String(), StartDate: pbDate(e.Start), Version: e.Version}
	if e.End.Valid {
		msg.EndDate = pbDate(e.End.Value)
	}
	for _, d := range e.Axes.Department {
		msg.Department = append(msg.Department, &orgv1.DepartmentEntry{From: pbDate(d.From), DepartmentId: d.Value.String()})
	}
	for _, f := range fractions {
		msg.Fte = append(msg.Fte, &orgv1.FteEntry{From: pbDate(f.From), Fte: &commonv1.Fte{
			Numerator: int32(f.Value.Numerator), Denominator: int32(f.Value.Denominator), //nolint:gosec
		}})
	}
	for _, n := range e.Axes.FullTimeNorm {
		msg.FullTimeNorm = append(msg.FullTimeNorm, &orgv1.FullTimeNormEntry{
			From: pbDate(n.From), DailyMinutes: int32(n.Value.DailyMinutes), WeeklyMinutes: int32(n.Value.WeeklyMinutes), //nolint:gosec
		})
	}
	for _, t := range e.Axes.AdditionalHoursThreshold {
		entry := &orgv1.ThresholdEntry{From: pbDate(t.From)}
		if t.Value.Valid {
			entry.Minutes = proto.Int32(int32(t.Value.Value)) //nolint:gosec
		}
		msg.AdditionalHoursThreshold = append(msg.AdditionalHoursThreshold, entry)
	}
	return event(TopicEmployments, "employment", e.ID.String(), msg)
}

func departmentEvent(d organization.Department) (events.Event, error) {
	msg := &orgv1.Department{Id: d.ID.String(), Name: d.Name, StartDate: pbDate(d.Start), Version: d.Version}
	for _, p := range d.Axes.Parent {
		entry := &orgv1.ParentEntry{From: pbDate(p.From)}
		if p.Value.Valid {
			entry.ParentId = proto.String(p.Value.Value.String())
		}
		msg.Parent = append(msg.Parent, entry)
	}
	for _, t := range d.Axes.TimeZone {
		msg.TimeZone = append(msg.TimeZone, &orgv1.TimeZoneEntry{From: pbDate(t.From), TimeZone: t.Value.Ptr()})
	}
	return event(TopicDepartments, "department", d.ID.String(), msg)
}

func RoleEvent(r organization.Role) (events.Event, error) {
	return event(TopicRoles, "role", r.ID.String(), &orgv1.Role{
		Id: r.ID.String(), Name: r.Name, Permissions: r.Permissions, Version: r.Version,
	})
}

func roleTombstone(id uuid.UUID) (events.Event, error) {
	return event(TopicRoles, "role", id.String(), nil)
}

func roleAssignmentEvent(a organization.RoleAssignment) (events.Event, error) {
	scope := &orgv1.Scope{}
	switch a.Scope.Kind {
	case organization.ScopeSelf:
		scope.Kind = &orgv1.Scope_Self{Self: &orgv1.SelfScope{}}
	case organization.ScopeOrganization:
		scope.Kind = &orgv1.Scope_Organization{Organization: &orgv1.OrganizationScope{}}
	case organization.ScopeDepartments:
		entries := make([]*orgv1.DepartmentScope, 0, len(a.Scope.Departments))
		for _, d := range a.Scope.Departments {
			entries = append(entries, &orgv1.DepartmentScope{DepartmentId: d.DepartmentID.String(), IncludeSubtree: d.IncludeSubtree})
		}
		scope.Kind = &orgv1.Scope_Departments{Departments: &orgv1.DepartmentsScope{Entries: entries}}
	}
	return event(TopicRoleAssignments, "role_assignment", a.ID.String(), &orgv1.RoleAssignment{
		Id: a.ID.String(), EmploymentId: a.EmploymentID.String(), RoleId: a.RoleID.String(), Scope: scope, Version: a.Version,
	})
}

func roleAssignmentTombstone(id uuid.UUID) (events.Event, error) {
	return event(TopicRoleAssignments, "role_assignment", id.String(), nil)
}

func holidaysEvent(h organization.Holidays) (events.Event, error) {
	msg := &orgv1.Holidays{Year: int32(h.Year), Version: h.Version} //nolint:gosec
	for _, d := range h.Days {
		msg.Days = append(msg.Days, &orgv1.Holiday{Date: pbDate(d.Date), Name: d.Name, Source: holidaySources[d.Source]})
	}
	return event(TopicHolidays, "holidays", strconv.Itoa(h.Year), msg)
}

var holidaySources = map[organization.HolidaySource]orgv1.HolidaySource{
	organization.HolidayGenerated: orgv1.HolidaySource_HOLIDAY_SOURCE_GENERATED,
	organization.HolidayManual:    orgv1.HolidaySource_HOLIDAY_SOURCE_MANUAL,
}

func EnsureTopics(ctx context.Context, client *kgo.Client) error {
	compact := "compact"
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	results, err := kadm.NewClient(client).CreateTopics(ctx, -1, -1, map[string]*string{"cleanup.policy": &compact}, Topics...)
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

func timestamp(t *time.Time) *timestamppb.Timestamp {
	if t == nil {
		return nil
	}
	return timestamppb.New(*t)
}

var carriers = map[organization.Carrier]orgv1.BadgeCarrier{
	organization.CarrierPlastic: orgv1.BadgeCarrier_BADGE_CARRIER_PLASTIC,
	organization.CarrierPhone:   orgv1.BadgeCarrier_BADGE_CARRIER_PHONE,
}

func badgeEvent(b organization.Badge) (events.Event, error) {
	return event(TopicBadges, "badge", b.ID.String(), &orgv1.Badge{
		Id: b.ID.String(), PersonId: b.PersonID.String(), Carrier: carriers[b.Carrier], KeyId: b.KeyID.String(),
		IssuedAt: timestamppb.New(b.IssuedAt), RevokedFrom: timestamp(b.RevokedFrom), Version: b.Version,
	})
}

var badgeKeyStatuses = map[organization.BadgeKeyStatus]orgv1.BadgeKeyStatus{
	organization.BadgeKeyActive:  orgv1.BadgeKeyStatus_BADGE_KEY_STATUS_ACTIVE,
	organization.BadgeKeyRetired: orgv1.BadgeKeyStatus_BADGE_KEY_STATUS_RETIRED,
	organization.BadgeKeyRevoked: orgv1.BadgeKeyStatus_BADGE_KEY_STATUS_REVOKED,
}

func badgeKeyEvent(k organization.BadgeKey) (events.Event, error) {
	return event(TopicBadgeKeys, "badge_key", k.ID.String(), &orgv1.BadgeKey{
		Id: k.ID.String(), PublicKey: k.PublicKey, Status: badgeKeyStatuses[k.Status], Version: k.Version,
	})
}

var deviceStatuses = map[organization.DeviceStatus]orgv1.DeviceStatus{
	organization.DevicePending:  orgv1.DeviceStatus_DEVICE_STATUS_PENDING,
	organization.DeviceActive:   orgv1.DeviceStatus_DEVICE_STATUS_ACTIVE,
	organization.DeviceRetiring: orgv1.DeviceStatus_DEVICE_STATUS_RETIRING,
	organization.DeviceBlocked:  orgv1.DeviceStatus_DEVICE_STATUS_BLOCKED,
}

func deviceEvent(d organization.Device) (events.Event, error) {
	return event(TopicDevices, "device", d.ID.String(), &orgv1.Device{
		Id: d.ID.String(), Name: d.Name, Status: deviceStatuses[d.Status], RetiringUntil: timestamp(d.RetiringUntil), RetiringFrom: timestamp(d.RetiringFrom), Version: d.Version,
		Subject: optional(d.Subject),
	})
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
