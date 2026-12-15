package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Biniszer/clockwise/libs/go/infra/auth"
	"github.com/Biniszer/clockwise/libs/go/infra/events"
	"github.com/Biniszer/clockwise/services/organization/gen/db"
	"github.com/Biniszer/clockwise/services/organization/internal/idp"
	"github.com/Biniszer/clockwise/services/organization/internal/organization"
)

var AdministratorRole = uuid.MustParse("019a3a00-0000-7000-8000-000000000004")

type IdentityProvider interface {
	CreateUser(ctx context.Context, u idp.NewUser) (string, error)
	ActivationCode(ctx context.Context, userID string, ttl time.Duration) (idp.ActivationCode, error)
	DeleteUser(ctx context.Context, subject string) error
	CreateMachineUser(ctx context.Context, userID, name string) error
	AddMachineKey(ctx context.Context, userID string, publicKeyPEM []byte) (string, error)
	RemoveMachineKey(ctx context.Context, userID, keyID string) error
	DeactivateUser(ctx context.Context, userID string) error
	ReactivateUser(ctx context.Context, userID string) error
	UserState(ctx context.Context, userID string) (idp.UserState, error)
	AuthMethods(ctx context.Context, userID string) ([]string, error)
}

func (s *Store) PersonBySubject(ctx context.Context, subject string) (uuid.UUID, bool, error) {
	row, err := db.New(s.pool).PersonBySubject(ctx, subject)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.UUID{}, false, nil
	}
	if err != nil {
		return uuid.UUID{}, false, fmt.Errorf("resolve subject: %w", err)
	}
	if row.Blocked {
		return row.PersonID, true, auth.ErrBlocked
	}
	return row.PersonID, true, nil
}

func setAccount(ctx context.Context, q *db.Queries, p *organization.Person, state organization.AccountState, reason organization.Opt[string]) error {
	p.Account, p.AccountError, p.Version = state, reason, p.Version+1
	err := q.SetAccountState(ctx, db.SetAccountStateParams{
		ID: p.ID, AccountState: string(state), AccountError: reason.Ptr(), Version: p.Version, Login: p.Login.Ptr(),
	})
	if uniqueViolation(err, "persons_login_key") {
		return organization.ErrLoginTaken
	}
	if err != nil {
		return fmt.Errorf("set account state: %w", err)
	}
	return nil
}

func requestAccount(ctx context.Context, q *db.Queries, p *organization.Person, login string, publish func(events.Event, error) error) error {
	if err := organization.CheckLogin(login); err != nil {
		return err
	}
	if p.Account.HasAccount() {
		if p.Login.Value != login {
			return organization.ErrLoginImmutable
		}
		return nil
	}
	renamed := p.Login.Value != login
	p.Login = organization.Some(login)
	queued, err := q.HasIdpJob(ctx, p.ID)
	if err != nil {
		return fmt.Errorf("check identity job: %w", err)
	}
	if !queued {
		if err := q.InsertIdpJob(ctx, db.InsertIdpJobParams{ID: newID(), PersonID: p.ID}); err != nil {
			return fmt.Errorf("queue identity job: %w", err)
		}
	}
	if p.Account == organization.AccountPending && !renamed {
		return nil
	}
	if err := setAccount(ctx, q, p, organization.AccountPending, organization.Opt[string]{}); err != nil {
		return err
	}
	return publish(personEvent(*p))
}

func (s *Store) RequestAccount(ctx context.Context, id uuid.UUID, version int64, login string) (organization.Person, error) {
	var p organization.Person
	err := s.inTx(ctx, func(q *db.Queries, publish func(events.Event, error) error) error {
		row, err := q.LockPerson(ctx, id)
		if err != nil {
			return notFound("person", id, err)
		}
		if err := checkVersion(row.Version, version); err != nil {
			return err
		}
		p = person(row)
		return requestAccount(ctx, q, &p, login, publish)
	})
	return p, err
}

