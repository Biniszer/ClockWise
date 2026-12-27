package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Biniszer/clockwise/libs/go/infra/auth"
	"github.com/Biniszer/clockwise/libs/go/infra/events"
	"github.com/Biniszer/clockwise/services/organization/gen/db"
	"github.com/Biniszer/clockwise/services/organization/internal/organization"
)

const (
	ConfirmationTTL = 5 * time.Minute
	ApprovalTTL     = 24 * time.Hour
)

var (
	AdministratorPermissions = []string{"role_assignment.manage", "role.manage"}
	PrivilegedPermissions    = append([]string{"person.manage"}, AdministratorPermissions...)
)

type RequestStatus string

const (
	RequestAwaitingConfirmation RequestStatus = "awaiting_confirmation"
	RequestAwaitingApproval     RequestStatus = "awaiting_approval"
	RequestDone                 RequestStatus = "done"
	RequestFailed               RequestStatus = "failed"
	RequestRejected             RequestStatus = "rejected"
	RequestWithdrawn            RequestStatus = "withdrawn"
	RequestExpired              RequestStatus = "expired"
)

type Call struct {
	Method  string
	Path    string
	IfMatch *string
	Body    []byte
}

type Confirmation struct {
	Request  uuid.UUID
	Approver *uuid.UUID
}

type change struct {
	target        uuid.UUID
	subject       *uuid.UUID
	before, after []byte
}

type Operation struct {
	Name            string
	SecondPerson    bool
	SubjectExcluded bool
	Call            Call
	Confirmation    *Confirmation

	changes []change
	former  []db.MailRecipientsRow
}

func (o *Operation) approver() *uuid.UUID {
	if o.Confirmation == nil {
		return nil
	}
	return o.Confirmation.Approver
}

func (o *Operation) summary() (change, error) {
	if len(o.changes) == 1 {
		return o.changes[0], nil
	}
	after, err := json.Marshal(map[string]int{"count": len(o.changes)})
	return change{after: after}, err
}

type operationKey struct{}

func WithOperation(ctx context.Context, op Operation) context.Context {
	return context.WithValue(ctx, operationKey{}, &op)
}

func sensitive(ctx context.Context) *Operation {
	op, _ := ctx.Value(operationKey{}).(*Operation)
	return op
}

type AccessRequest struct {
	ID              uuid.UUID
	Operation       string
	Status          RequestStatus
	ActorID         uuid.UUID
	ApproverID      *uuid.UUID
	SubjectID       *uuid.UUID
	SubjectExcluded bool
	TargetID        *uuid.UUID
	Before, After   json.RawMessage
	CreatedAt       time.Time
	ExpiresAt       time.Time
	SettledAt       *time.Time
	Call            Call
}

func accessRequest(r db.AccessRequest) AccessRequest {
	return AccessRequest{
		ID: r.ID, Operation: r.Operation, Status: RequestStatus(r.Status), ActorID: r.ActorPersonID, ApproverID: r.ApproverPersonID,
		SubjectID: r.SubjectPersonID, SubjectExcluded: r.SubjectExcluded, TargetID: r.TargetID, Before: r.Before, After: r.After,
		CreatedAt: r.CreatedAt, ExpiresAt: r.ExpiresAt, SettledAt: r.SettledAt,
		Call: Call{Method: r.Method, Path: r.Path, IfMatch: r.IfMatch, Body: r.Body},
	}
}

type PendingError struct {
	Request        AccessRequest
	Nonce          string
	NonceExpiresAt time.Time
}

func (e *PendingError) Error() string { return "access request " + string(e.Request.Status) }

