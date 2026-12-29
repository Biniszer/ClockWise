package store

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Biniszer/clockwise/libs/go/infra/events"
	"github.com/Biniszer/clockwise/services/organization/gen/db"
	"github.com/Biniszer/clockwise/services/organization/internal/organization"
)

func Sources() []events.Source {
	return []events.Source{
		byID(TopicPersons, []string{"persons"},
			func(ctx context.Context, q *db.Queries, at time.Time, after uuid.UUID, n int32) ([]db.Person, error) {
				return q.PersonsAfter(ctx, db.PersonsAfterParams{AfterChangedAt: at, AfterID: after, MaxRows: n})
			},
			func(r db.Person) (time.Time, uuid.UUID) { return r.ChangedAt, r.ID },
			func(r db.Person) (events.Event, error) {
				return personEvent(organization.Person{ID: r.ID, Version: r.Version, PersonData: organization.PersonData{
					FirstName: r.FirstName, LastName: r.LastName,
					Email: organization.OptOf(r.Email), EmployeeNumber: organization.OptOf(r.EmployeeNumber),
				}})
			}),
		byID(TopicEmployments, []string{"employments"},
			func(ctx context.Context, q *db.Queries, at time.Time, after uuid.UUID, n int32) ([]db.Employment, error) {
				return q.EmploymentsAfter(ctx, db.EmploymentsAfterParams{AfterChangedAt: at, AfterID: after, MaxRows: n})
			},
			func(r db.Employment) (time.Time, uuid.UUID) { return r.ChangedAt, r.ID },
			func(r db.Employment) (events.Event, error) {
				e, err := employment(r)
				if err != nil {
					return events.Event{}, err
				}
				return employmentEvent(e)
			}),
		byID(TopicDepartments, []string{"departments"},
			func(ctx context.Context, q *db.Queries, at time.Time, after uuid.UUID, n int32) ([]db.Department, error) {
				return q.DepartmentsAfter(ctx, db.DepartmentsAfterParams{AfterChangedAt: at, AfterID: after, MaxRows: n})
			},
			func(r db.Department) (time.Time, uuid.UUID) { return r.ChangedAt, r.ID },
			func(r db.Department) (events.Event, error) {
				d, err := department(r)
				if err != nil {
					return events.Event{}, err
				}
				return departmentEvent(d)
			}),
		{Topic: TopicHolidays, Tables: []string{"holidays"}, Page: holidaysPage},
		byID(TopicBadges, []string{"badges"},
			func(ctx context.Context, q *db.Queries, at time.Time, after uuid.UUID, n int32) ([]db.Badge, error) {
				return q.BadgesAfter(ctx, db.BadgesAfterParams{AfterChangedAt: at, AfterID: after, MaxRows: n})
			},
			func(r db.Badge) (time.Time, uuid.UUID) { return r.ChangedAt, r.ID },
			func(r db.Badge) (events.Event, error) { return badgeEvent(badge(r)) }),
		byID(TopicBadgeKeys, []string{"badge_keys"},
			func(ctx context.Context, q *db.Queries, at time.Time, after uuid.UUID, n int32) ([]db.BadgeKey, error) {
				return q.BadgeKeysAfter(ctx, db.BadgeKeysAfterParams{AfterChangedAt: at, AfterID: after, MaxRows: n})
			},
			func(r db.BadgeKey) (time.Time, uuid.UUID) { return r.ChangedAt, r.ID },
			func(r db.BadgeKey) (events.Event, error) { return badgeKeyEvent(badgeKey(r)) }),
	}
}

