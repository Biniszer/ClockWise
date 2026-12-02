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
}

func (s *Store) PersonBySubject(ctx context.Context, subject string) (uuid.UUID, bool, error) {
	id, err := db.New(s.pool).PersonBySubject(ctx, subject)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.UUID{}, false, nil
	}
	if err != nil {
		return uuid.UUID{}, false, fmt.Errorf("resolve subject: %w", err)
	}
	return id, true, nil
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
	if p.Account == organization.AccountInvited {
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
	version, err := q.BumpIdentitiesVersion(ctx, person)
	if err != nil {
		return fmt.Errorf("bump identities: %w", err)
	}
	subjects, err := q.SubjectsOfPerson(ctx, person)
	if err != nil {
		return fmt.Errorf("load identities: %w", err)
	}
	return publish(identitiesEvent(person, subjects, version))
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