func retryAt(attempts int32, now time.Time) time.Time {
	delay := time.Hour
	if attempts < 6 {
		delay = time.Duration(1<<attempts) * time.Minute
	}
	return now.Add(delay)
}

func (s *Store) ProcessIdentityJob(ctx context.Context, provider IdentityProvider) (bool, error) {
	processed := false
	err := s.inTx(ctx, func(q *db.Queries, publish func(events.Event, error) error) error {
		job, err := q.ClaimIdpJob(ctx)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("claim identity job: %w", err)
		}
		processed = true
		switch {
		case job.Kind == "delete_account":
			return s.deleteAccount(ctx, q, job, provider)
		case job.Kind == "deactivate_device":
			return s.deactivateDevice(ctx, q, job, provider)
		case job.Kind == "sync_block":
			return s.syncBlock(ctx, q, job, provider, publish)
		case job.PersonID == nil:
			return q.DeleteIdpJob(ctx, job.ID)
		}
		row, err := q.LockPerson(ctx, *job.PersonID)
		if err != nil {
			return notFound("person", *job.PersonID, err)
		}
		p := person(row)
		subject, err := provider.CreateUser(ctx, idp.NewUser{Login: p.Login.Value, FirstName: p.FirstName, LastName: p.LastName, Email: p.Email.Ptr()})
		var refused interface{ Permanent() bool }
		switch {
		case errors.As(err, &refused) && refused.Permanent():
			if err := q.DeleteIdpJob(ctx, job.ID); err != nil {
				return fmt.Errorf("drop identity job: %w", err)
			}
			if err := setAccount(ctx, q, &p, organization.AccountFailed, organization.Some(err.Error())); err != nil {
				return err
			}
			return publish(personEvent(p))
		case err != nil:
			reason := err.Error()
			return q.RetryIdpJob(ctx, db.RetryIdpJobParams{
				ID: job.ID, NextAttemptAt: retryAt(job.Attempts+1, s.now()), LastError: &reason,
			})
		}
		if err := q.DeleteIdpJob(ctx, job.ID); err != nil {
			return fmt.Errorf("drop identity job: %w", err)
		}
		if err := setAccount(ctx, q, &p, organization.AccountInvited, organization.Opt[string]{}); err != nil {
			return err
		}
		if err := publish(personEvent(p)); err != nil {
			return err
		}
		return addIdentity(ctx, q, publish, p.ID, subject)
	})
	return processed, err
}

func addIdentity(ctx context.Context, q *db.Queries, publish func(events.Event, error) error, person uuid.UUID, subject string) error {
	if err := q.InsertIdentity(ctx, db.InsertIdentityParams{Subject: subject, PersonID: person}); err != nil {
		return fmt.Errorf("store identity: %w", err)
	}
	return publishIdentities(ctx, q, publish, person)
}

func publishIdentities(ctx context.Context, q *db.Queries, publish func(events.Event, error) error, person uuid.UUID) error {
	version, err := q.BumpIdentitiesVersion(ctx, person)
	if err != nil {
		return fmt.Errorf("bump identities: %w", err)
	}
	subjects, err := q.SubjectsOfPerson(ctx, person)
	if err != nil {
		return fmt.Errorf("load identities: %w", err)
	}
	row, err := q.GetPerson(ctx, person)
	if err != nil {
		return fmt.Errorf("load person: %w", err)
	}
	blocked := organization.AccountState(row.AccountState) == organization.AccountBlocked
	return publish(identitiesEvent(person, subjects, version, blocked))
}

func (s *Store) AddIdentity(ctx context.Context, person uuid.UUID, subject string) error {
	return s.inTx(ctx, func(q *db.Queries, publish func(events.Event, error) error) error {
		if _, err := q.LockPerson(ctx, person); err != nil {
			return notFound("person", person, err)
		}
		return addIdentity(ctx, q, publish, person, subject)
	})
}

