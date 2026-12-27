package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/Biniszer/clockwise/libs/go/infra/auth"
	"github.com/Biniszer/clockwise/services/organization/gen/api"
	"github.com/Biniszer/clockwise/services/organization/internal/organization"
	"github.com/Biniszer/clockwise/services/organization/internal/store"
)

type (
	bodyKey   struct{}
	replayKey struct{}
)

func recorded(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, organization.ImportMaxBytes))
		if err != nil {
			badRequest(w, r, err)
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), bodyKey{}, body))
		r.Body = io.NopCloser(bytes.NewReader(body))
		next.ServeHTTP(w, r)
	})
}

func replayed(r *http.Request) bool {
	_, ok := r.Context().Value(replayKey{}).(store.Confirmation)
	return ok
}

func sensitive(r *http.Request, operation api.AccessOperation, options ...func(*store.Operation)) *http.Request {
	op := store.Operation{Name: string(operation), Call: store.Call{Method: r.Method, Path: r.URL.Path}}
	op.Call.Body, _ = r.Context().Value(bodyKey{}).([]byte)
	if h := r.Header.Get("If-Match"); h != "" {
		op.Call.IfMatch = &h
	}
	if c, ok := r.Context().Value(replayKey{}).(store.Confirmation); ok {
		op.Confirmation = &c
	}
	for _, o := range options {
		o(&op)
	}
	return r.WithContext(store.WithOperation(r.Context(), op))
}

func secondPerson(needed bool) func(*store.Operation) {
	return func(o *store.Operation) { o.SecondPerson = needed }
}

func subjectExcluded(o *store.Operation) { o.SubjectExcluded = true }

func administers(permissions []string) bool {
	return slices.ContainsFunc(store.AdministratorPermissions, func(p string) bool { return slices.Contains(permissions, p) })
}

func (a API) roleOperation(r *http.Request, id uuid.UUID, next []string) (*http.Request, error) {
	ro, err := a.store.GetRole(r.Context(), id)
	if err != nil {
		return nil, err
	}
	added := slices.ContainsFunc(next, func(p string) bool { return !slices.Contains(ro.Permissions, p) })
	gains, loses := false, false
	for _, p := range store.AdministratorPermissions {
		before, after := slices.Contains(ro.Permissions, p), slices.Contains(next, p)
		gains, loses = gains || after && !before, loses || before && !after
	}
	switch {
	case gains:
		return sensitive(r, api.AccessOperationRoleUpdate, secondPerson(true), subjectExcluded), nil
	case added || loses:
		return sensitive(r, api.AccessOperationRoleUpdate, secondPerson(loses)), nil
	}
	return r, nil
}

func (a API) assignmentPower(r *http.Request, role uuid.UUID, s organization.Scope) (bool, error) {
	ro, err := a.store.GetRole(r.Context(), role)
	return s.Kind == organization.ScopeOrganization && administers(ro.Permissions), err
}

func (a API) assignmentOperation(r *http.Request, role uuid.UUID, s *organization.Scope) (*http.Request, error) {
	power := false
	if s != nil {
		var err error
		if power, err = a.assignmentPower(r, role, *s); err != nil {
			return nil, err
		}
	}
	return sensitive(r, api.AccessOperationAssignmentCreate, secondPerson(power), subjectExcluded), nil
}

func (a API) scopeOperation(r *http.Request, current organization.RoleAssignment, s organization.Scope) (*http.Request, error) {
	acc, err := a.access(r)
	if err != nil {
		return nil, err
	}
	before, err := a.assignmentPower(r, current.RoleID, current.Scope)
	if err != nil {
		return nil, err
	}
	after, err := a.assignmentPower(r, current.RoleID, s)
	if err != nil {
		return nil, err
	}
	switch {
	case before && !after:
		return sensitive(r, api.AccessOperationAssignmentScope, secondPerson(true)), nil
	case acc.Widens(s, current.Scope):
		return sensitive(r, api.AccessOperationAssignmentScope, secondPerson(after), subjectExcluded), nil
	}
	return r, nil
}

