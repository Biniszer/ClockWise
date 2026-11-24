package store

import (
	"context"
	"fmt"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Biniszer/clockwise/libs/go/infra/events"
	"github.com/Biniszer/clockwise/services/organization/gen/db"
)

func Sources() []events.Source {
	return []events.Source{
		byID(TopicPersons, []string{"persons"},
			func(ctx context.Context, q *db.Queries, after uuid.UUID, n int32) ([]db.Person, error) {
				return q.PersonsAfter(ctx, db.PersonsAfterParams{AfterID: after, MaxRows: n})
			},
			func(r db.Person) uuid.UUID { return r.ID },
			func(r db.Person) (events.Event, error) { return personEvent(person(r)) }),
		byID(TopicEmployments, []string{"employments"},
			func(ctx context.Context, q *db.Queries, after uuid.UUID, n int32) ([]db.Employment, error) {
				return q.EmploymentsAfter(ctx, db.EmploymentsAfterParams{AfterID: after, MaxRows: n})
			},
			func(r db.Employment) uuid.UUID { return r.ID },
			func(r db.Employment) (events.Event, error) {
				e, err := employment(r)
				if err != nil {
					return events.Event{}, err
				}
				return employmentEvent(e)
			}),
		byID(TopicDepartments, []string{"departments"},
			func(ctx context.Context, q *db.Queries, after uuid.UUID, n int32) ([]db.Department, error) {
				return q.DepartmentsAfter(ctx, db.DepartmentsAfterParams{AfterID: after, MaxRows: n})
			},
			func(r db.Department) uuid.UUID { return r.ID },
			func(r db.Department) (events.Event, error) {
				d, err := department(r)
				if err != nil {
					return events.Event{}, err
				}
				return departmentEvent(d)
			}),
		byID(TopicRoles, []string{"roles"},
			func(ctx context.Context, q *db.Queries, after uuid.UUID, n int32) ([]db.Role, error) {
				return q.RolesAfter(ctx, db.RolesAfterParams{AfterID: after, MaxRows: n})
			},
			func(r db.Role) uuid.UUID { return r.ID },
			func(r db.Role) (events.Event, error) { return RoleEvent(role(r)) }),
		byID(TopicRoleAssignments, []string{"role_assignments"},
			func(ctx context.Context, q *db.Queries, after uuid.UUID, n int32) ([]db.RoleAssignment, error) {
				return q.RoleAssignmentsAfter(ctx, db.RoleAssignmentsAfterParams{AfterID: after, MaxRows: n})
			},
			func(r db.RoleAssignment) uuid.UUID { return r.ID },
			func(r db.RoleAssignment) (events.Event, error) {
				a, err := roleAssignment(r)
				if err != nil {
					return events.Event{}, err
				}
				return roleAssignmentEvent(a)
			}),
		{Topic: TopicHolidays, Tables: []string{"holidays"}, Page: holidaysPage},
		byID(TopicIdentities, []string{"identities"},
			func(ctx context.Context, q *db.Queries, after uuid.UUID, n int32) ([]db.IdentitiesAfterRow, error) {
				return q.IdentitiesAfter(ctx, db.IdentitiesAfterParams{AfterID: after, MaxRows: n})
			},
			func(r db.IdentitiesAfterRow) uuid.UUID { return r.ID },
			func(r db.IdentitiesAfterRow) (events.Event, error) {
				return identitiesEvent(r.ID, r.Subjects, r.IdentitiesVersion)
			}),
		byID(TopicBadges, []string{"badges"},
			func(ctx context.Context, q *db.Queries, after uuid.UUID, n int32) ([]db.Badge, error) {
				return q.BadgesAfter(ctx, db.BadgesAfterParams{AfterID: after, MaxRows: n})
			},
			func(r db.Badge) uuid.UUID { return r.ID },
			func(r db.Badge) (events.Event, error) { return badgeEvent(badge(r)) }),
		byID(TopicBadgeKeys, []string{"badge_keys"},
			func(ctx context.Context, q *db.Queries, after uuid.UUID, n int32) ([]db.BadgeKey, error) {
				return q.BadgeKeysAfter(ctx, db.BadgeKeysAfterParams{AfterID: after, MaxRows: n})
			},
			func(r db.BadgeKey) uuid.UUID { return r.ID },
			func(r db.BadgeKey) (events.Event, error) { return badgeKeyEvent(badgeKey(r)) }),
		byID(TopicDevices, []string{"devices"},
			func(ctx context.Context, q *db.Queries, after uuid.UUID, n int32) ([]db.Device, error) {
				return q.DevicesAfter(ctx, db.DevicesAfterParams{AfterID: after, MaxRows: n})
			},
			func(r db.Device) uuid.UUID { return r.ID },
			func(r db.Device) (events.Event, error) { return deviceEvent(device(r)) }),
	}
}

func byID[R any](
	topic string, tables []string,
	list func(ctx context.Context, q *db.Queries, after uuid.UUID, n int32) ([]R, error),
	id func(R) uuid.UUID,
	build func(R) (events.Event, error),
) events.Source {
	page := func(ctx context.Context, tx pgx.Tx, after string, limit int) ([]events.Event, string, error) {
		from := uuid.Nil
		if after != "" {
			parsed, err := uuid.Parse(after)
			if err != nil {
				return nil, "", fmt.Errorf("cursor %q: %w", after, err)
			}
			from = parsed
		}
		rows, err := list(ctx, db.New(tx), from, int32(limit)) //nolint:gosec
		if err != nil {
			return nil, "", err
		}
		return built(rows, func(r R) string { return id(r).String() }, build)
	}
	return events.Source{Topic: topic, Tables: tables, Page: page}
}

func holidaysPage(ctx context.Context, tx pgx.Tx, after string, limit int) ([]events.Event, string, error) {
	var from int32
	if after != "" {
		year, err := strconv.ParseInt(after, 10, 32)
		if err != nil {
			return nil, "", fmt.Errorf("cursor %q: %w", after, err)
		}
		from = int32(year)
	}
	rows, err := db.New(tx).HolidaysAfter(ctx, db.HolidaysAfterParams{AfterYear: from, MaxRows: int32(limit)}) //nolint:gosec
	if err != nil {
		return nil, "", err
	}
	return built(rows, func(r db.Holiday) string { return strconv.Itoa(int(r.Year)) }, func(r db.Holiday) (events.Event, error) {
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
