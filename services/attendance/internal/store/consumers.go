package store

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	"github.com/Biniszer/clockwise/libs/go/infra/events"
	"github.com/Biniszer/clockwise/services/attendance/gen/db"
	orgv1 "github.com/Biniszer/clockwise/services/attendance/gen/proto/clockwise/organization/v1"
	"github.com/Biniszer/clockwise/services/attendance/internal/attendance"
)

func Handlers() map[string]events.Handler {
	return map[string]events.Handler{
		TopicPersons:        each(person),
		TopicIdentities:     each(identities),
		TopicBadges:         each(badge),
		TopicBadgeKeys:      each(badgeKey),
		TopicDevices:        each(device),
		TopicDepartments:    each(department),
		TopicEmployments:    each(employment),
		TopicRoles:          each(role),
		TopicRoleAssignment: each(roleAssignment),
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

func person(ctx context.Context, tx pgx.Tx, q *db.Queries, id uuid.UUID, payload []byte) error {
	if payload != nil {
		var m orgv1.Person
		if err := proto.Unmarshal(payload, &m); err != nil {
			return err
		}
		return q.UpsertPerson(ctx, db.UpsertPersonParams{ID: id, FirstName: m.FirstName, LastName: m.LastName, Version: m.Version})
	}
	ids, err := q.EventIDsOfPerson(ctx, id)
	if err != nil {
		return err
	}
	for _, step := range []func(context.Context, uuid.UUID) error{q.DeleteEventsOfPerson, q.DeleteIdentities, q.DeleteBadgesOfPerson,
		q.DeletePersonCopy, q.DeleteEmploymentsOfPerson} {
		if err := step(ctx, id); err != nil {
			return err
		}
	}
	for _, e := range ids {
		if err := events.Enqueue(ctx, tx, tombstone(e)); err != nil {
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
	return q.UpsertIdentities(ctx, db.UpsertIdentitiesParams{PersonID: id, Subjects: m.Subjects, Version: m.Version, Blocked: m.Blocked})
}

func badge(ctx context.Context, tx pgx.Tx, q *db.Queries, id uuid.UUID, payload []byte) error {
	if payload == nil {
		return q.DeleteBadge(ctx, id)
	}
	var m orgv1.Badge
	if err := proto.Unmarshal(payload, &m); err != nil {
		return err
	}
	person, err := uuid.Parse(m.PersonId)
	if err != nil {
		return err
	}
	if err := q.UpsertBadge(ctx, db.UpsertBadgeParams{ID: id, PersonID: person, RevokedFrom: optionalTime(m.RevokedFrom), Version: m.Version}); err != nil {
		return err
	}
	row, err := q.GetBadge(ctx, id)
	if err != nil || row.RevokedFrom == nil {
		return err
	}
	affected, err := q.LockBadgeEventsFrom(ctx, db.LockBadgeEventsFromParams{BadgeID: &id, At: *row.RevokedFrom})
	if err != nil {
		return err
	}
	for _, e := range affected {
		if err := addFlag(ctx, tx, q, event(e), attendance.FlagBadgeRevoked); err != nil {
			return err
		}
	}
	return nil
}

var keyStatuses = map[orgv1.BadgeKeyStatus]string{
	orgv1.BadgeKeyStatus_BADGE_KEY_STATUS_ACTIVE:  "active",
	orgv1.BadgeKeyStatus_BADGE_KEY_STATUS_RETIRED: "retired",
	orgv1.BadgeKeyStatus_BADGE_KEY_STATUS_REVOKED: "revoked",
}

func badgeKey(ctx context.Context, _ pgx.Tx, q *db.Queries, id uuid.UUID, payload []byte) error {
	if payload == nil {
		return q.DeleteBadgeKey(ctx, id)
	}
	var m orgv1.BadgeKey
	if err := proto.Unmarshal(payload, &m); err != nil {
		return err
	}
	status, ok := keyStatuses[m.Status]
	if !ok {
		status = "revoked"
	}
	return q.UpsertBadgeKey(ctx, db.UpsertBadgeKeyParams{ID: id, PublicKey: m.PublicKey, Status: status, Version: m.Version})
}

var deviceStatuses = map[orgv1.DeviceStatus]string{
	orgv1.DeviceStatus_DEVICE_STATUS_PENDING:  "pending",
	orgv1.DeviceStatus_DEVICE_STATUS_ACTIVE:   "active",
	orgv1.DeviceStatus_DEVICE_STATUS_RETIRING: "retiring",
	orgv1.DeviceStatus_DEVICE_STATUS_BLOCKED:  "blocked",
}

func device(ctx context.Context, _ pgx.Tx, q *db.Queries, id uuid.UUID, payload []byte) error {
	if payload == nil {
		return q.DeleteDevice(ctx, id)
	}
	var m orgv1.Device
	if err := proto.Unmarshal(payload, &m); err != nil {
		return err
	}
	status, ok := deviceStatuses[m.Status]
	if !ok {
		status = "blocked"
	}
	return q.UpsertDevice(ctx, db.UpsertDeviceParams{ID: id, Status: status, RetiringFrom: optionalTime(m.RetiringFrom), Version: m.Version, Name: m.Name})
}
