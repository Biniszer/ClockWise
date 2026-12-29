package store

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Biniszer/clockwise/libs/go/infra/events"
	"github.com/Biniszer/clockwise/services/organization/gen/db"
	"github.com/Biniszer/clockwise/services/organization/internal/organization"
)

type RetentionError struct{ Until organization.Date }

func (e *RetentionError) Error() string {
	return fmt.Sprintf("retention period lasts until %s", e.Until)
}

func (s *Store) cutoff() organization.Date {
	return organization.DateOf(s.now().AddDate(-s.retentionYears, 0, 0))
}

func (s *Store) DuePersons(ctx context.Context, page Page) ([]organization.Person, string, error) {
	after, err := afterID(page.Cursor)
	if err != nil {
		return nil, "", err
	}
	rows, err := db.New(s.pool).DuePersons(ctx, db.DuePersonsParams{
		Cutoff: s.cutoff().Time(), AfterID: after, MaxRows: int32(page.Limit + 1), //nolint:gosec
	})
	if err != nil {
		return nil, "", fmt.Errorf("list persons due for deletion: %w", err)
	}
	persons := make([]organization.Person, 0, len(rows))
	for _, r := range rows {
		persons = append(persons, person(r))
	}
	items, cursor := next(persons, page.Limit, func(p organization.Person) string { return encodeCursor(p.ID.String()) })
	return items, cursor, nil
}

func (s *Store) retainedUntil(ctx context.Context, q *db.Queries, row db.PersonAccount) (organization.Date, error) {
	emps, err := q.EmploymentsOfPerson(ctx, row.ID)
	if err != nil {
		return 0, fmt.Errorf("load employments of %s: %w", row.ID, err)
	}
	last := organization.DateOf(row.CreatedAt)
	for i, e := range emps {
		if e.EndDate == nil {
			return organization.Date(math.MaxInt32), nil
		}
		end := organization.DateOf(*e.EndDate)
		if i == 0 || end > last {
			last = end
		}
	}
	return organization.DateOf(last.Time().AddDate(s.retentionYears, 0, 0)), nil
}

func (s *Store) DeletePerson(ctx context.Context, id uuid.UUID, version int64) error {
	return s.inTx(ctx, func(q *db.Queries, _ func(events.Event, error) error) error {
		if _, err := lockPerson(ctx, q, id); err != nil {
			return err
		}
		row, err := q.GetPerson(ctx, id)
		if err != nil {
			return notFound("person", id, err)
		}
		if err := checkVersion(row.Version, version); err != nil {
			return err
		}
		until, err := s.retainedUntil(ctx, q, row)
		if err != nil {
			return err
		}
		if until >= organization.DateOf(s.now()) {
			return &RetentionError{Until: until}
		}
		if err := q.InsertPersonDeletion(ctx, id); err != nil {
			return fmt.Errorf("request deletion of %s: %w", id, err)
		}
		return nil
	})
}

func (s *Store) eachDeletion(ctx context.Context, list func(*db.Queries, context.Context) ([]uuid.UUID, error),
	step func(ctx context.Context, q *db.Queries, publish func(events.Event, error) error, id uuid.UUID) error) error {
	ids, err := list(db.New(s.pool), ctx)
	if err != nil {
		return fmt.Errorf("list requested deletions: %w", err)
	}
	var errs []error
	for _, id := range ids {
		if err := s.inTx(ctx, func(q *db.Queries, publish func(events.Event, error) error) error {
			return step(ctx, q, publish, id)
		}); err != nil {
			errs = append(errs, fmt.Errorf("delete person %s: %w", id, err))
		}
	}
	return errors.Join(errs...)
}

func (s *Store) RevokeDeletedPersons(ctx context.Context) error {
	return s.eachDeletion(ctx, (*db.Queries).DeletionsWithAccess, revokeAccess)
}

func revokeAccess(ctx context.Context, q *db.Queries, publish func(events.Event, error) error, id uuid.UUID) error {
	if _, err := q.LockAccount(ctx, id); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("lock account: %w", err)
	}
	assignments, err := q.AssignmentIDsOfPerson(ctx, id)
	if err != nil {
		return fmt.Errorf("load assignments: %w", err)
	}
	subjects, err := q.SubjectsOfPerson(ctx, id)
	if err != nil {
		return fmt.Errorf("load identities: %w", err)
	}
	for _, step := range []func(context.Context, uuid.UUID) error{
		q.DeleteAuditAboutPerson, q.DeleteAccessRequestsAboutPerson, q.DeleteAssignmentsOfPerson, q.DeleteIdentitiesOfPerson, q.DeleteIdpJobsOfPerson, q.DeleteAccessMailsOfPerson, q.DeleteAccountOfPerson,
	} {
		if err := step(ctx, id); err != nil {
			return err
		}
	}
	for _, a := range assignments {
		if err := publish(roleAssignmentTombstone(a)); err != nil {
			return err
		}
	}
	if err := queueAccountDeletion(ctx, q, id, subjects); err != nil {
		return err
	}
	if len(subjects) == 0 {
		return nil
	}
	return publish(event(TopicIdentities, "identities", id.String(), nil))
}

func queueAccountDeletion(ctx context.Context, q *db.Queries, person uuid.UUID, subjects []string) error {
	for _, sub := range subjects {
		if err := q.InsertDeleteAccountJob(ctx, db.InsertDeleteAccountJobParams{ID: newID(), PersonID: person, Subject: &sub}); err != nil {
			return fmt.Errorf("queue account deletion: %w", err)
		}
	}
	return nil
}

func (s *Store) FinishDeletions(ctx context.Context) error {
	return s.eachDeletion(ctx, (*db.Queries).DeletionsWithoutAccess, erase)
}

func erase(ctx context.Context, q *db.Queries, publish func(events.Event, error) error, id uuid.UUID) error {
	if _, err := q.LockPerson(ctx, id); err != nil {
		return fmt.Errorf("lock person: %w", err)
	}
	emps, err := q.EmploymentIDsOfPerson(ctx, id)
	if err != nil {
		return fmt.Errorf("load employments: %w", err)
	}
	badges, err := q.BadgeIDsOfPerson(ctx, id)
	if err != nil {
		return fmt.Errorf("load badges: %w", err)
	}
	for _, step := range []func(context.Context, uuid.UUID) error{q.DeleteEmploymentsOfPerson, q.DeleteBadgesOfPerson, q.DeletePerson} {
		if err := step(ctx, id); err != nil {
			return err
		}
	}
	for _, b := range badges {
		if err := publish(event(TopicBadges, "badge", b.String(), nil)); err != nil {
			return err
		}
	}
	for _, e := range emps {
		if err := publish(event(TopicEmployments, "employment", e.String(), nil)); err != nil {
			return err
		}
	}
	return publish(event(TopicPersons, "person", id.String(), nil))
}
