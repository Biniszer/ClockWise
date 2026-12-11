package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/Biniszer/clockwise/libs/go/infra/auth"
	"github.com/Biniszer/clockwise/services/organization/gen/db"
	"github.com/Biniszer/clockwise/services/organization/internal/organization"
)

// Audit of role assignments and role permissions (brief 52, D-021): written in the transaction of the change; the
// actor comes from the request context (none for the CLI bootstrap).
type AuditEntry struct {
	ID              uuid.UUID
	At              time.Time
	ActorPersonID   *uuid.UUID
	Kind            string // assignment | role
	TargetID        uuid.UUID
	SubjectPersonID *uuid.UUID
	Before, After   json.RawMessage
}

func assignmentState(a organization.RoleAssignment) map[string]any {
	return map[string]any{"employmentId": a.EmploymentID, "roleId": a.RoleID, "scope": a.Scope}
}

func roleState(r organization.Role) map[string]any {
	return map[string]any{"name": r.Name, "permissions": r.Permissions}
}

func audit(ctx context.Context, q *db.Queries, kind string, target uuid.UUID, subject *uuid.UUID, before, after any) error {
	encode := func(v any) ([]byte, error) {
		if v == nil {
			return nil, nil
		}
		return json.Marshal(v)
	}
	b, err := encode(before)
	if err != nil {
		return fmt.Errorf("encode audit: %w", err)
	}
	a, err := encode(after)
	if err != nil {
		return fmt.Errorf("encode audit: %w", err)
	}
	var actor *uuid.UUID
	if p, ok := auth.Person(ctx); ok {
		actor = &p
	}
	if err := q.InsertAudit(ctx, db.InsertAuditParams{
		ID: newID(), ActorPersonID: actor, Kind: kind, TargetID: target, SubjectPersonID: subject, Before: b, After: a,
	}); err != nil {
		return fmt.Errorf("insert audit: %w", err)
	}
	return nil
}

// assignmentAudit records a change of an assignment of the employment's person.
func assignmentAudit(ctx context.Context, q *db.Queries, employment, target uuid.UUID, before, after any) error {
	e, err := q.GetEmployment(ctx, employment)
	if err != nil {
		return notFound("employment", employment, err)
	}
	return audit(ctx, q, "assignment", target, &e.PersonID, before, after)
}

// ListAudit pages the audit newest first; person narrows to changes of that person's assignments.
func (s *Store) ListAudit(ctx context.Context, person *uuid.UUID, page Page) ([]AuditEntry, string, error) {
	before, err := afterID(page.Cursor)
	if err != nil {
		return nil, "", err
	}
	rows, err := db.New(s.pool).ListAudit(ctx, db.ListAuditParams{PersonID: person, BeforeID: before, MaxRows: int32(page.Limit + 1)}) //nolint:gosec
	if err != nil {
		return nil, "", fmt.Errorf("list audit: %w", err)
	}
	all := make([]AuditEntry, 0, len(rows))
	for _, r := range rows {
		all = append(all, AuditEntry{
			ID: r.ID, At: r.At, ActorPersonID: r.ActorPersonID, Kind: r.Kind, TargetID: r.TargetID,
			SubjectPersonID: r.SubjectPersonID, Before: r.Before, After: r.After,
		})
	}
	items, cursor := next(all, page.Limit, func(e AuditEntry) string { return encodeCursor(e.ID.String()) })
	return items, cursor, nil
}