type BootstrapInput struct {
	Login     string
	FirstName string
	LastName  string
	Email     string
}

func (s *Store) Bootstrap(ctx context.Context, in BootstrapInput) (organization.Person, error) {
	data, err := organization.CheckPersonData(organization.PersonData{
		FirstName: in.FirstName, LastName: in.LastName, Email: organization.OptOf(nonEmpty(in.Email)),
	})
	if err != nil {
		return organization.Person{}, err
	}
	today := organization.DateOf(s.now())
	p := organization.Person{ID: newID(), PersonData: data, Account: organization.AccountNone, Version: 1}
	err = s.inTx(ctx, func(q *db.Queries, publish func(events.Event, error) error) error {
		if err := q.LockDepartmentTree(ctx); err != nil {
			return fmt.Errorf("lock department tree: %w", err)
		}
		exists, err := q.AdministratorExists(ctx)
		if err != nil {
			return fmt.Errorf("check administrators: %w", err)
		}
		if exists {
			return organization.ErrAdministratorExists
		}
		root, err := rootOn(ctx, q, today)
		if err != nil {
			return err
		}
		if err := q.InsertPerson(ctx, db.InsertPersonParams{
			ID: p.ID, FirstName: p.FirstName, LastName: p.LastName, Email: p.Email.Ptr(), Version: p.Version,
		}); err != nil {
			return fmt.Errorf("insert person: %w", err)
		}
		if err := publish(personEvent(p)); err != nil {
			return err
		}
		e, err := organization.NewEmployment(newID(), p.ID, today, organization.Opt[organization.Date]{}, root,
			organization.Fte{Fraction: organization.Fraction{Numerator: 1, Denominator: 1}}, organization.DefaultNorm, organization.Opt[int]{})
		if err != nil {
			return err
		}
		axes, err := json.Marshal(e.Axes)
		if err != nil {
			return fmt.Errorf("encode employment: %w", err)
		}
		if err := q.InsertEmployment(ctx, db.InsertEmploymentParams{
			ID: e.ID, PersonID: p.ID, StartDate: e.Start.Time(), Axes: axes, Version: e.Version,
		}); err != nil {
			return fmt.Errorf("insert employment: %w", err)
		}
		if err := publish(employmentEvent(e)); err != nil {
			return err
		}
		a := organization.RoleAssignment{
			ID: newID(), EmploymentID: e.ID, RoleID: AdministratorRole, Version: 1,
			Scope: organization.Scope{Kind: organization.ScopeOrganization},
		}
		scope, err := json.Marshal(a.Scope)
		if err != nil {
			return fmt.Errorf("encode scope: %w", err)
		}
		if err := q.InsertRoleAssignment(ctx, db.InsertRoleAssignmentParams{
			ID: a.ID, EmploymentID: e.ID, RoleID: a.RoleID, Scope: scope, Version: a.Version,
		}); err != nil {
			return fmt.Errorf("insert role assignment: %w", err)
		}
		if err := publish(roleAssignmentEvent(a)); err != nil {
			return err
		}
		return requestAccount(ctx, q, &p, in.Login, publish)
	})
	return p, err
}

func rootOn(ctx context.Context, q *db.Queries, day organization.Date) (uuid.UUID, error) {
	all, err := allDepartments(ctx, q)
	if err != nil {
		return uuid.UUID{}, err
	}
	for _, d := range all {
		if parent, ok := d.Axes.Parent.At(day); ok && !parent.Valid {
			return d.ID, nil
		}
	}
	return uuid.UUID{}, organization.ErrNoRootDepartment
}

func (s *Store) deleteAccount(ctx context.Context, q *db.Queries, job db.IdpJob, provider IdentityProvider) error {
	return s.subjectJob(ctx, q, job, "account deletion", provider.DeleteUser)
}

func (s *Store) deactivateDevice(ctx context.Context, q *db.Queries, job db.IdpJob, provider IdentityProvider) error {
	return s.subjectJob(ctx, q, job, "device deactivation", provider.DeactivateUser)
}