func (s *Store) inConfirmedTx(ctx context.Context, op *Operation, fn func(q *db.Queries, publish func(events.Event, error) error) error) error {
	actor, ok := auth.Person(ctx)
	if !ok {
		return errors.New("a sensitive operation needs an actor")
	}
	var pending *PendingError
	err := s.inTxWith(ctx, func(tx pgx.Tx) error {
		q := db.New(tx)
		second := false
		if op.Confirmation != nil {
			row, err := q.LockAccessRequest(ctx, op.Confirmation.Request)
			if err != nil {
				return notFound("access request", op.Confirmation.Request, err)
			}
			if row.SettledAt != nil {
				return organization.ErrRequestClosed
			}
			administrators, err := q.CountActiveAdministrators(ctx, AdministratorPermissions)
			if err != nil {
				return fmt.Errorf("count administrators: %w", err)
			}
			second = op.SecondPerson && op.Confirmation.Approver == nil && administrators > 1
		}
		without, err := q.AdministratorsWithoutEmail(ctx, AdministratorPermissions)
		if err != nil {
			return fmt.Errorf("administrators without email: %w", err)
		}
		attempt, err := tx.Begin(ctx)
		if err != nil {
			return fmt.Errorf("begin attempt: %w", err)
		}
		op.changes, op.former = nil, nil
		if err := fn(db.New(attempt), func(e events.Event, err error) error {
			if err != nil {
				return err
			}
			return enqueue(ctx, attempt, e)
		}); err != nil {
			return err
		}
		if left, err := db.New(attempt).AdministratorsWithoutEmail(ctx, AdministratorPermissions); err != nil {
			return fmt.Errorf("administrators without email: %w", err)
		} else if left > without {
			return organization.ErrAdministratorEmail
		}
		undo := func() error {
			if err := attempt.Rollback(ctx); err != nil {
				return fmt.Errorf("undo attempt: %w", err)
			}
			return nil
		}
		if len(op.changes) == 0 && op.Confirmation == nil {
			return undo()
		}
		if op.Confirmation == nil {
			if err := undo(); err != nil {
				return err
			}
			pending, err = s.submit(ctx, q, op, actor)
			return err
		}
		if second {
			if err := undo(); err != nil {
				return err
			}
			pending, err = s.awaitApproval(ctx, q, op.Confirmation.Request)
			return err
		}
		if err := attempt.Commit(ctx); err != nil {
			return fmt.Errorf("commit attempt: %w", err)
		}
		if err := s.settle(ctx, q, op.Confirmation.Request, RequestDone, op.Confirmation.Approver); err != nil {
			return err
		}
		row, err := q.GetAccessRequest(ctx, op.Confirmation.Request)
		if err != nil {
			return notFound("access request", op.Confirmation.Request, err)
		}
		n := requestNotice(accessRequest(row))
		n.former = op.former
		if len(op.changes) > 1 {
			n.subjects = nil
			for _, c := range op.changes {
				if c.subject != nil {
					n.subjects = append(n.subjects, *c.subject)
				}
			}
		}
		return s.notify(ctx, q, n)
	})
	if err != nil {
		return err
	}
	if pending != nil {
		return pending
	}
	return nil
}

func (s *Store) submit(ctx context.Context, q *db.Queries, op *Operation, actor uuid.UUID) (*PendingError, error) {
	c, err := op.summary()
	if err != nil {
		return nil, fmt.Errorf("encode access request: %w", err)
	}
	var target *uuid.UUID
	if c.target != uuid.Nil {
		target = &c.target
	}
	now := s.now().UTC()
	in := db.InsertAccessRequestParams{
		ID: newID(), Operation: op.Name, ActorPersonID: actor, SubjectPersonID: c.subject, SubjectExcluded: op.SubjectExcluded,
		TargetID: target, Before: c.before, After: c.after,
		Method: op.Call.Method, Path: op.Call.Path, IfMatch: op.Call.IfMatch, Body: op.Call.Body,
		CreatedAt: now, ExpiresAt: now.Add(ConfirmationTTL),
	}
	if err := q.InsertAccessRequest(ctx, in); err != nil {
		return nil, fmt.Errorf("insert access request: %w", err)
	}
	return s.challenge(ctx, q, in.ID, actor)
}

func (s *Store) challenge(ctx context.Context, q *db.Queries, id, person uuid.UUID) (*PendingError, error) {
	row, err := q.GetAccessRequest(ctx, id)
	if err != nil {
		return nil, notFound("access request", id, err)
	}
	nonce, now := rand.Text()+rand.Text(), s.now().UTC()
	expires := now.Add(ConfirmationTTL)
	if row.ExpiresAt.Before(expires) {
		expires = row.ExpiresAt
	}
	if err := q.InsertAccessConfirmation(ctx, db.InsertAccessConfirmationParams{
		NonceHash: nonceHash(nonce), RequestID: id, PersonID: person, CreatedAt: now, ExpiresAt: expires,
	}); err != nil {
		return nil, fmt.Errorf("insert confirmation: %w", err)
	}
	return &PendingError{Request: accessRequest(row), Nonce: nonce, NonceExpiresAt: expires}, nil
}

func nonceHash(nonce string) []byte {
	h := sha256.Sum256([]byte(nonce))
	return h[:]
}

func (s *Store) awaitApproval(ctx context.Context, q *db.Queries, id uuid.UUID) (*PendingError, error) {
	if err := q.AwaitApproval(ctx, db.AwaitApprovalParams{ID: id, ExpiresAt: s.now().UTC().Add(ApprovalTTL)}); err != nil {
		return nil, fmt.Errorf("await approval: %w", err)
	}
	row, err := q.GetAccessRequest(ctx, id)
	if err != nil {
		return nil, notFound("access request", id, err)
	}
	r := accessRequest(row)
	if err := s.notify(ctx, q, requestNotice(r)); err != nil {
		return nil, err
	}
	return &PendingError{Request: r}, auditRequest(ctx, q, r, string(r.Status), "")
}