func (a API) removalOperation(r *http.Request, current organization.RoleAssignment) (*http.Request, error) {
	power, err := a.assignmentPower(r, current.RoleID, current.Scope)
	if err != nil || !power {
		return r, err
	}
	return sensitive(r, api.AccessOperationAssignmentDelete, secondPerson(true)), nil
}

func (a API) blockOperation(r *http.Request, person uuid.UUID, blocked bool) (*http.Request, error) {
	if !blocked {
		return sensitive(r, api.AccessOperationAccountUnblock), nil
	}
	administrator, err := a.store.Administrator(r.Context(), person)
	if err != nil || !administrator {
		return r, err
	}
	return sensitive(r, api.AccessOperationAccountBlock, secondPerson(true)), nil
}

func (a API) resetOperation(r *http.Request, person uuid.UUID) (*http.Request, error) {
	if actor, _ := auth.Person(r.Context()); actor == person {
		return nil, organization.ErrOwnAccount
	}
	if err := a.coversAdministrator(r, person); err != nil {
		return nil, err
	}
	privileged, err := a.store.Privileged(r.Context(), person)
	if err != nil {
		return nil, err
	}
	return sensitive(r, api.AccessOperationLoginReset, secondPerson(privileged), subjectExcluded), nil
}

func (a API) coversAdministrator(r *http.Request, person uuid.UUID) error {
	administrator, err := a.store.Administrator(r.Context(), person)
	if err != nil || !administrator {
		return err
	}
	acc, err := a.access(r)
	if err != nil {
		return err
	}
	if !acc.Administrator() {
		return organization.ErrEscalation
	}
	return nil
}

func object(raw json.RawMessage) (*map[string]any, error) {
	if raw == nil {
		return nil, nil
	}
	var m map[string]any
	return &m, json.Unmarshal(raw, &m)
}

func toAccessRequest(x store.AccessRequest, approvable bool) api.AccessRequest {
	before, _ := object(x.Before)
	after, _ := object(x.After)
	return api.AccessRequest{
		Id: x.ID, Operation: api.AccessOperation(x.Operation), Status: api.AccessRequestStatus(x.Status),
		ActorPersonId: x.ActorID, ApproverPersonId: x.ApproverID, SubjectPersonId: x.SubjectID, TargetId: x.TargetID,
		Before: before, After: after, CreatedAt: x.CreatedAt, ExpiresAt: x.ExpiresAt, SettledAt: x.SettledAt, Approvable: approvable,
	}
}

func toChallenge(p *store.PendingError) api.AccessChallenge {
	out := api.AccessChallenge{Request: toAccessRequest(p.Request, false)}
	if p.Nonce != "" {
		out.Nonce, out.NonceExpiresAt = &p.Nonce, &p.NonceExpiresAt
	}
	return out
}