func (s *Store) subjectJob(ctx context.Context, q *db.Queries, job db.IdpJob, what string, call func(context.Context, string) error) error {
	if job.Subject == nil {
		return q.DeleteIdpJob(ctx, job.ID)
	}
	err := call(ctx, *job.Subject)
	var refused interface{ Permanent() bool }
	switch {
	case errors.As(err, &refused) && refused.Permanent():
		slog.ErrorContext(ctx, "identity provider refused "+what, "subject", *job.Subject, "error", err)
	case err != nil:
		reason := err.Error()
		return q.RetryIdpJob(ctx, db.RetryIdpJobParams{ID: job.ID, NextAttemptAt: retryAt(job.Attempts+1, s.now()), LastError: &reason})
	}
	return q.DeleteIdpJob(ctx, job.ID)
}

const ActivationCodeTTL = 7 * 24 * time.Hour

type ActivationError struct{ Err error }

func (e *ActivationError) Error() string { return "activation code: " + e.Err.Error() }

func (e *ActivationError) Unwrap() error { return e.Err }

func (s *Store) ActivationCode(ctx context.Context, id uuid.UUID, provider IdentityProvider) (idp.ActivationCode, error) {
	q := db.New(s.pool)
	row, err := q.GetPerson(ctx, id)
	if err != nil {
		return idp.ActivationCode{}, notFound("person", id, err)
	}
	if organization.AccountState(row.AccountState) != organization.AccountInvited {
		return idp.ActivationCode{}, organization.ErrAccountNotReady
	}
	subjects, err := q.SubjectsOfPerson(ctx, id)
	if err != nil {
		return idp.ActivationCode{}, fmt.Errorf("load identities: %w", err)
	}
	if len(subjects) != 1 {
		return idp.ActivationCode{}, organization.ErrAccountNotReady
	}
	code, err := provider.ActivationCode(ctx, subjects[0], ActivationCodeTTL)
	if err != nil {
		return idp.ActivationCode{}, &ActivationError{Err: err}
	}
	return code, nil
}

type Me struct {
	Person      organization.Person
	Permissions []string
}

func (s *Store) Me(ctx context.Context, a Access) (Me, error) {
	row, err := db.New(s.pool).GetPerson(ctx, a.Actor)
	if err != nil {
		return Me{}, notFound("person", a.Actor, err)
	}
	return Me{Person: person(row), Permissions: a.Permissions()}, nil
}

func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// SetAccountBlocked blocks or unblocks the account of a person. Blocking takes effect at once in every service
// holding a copy of identities; the identity provider follows through a sync_block job.
func (s *Store) SetAccountBlocked(ctx context.Context, id uuid.UUID, blocked bool) (organization.Person, bool, error) {
	var p organization.Person
	changed := false
	err := s.inTx(ctx, func(q *db.Queries, publish func(events.Event, error) error) error {
		row, err := q.LockPerson(ctx, id)
		if err != nil {
			return notFound("person", id, err)
		}
		p = person(row)
		next := organization.AccountInvited // unblocked: the job or the poller promotes it to active
		switch {
		case blocked && p.Account == organization.AccountBlocked, !blocked && p.Account != organization.AccountBlocked:
			return nil
		case blocked && !p.Account.HasAccount():
			return organization.ErrAccountNotReady
		case blocked:
			next = organization.AccountBlocked
		}
		changed = true
		if err := setAccount(ctx, q, &p, next, organization.Opt[string]{}); err != nil {
			return err
		}
		if err := publish(personEvent(p)); err != nil {
			return err
		}
		if err := publishIdentities(ctx, q, publish, p.ID); err != nil {
			return err
		}
		queued, err := q.HasSyncBlockJob(ctx, p.ID)
		if err != nil {
			return fmt.Errorf("check identity job: %w", err)
		}
		if queued {
			return nil
		}
		if err := q.InsertSyncBlockJob(ctx, db.InsertSyncBlockJobParams{ID: newID(), PersonID: p.ID}); err != nil {
			return fmt.Errorf("queue identity job: %w", err)
		}
		return nil
	})
	return p, changed, err
}