func auditRequest(ctx context.Context, q *db.Queries, r AccessRequest, outcome, reason string) error {
	after := map[string]any{"operation": r.Operation, "outcome": outcome}
	if reason != "" {
		after["reason"] = reason
	}
	return audit(ctx, q, "request", r.ID, r.SubjectID, nil, after)
}

func (s *Store) settle(ctx context.Context, q *db.Queries, id uuid.UUID, status RequestStatus, approver *uuid.UUID) error {
	now := s.now().UTC()
	if err := q.SettleAccessRequest(ctx, db.SettleAccessRequestParams{ID: id, Status: string(status), ApproverPersonID: approver, SettledAt: &now}); err != nil {
		return fmt.Errorf("settle access request: %w", err)
	}
	return nil
}

func (s *Store) Administrator(ctx context.Context, person uuid.UUID) (bool, error) {
	return s.holds(ctx, person, AdministratorPermissions)
}

func (s *Store) Privileged(ctx context.Context, person uuid.UUID) (bool, error) {
	return s.holds(ctx, person, PrivilegedPermissions)
}

func (s *Store) holds(ctx context.Context, person uuid.UUID, permissions []string) (bool, error) {
	ok, err := db.New(s.pool).HoldsOrganizationWide(ctx, db.HoldsOrganizationWideParams{PersonID: person, Permissions: permissions})
	if err != nil {
		return false, fmt.Errorf("check permissions of %s: %w", person, err)
	}
	return ok, nil
}

func (a Access) Administrator() bool {
	return a.Organization(AdministratorPermissions[0]) || a.Organization(AdministratorPermissions[1])
}

func (a Access) mayApprove(r AccessRequest) error {
	switch {
	case !a.Administrator():
		return organization.ErrNotFound
	case r.ActorID == a.Actor,
		r.SubjectExcluded && r.SubjectID != nil && *r.SubjectID == a.Actor,
		r.SubjectExcluded && r.TargetID != nil && a.HoldsRole(*r.TargetID):
		return organization.ErrOwnRequest
	}
	return nil
}

func (s *Store) open(r AccessRequest, status RequestStatus) error {
	if r.Status != status || !s.now().Before(r.ExpiresAt) {
		return organization.ErrRequestClosed
	}
	return nil
}

func (s *Store) lockRequest(ctx context.Context, q *db.Queries, id uuid.UUID, status RequestStatus) (AccessRequest, error) {
	row, err := q.LockAccessRequest(ctx, id)
	if err != nil {
		return AccessRequest{}, notFound("access request", id, err)
	}
	r := accessRequest(row)
	return r, s.open(r, status)
}

func (s *Store) ChallengeApproval(ctx context.Context, a Access, id uuid.UUID) (*PendingError, error) {
	var out *PendingError
	err := s.inTx(ctx, func(q *db.Queries, _ func(events.Event, error) error) error {
		r, err := s.lockRequest(ctx, q, id, RequestAwaitingApproval)
		if err != nil {
			return err
		}
		if err := a.mayApprove(r); err != nil {
			return err
		}
		out, err = s.challenge(ctx, q, id, a.Actor)
		return err
	})
	return out, err
}

func (s *Store) Close(ctx context.Context, a Access, id uuid.UUID, status RequestStatus) (AccessRequest, error) {
	var r AccessRequest
	err := s.inTx(ctx, func(q *db.Queries, _ func(events.Event, error) error) error {
		var err error
		r, err = s.lockRequest(ctx, q, id, RequestAwaitingApproval)
		if err != nil {
			return err
		}
		var approver *uuid.UUID
		if status == RequestWithdrawn {
			if r.ActorID != a.Actor {
				return organization.ErrNotFound
			}
		} else {
			if err := a.mayApprove(r); err != nil {
				return err
			}
			approver = &a.Actor
		}
		if err := s.settle(ctx, q, id, status, approver); err != nil {
			return err
		}
		if err := auditRequest(ctx, q, r, string(status), ""); err != nil {
			return err
		}
		row, err := q.GetAccessRequest(ctx, id)
		if err != nil {
			return notFound("access request", id, err)
		}
		r = accessRequest(row)
		return s.notify(ctx, q, requestNotice(r))
	})
	return r, err
}

