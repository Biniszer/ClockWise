package store

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Biniszer/clockwise/libs/go/infra/events"
	"github.com/Biniszer/clockwise/services/attendance/gen/db"
)

func Sources() []events.Source {
	return []events.Source{{Topic: TopicEvents, Tables: []string{"attendance_events"}, Page: eventsPage}}
}

func eventsPage(ctx context.Context, tx pgx.Tx, since time.Time, after string, limit int) ([]events.Event, string, error) {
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
	rows, err := db.New(tx).EventsAfter(ctx, db.EventsAfterParams{AfterChangedAt: at, AfterID: from, MaxRows: int32(limit)}) //nolint:gosec
	if err != nil {
		return nil, "", err
	}
	page := make([]events.Event, 0, len(rows))
	last := ""
	for _, r := range rows {
		e, err := eventOf(event(r))
		if err != nil {
			return nil, "", err
		}
		page = append(page, e)
		last = events.Cursor(r.ChangedAt, r.ID.String())
	}
	return page, last, nil
}

var CopyKeys = map[string]string{
	TopicPersons: `SELECT person_id::text FROM identities_copy
UNION SELECT person_id::text FROM badges_copy
UNION SELECT DISTINCT person_id::text FROM attendance_events
UNION SELECT id::text FROM persons_copy
UNION SELECT person_id::text FROM employments_copy`,
	TopicIdentities:     `SELECT person_id::text FROM identities_copy`,
	TopicBadges:         `SELECT id::text FROM badges_copy`,
	TopicBadgeKeys:      `SELECT id::text FROM badge_keys_copy`,
	TopicDevices:        `SELECT id::text FROM devices_copy`,
	TopicDepartments:    `SELECT id::text FROM departments_copy`,
	TopicEmployments:    `SELECT id::text FROM employments_copy`,
	TopicRoles:          `SELECT id::text FROM roles_copy`,
	TopicRoleAssignment: `SELECT id::text FROM role_assignments_copy`,
}