// syncBlock brings the identity provider in line with the current block state of the person (the job does not say
// which way, so a block followed by an unblock never leaves the user deactivated).
func (s *Store) syncBlock(ctx context.Context, q *db.Queries, job db.IdpJob, provider IdentityProvider, publish func(events.Event, error) error) error {
	if job.PersonID == nil {
		return q.DeleteIdpJob(ctx, job.ID)
	}
	row, err := q.LockPerson(ctx, *job.PersonID)
	if errors.Is(err, pgx.ErrNoRows) {
		return q.DeleteIdpJob(ctx, job.ID)
	}
	if err != nil {
		return fmt.Errorf("lock person: %w", err)
	}
	p := person(row)
	subjects, err := q.SubjectsOfPerson(ctx, p.ID)
	if err != nil {
		return fmt.Errorf("load identities: %w", err)
	}
	active := false
	for _, subject := range subjects {
		activated, err := syncSubject(ctx, provider, subject, p.Account == organization.AccountBlocked)
		var refused interface{ Permanent() bool }
		switch {
		case errors.As(err, &refused) && refused.Permanent():
			slog.ErrorContext(ctx, "identity provider refused block sync", "subject", subject, "error", err)
		case err != nil:
			reason := err.Error()
			return q.RetryIdpJob(ctx, db.RetryIdpJobParams{ID: job.ID, NextAttemptAt: retryAt(job.Attempts+1, s.now()), LastError: &reason})
		}
		active = active || activated
	}
	if err := q.DeleteIdpJob(ctx, job.ID); err != nil {
		return fmt.Errorf("drop identity job: %w", err)
	}
	if !active || p.Account != organization.AccountInvited {
		return nil
	}
	if err := setAccount(ctx, q, &p, organization.AccountActive, organization.Opt[string]{}); err != nil {
		return err
	}
	return publish(personEvent(p))
}

func syncSubject(ctx context.Context, provider IdentityProvider, subject string, blocked bool) (bool, error) {
	if blocked {
		return false, provider.DeactivateUser(ctx, subject)
	}
	state, err := provider.UserState(ctx, subject)
	if err != nil {
		return false, err
	}
	if state == idp.UserInactive {
		if err := provider.ReactivateUser(ctx, subject); err != nil {
			return false, err
		}
	}
	methods, err := provider.AuthMethods(ctx, subject)
	return idp.Activated(methods), err
}

// ActivateInvitedAccounts asks the identity provider about every invited account and marks the ones that finished
// activation (password with a second factor, or a passkey) as active.
func (s *Store) ActivateInvitedAccounts(ctx context.Context, provider IdentityProvider) error {
	rows, err := db.New(s.pool).InvitedSubjects(ctx)
	if err != nil {
		return fmt.Errorf("invited accounts: %w", err)
	}
	var errs []error
	for _, r := range rows {
		methods, err := provider.AuthMethods(ctx, r.Subject)
		if err != nil {
			errs = append(errs, fmt.Errorf("methods of %s: %w", r.Subject, err))
			continue
		}
		if !idp.Activated(methods) {
			continue
		}
		errs = append(errs, s.inTx(ctx, func(q *db.Queries, publish func(events.Event, error) error) error {
			row, err := q.LockPerson(ctx, r.PersonID)
			if err != nil {
				return notFound("person", r.PersonID, err)
			}
			p := person(row)
			if p.Account != organization.AccountInvited {
				return nil
			}
			if err := setAccount(ctx, q, &p, organization.AccountActive, organization.Opt[string]{}); err != nil {
				return err
			}
			return publish(personEvent(p))
		}))
	}
	return errors.Join(errs...)
}