func (s *Store) Confirm(ctx context.Context, a Access, id uuid.UUID, nonce string, verify func(ctx context.Context, since time.Time) error) (AccessRequest, error) {
	q := db.New(s.pool)
	row, err := q.GetAccessRequest(ctx, id)
	if err != nil {
		return AccessRequest{}, notFound("access request", id, err)
	}
	r := accessRequest(row)
	refuse := func(reason string) (AccessRequest, error) {
		return AccessRequest{}, errors.Join(organization.ErrConfirmation, auditRequest(ctx, q, r, "refused", reason))
	}
	hash := nonceHash(nonce)
	c, err := q.GetAccessConfirmation(ctx, db.GetAccessConfirmationParams{NonceHash: hash, RequestID: id, PersonID: a.Actor})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if r.ActorID != a.Actor && !a.Administrator() {
			return AccessRequest{}, organization.ErrNotFound
		}
		return refuse("nonce")
	case err != nil:
		return AccessRequest{}, fmt.Errorf("load confirmation: %w", err)
	case !s.now().Before(c.ExpiresAt):
		return refuse("expired")
	}
	status := RequestAwaitingConfirmation
	if r.ActorID != a.Actor {
		status = RequestAwaitingApproval
		if err := a.mayApprove(r); err != nil {
			return AccessRequest{}, err
		}
		author, err := q.GetPerson(ctx, r.ActorID)
		if err != nil {
			return AccessRequest{}, notFound("person", r.ActorID, err)
		}
		if organization.AccountState(author.AccountState) == organization.AccountBlocked {
			return refuse("author_blocked")
		}
	}
	if err := s.open(r, status); err != nil {
		return AccessRequest{}, err
	}
	if err := verify(ctx, c.CreatedAt); errors.Is(err, organization.ErrConfirmation) {
		return refuse("login")
	} else if err != nil {
		return AccessRequest{}, err
	}
	used, err := q.UseAccessConfirmation(ctx, hash)
	if err != nil {
		return AccessRequest{}, fmt.Errorf("use confirmation: %w", err)
	}
	if used == 0 {
		return refuse("nonce")
	}
	return r, nil
}

func (s *Store) FailRequest(ctx context.Context, id uuid.UUID, approver *uuid.UUID, reason string) error {
	return s.inTx(ctx, func(q *db.Queries, _ func(events.Event, error) error) error {
		row, err := q.LockAccessRequest(ctx, id)
		if err != nil {
			return notFound("access request", id, err)
		}
		if row.SettledAt != nil {
			return nil
		}
		if err := s.settle(ctx, q, id, RequestFailed, approver); err != nil {
			return err
		}
		return auditRequest(ctx, q, accessRequest(row), string(RequestFailed), reason)
	})
}

func (s *Store) ExpireRequests(ctx context.Context) error {
	return s.inTx(ctx, func(q *db.Queries, _ func(events.Event, error) error) error {
		now := s.now().UTC()
		if err := q.DeleteUnconfirmedAccessRequests(ctx, now); err != nil {
			return fmt.Errorf("drop unconfirmed access requests: %w", err)
		}
		rows, err := q.ExpiredAccessRequests(ctx, now)
		if err != nil {
			return fmt.Errorf("expired access requests: %w", err)
		}
		for _, row := range rows {
			if err := s.settle(ctx, q, row.ID, RequestExpired, nil); err != nil {
				return err
			}
			r := accessRequest(row)
			if err := auditRequest(ctx, q, r, string(RequestExpired), ""); err != nil {
				return err
			}
			r.Status = RequestExpired
			if err := s.notify(ctx, q, requestNotice(r)); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) ListAccessRequests(ctx context.Context, a Access, status *string, page Page) ([]AccessRequest, string, error) {
	before, err := afterID(page.Cursor)
	if err != nil {
		return nil, "", err
	}
	rows, err := db.New(s.pool).ListAccessRequests(ctx, db.ListAccessRequestsParams{
		Everyone: a.Administrator(), Viewer: a.Actor, Status: status, BeforeID: before, MaxRows: int32(page.Limit + 1), //nolint:gosec
	})
	if err != nil {
		return nil, "", fmt.Errorf("list access requests: %w", err)
	}
	all := make([]AccessRequest, 0, len(rows))
	for _, row := range rows {
		all = append(all, accessRequest(row))
	}
	items, cursor := next(all, page.Limit, func(r AccessRequest) string { return encodeCursor(r.ID.String()) })
	return items, cursor, nil
}

func (s *Store) Approvable(a Access, r AccessRequest) bool {
	return s.open(r, RequestAwaitingApproval) == nil && a.mayApprove(r) == nil
}