func (a API) ListAccessRequests(w http.ResponseWriter, r *http.Request, params api.ListAccessRequestsParams) {
	acc, err := a.access(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	pg, err := page(params.Limit, params.Cursor)
	if err != nil {
		fail(w, r, err)
		return
	}
	list, cursor, err := a.store.ListAccessRequests(r.Context(), acc, (*string)(params.Status), pg)
	if err != nil {
		fail(w, r, err)
		return
	}
	out := api.AccessRequestPage{Items: make([]api.AccessRequest, 0, len(list)), NextCursor: nextCursor(cursor)}
	for _, x := range list {
		out.Items = append(out.Items, toAccessRequest(x, a.store.Approvable(acc, x)))
	}
	reply(w, http.StatusOK, 0, out)
}

func (a API) GetMailStatus(w http.ResponseWriter, r *http.Request) {
	acc, err := a.access(r)
	if err == nil {
		err = allow(acc.Administrator())
	}
	if err != nil {
		fail(w, r, err)
		return
	}
	s, err := a.store.MailStatus(r.Context())
	if err != nil {
		fail(w, r, err)
		return
	}
	out := api.MailStatus{Enabled: s.Enabled, Waiting: s.Waiting, AdministratorsWithoutEmail: s.AdministratorsWithoutEmail, Failed: make([]api.FailedMail, 0, len(s.Failed))}
	if s.LastError != "" {
		out.LastError = &s.LastError
	}
	for _, f := range s.Failed {
		out.Failed = append(out.Failed, api.FailedMail{PersonId: f.PersonID, Address: f.Address, FailedAt: f.FailedAt, Error: f.Error})
	}
	reply(w, http.StatusOK, 0, out)
}

func (a API) ApproveAccessRequest(w http.ResponseWriter, r *http.Request, id api.Id) {
	acc, err := a.access(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	challenge, err := a.store.ChallengeApproval(r.Context(), acc, id)
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusAccepted, 0, toChallenge(challenge))
}

func (a API) RejectAccessRequest(w http.ResponseWriter, r *http.Request, id api.Id) {
	a.closeRequest(w, r, id, store.RequestRejected)
}

func (a API) WithdrawAccessRequest(w http.ResponseWriter, r *http.Request, id api.Id) {
	a.closeRequest(w, r, id, store.RequestWithdrawn)
}

func (a API) closeRequest(w http.ResponseWriter, r *http.Request, id uuid.UUID, status store.RequestStatus) {
	acc, err := a.access(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	x, err := a.store.Close(r.Context(), acc, id, status)
	if err != nil {
		fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, 0, toAccessRequest(x, false))
}

type outcome struct {
	http.ResponseWriter
	status int
}

func (o *outcome) WriteHeader(status int) {
	o.status = status
	o.ResponseWriter.WriteHeader(status)
}

func (a API) ConfirmAccessRequest(w http.ResponseWriter, r *http.Request, id api.Id) {
	acc, err := a.access(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	var in api.AccessConfirmation
	if err := decode(r, &in); err != nil {
		fail(w, r, err)
		return
	}
	login, err := a.pairing.Logins.Verify(r.Context(), in.IdToken)
	if err != nil {
		slog.WarnContext(r.Context(), "id token refused", "error", err)
		login = auth.Login{}
	}
	x, err := a.store.Confirm(r.Context(), acc, id, login.Nonce, func(ctx context.Context, since time.Time) error {
		return a.freshLogin(ctx, acc.Actor, login, since)
	})
	if err != nil {
		fail(w, r, err)
		return
	}
	c := store.Confirmation{Request: id}
	if x.ActorID != acc.Actor {
		c.Approver = &acc.Actor
	}
	ctx := context.WithValue(auth.WithPerson(r.Context(), x.ActorID), replayKey{}, c)
	replay, err := http.NewRequestWithContext(ctx, x.Call.Method, x.Call.Path, bytes.NewReader(x.Call.Body))
	if err != nil {
		fail(w, r, err)
		return
	}
	if x.Call.IfMatch != nil {
		replay.Header.Set("If-Match", *x.Call.IfMatch)
	}
	o := &outcome{ResponseWriter: w, status: http.StatusOK}
	a.replay.ServeHTTP(o, replay)
	if o.status < http.StatusBadRequest {
		return
	}
	if err := a.store.FailRequest(context.WithoutCancel(r.Context()), id, c.Approver, http.StatusText(o.status)); err != nil {
		slog.ErrorContext(r.Context(), "record failed access request", "error", err)
	}
}

func (a API) freshLogin(ctx context.Context, person uuid.UUID, login auth.Login, since time.Time) error {
	owner, known, err := a.store.PersonBySubject(ctx, login.Subject)
	if err != nil && !errors.Is(err, auth.ErrBlocked) {
		return err
	}
	if err != nil || !known || owner != person || login.Session == "" {
		return organization.ErrConfirmation
	}
	session, err := a.pairing.Provider.Session(ctx, login.Session)
	var refused interface{ Permanent() bool }
	switch {
	case errors.As(err, &refused) && refused.Permanent():
		slog.WarnContext(ctx, "identity provider refused the session", "error", err)
		return organization.ErrConfirmation
	case err != nil:
		return &store.ActivationError{Err: err}
	case session.UserID != login.Subject || !session.StrongSince(since):
		return organization.ErrConfirmation
	}
	return nil
}