func AccessSources() []events.Source {
	return []events.Source{
		byID(TopicRoles, []string{"roles"},
			func(ctx context.Context, q *db.Queries, at time.Time, after uuid.UUID, n int32) ([]db.Role, error) {
				return q.RolesAfter(ctx, db.RolesAfterParams{AfterChangedAt: at, AfterID: after, MaxRows: n})
			},
			func(r db.Role) (time.Time, uuid.UUID) { return r.ChangedAt, r.ID },
			func(r db.Role) (events.Event, error) { return RoleEvent(role(r)) }),
		byID(TopicRoleAssignments, []string{"role_assignments"},
			func(ctx context.Context, q *db.Queries, at time.Time, after uuid.UUID, n int32) ([]db.RoleAssignment, error) {
				return q.RoleAssignmentsAfter(ctx, db.RoleAssignmentsAfterParams{AfterChangedAt: at, AfterID: after, MaxRows: n})
			},
			func(r db.RoleAssignment) (time.Time, uuid.UUID) { return r.ChangedAt, r.ID },
			func(r db.RoleAssignment) (events.Event, error) {
				a, err := roleAssignment(r)
				if err != nil {
					return events.Event{}, err
				}
				return RoleAssignmentEvent(a)
			}),
		byID(TopicIdentities, []string{"accounts"},
			func(ctx context.Context, q *db.Queries, at time.Time, after uuid.UUID, n int32) ([]db.IdentitiesAfterRow, error) {
				return q.IdentitiesAfter(ctx, db.IdentitiesAfterParams{AfterChangedAt: at, AfterID: after, MaxRows: n})
			},
			func(r db.IdentitiesAfterRow) (time.Time, uuid.UUID) { return r.ChangedAt, r.PersonID },
			func(r db.IdentitiesAfterRow) (events.Event, error) {
				return identitiesEvent(r.PersonID, r.Subjects, r.IdentitiesVersion, r.Blocked)
			}),
		byID(TopicDevices, []string{"devices"},
			func(ctx context.Context, q *db.Queries, at time.Time, after uuid.UUID, n int32) ([]db.Device, error) {
				return q.DevicesAfter(ctx, db.DevicesAfterParams{AfterChangedAt: at, AfterID: after, MaxRows: n})
			},
			func(r db.Device) (time.Time, uuid.UUID) { return r.ChangedAt, r.ID },
			func(r db.Device) (events.Event, error) { return deviceEvent(device(r)) }),
	}
}

func byID[R any](
	topic string, tables []string,
	list func(ctx context.Context, q *db.Queries, at time.Time, after uuid.UUID, n int32) ([]R, error),
	key func(R) (time.Time, uuid.UUID),
	build func(R) (events.Event, error),
) events.Source {
	page := func(ctx context.Context, tx pgx.Tx, since time.Time, after string, limit int) ([]events.Event, string, error) {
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
		rows, err := list(ctx, db.New(tx), at, from, int32(limit)) //nolint:gosec
		if err != nil {
			return nil, "", err
		}
		return built(rows, func(r R) string { at, id := key(r); return events.Cursor(at, id.String()) }, build)
	}
	return events.Source{Topic: topic, Tables: tables, Page: page}
}

func holidaysPage(ctx context.Context, tx pgx.Tx, since time.Time, after string, limit int) ([]events.Event, string, error) {
	at, k, err := events.ParseCursor(since, after)
	if err != nil {
		return nil, "", err
	}
	var from int32
	if k != "" {
		year, err := strconv.ParseInt(k, 10, 32)
		if err != nil {
			return nil, "", fmt.Errorf("cursor %q: %w", after, err)
		}
		from = int32(year)
	}
	rows, err := db.New(tx).HolidaysAfter(ctx, db.HolidaysAfterParams{AfterChangedAt: at, AfterYear: from, MaxRows: int32(limit)}) //nolint:gosec
	if err != nil {
		return nil, "", err
	}
	return built(rows, func(r db.Holiday) string { return events.Cursor(r.ChangedAt, strconv.Itoa(int(r.Year))) },
		func(r db.Holiday) (events.Event, error) {
			h, err := holidaysFrom(r)
			if err != nil {
				return events.Event{}, err
			}
			return holidaysEvent(h)
		})
}

func built[R any](rows []R, key func(R) string, build func(R) (events.Event, error)) ([]events.Event, string, error) {
	page := make([]events.Event, 0, len(rows))
	last := ""
	for _, r := range rows {
		e, err := build(r)
		if err != nil {
			return nil, "", err
		}
		page = append(page, e)
		last = key(r)
	}
	return page, last, nil
}
