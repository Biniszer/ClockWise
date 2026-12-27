package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Biniszer/clockwise/libs/go/infra/events"
	"github.com/Biniszer/clockwise/services/organization/gen/db"
	"github.com/Biniszer/clockwise/services/organization/internal/idp"
	"github.com/Biniszer/clockwise/services/organization/internal/organization"
)

const ServerCodeTTL = time.Hour

func (s *Store) RecoverLogin(ctx context.Context, login string) (organization.Person, error) {
	var p organization.Person
	err := s.inTx(ctx, func(q *db.Queries, publish func(events.Event, error) error) error {
		id, err := q.PersonByLogin(ctx, login)
		if err != nil {
			return notFound("login", login, err)
		}
		administrator, err := q.HoldsOrganizationWide(ctx, db.HoldsOrganizationWideParams{PersonID: id, Permissions: AdministratorPermissions})
		if err != nil {
			return fmt.Errorf("check administrator: %w", err)
		}
		if !administrator {
			return organization.ErrNotAdministrator
		}
		if p, err = lockAccount(ctx, q, id); err != nil {
			return err
		}
		if err := resetLogin(ctx, q, publish, &p); err != nil {
			return err
		}
		return s.notify(ctx, q, notice{operation: operationRecovery, status: RequestDone, subjects: []uuid.UUID{id}})
	})
	return p, err
}

func (s *Store) ServerCode(ctx context.Context, id uuid.UUID, provider IdentityProvider) (idp.ActivationCode, error) {
	for {
		row, err := db.New(s.pool).GetPerson(ctx, id)
		if err != nil {
			return idp.ActivationCode{}, notFound("person", id, err)
		}
		p := person(row)
		if p.Account == organization.AccountFailed {
			return idp.ActivationCode{}, fmt.Errorf("the identity provider refused the account: %s", p.AccountError.Value)
		}
		if p.Account != organization.AccountPending {
			return s.issueCode(ctx, id, provider, ServerCodeTTL, new(s.now().Add(ServerCodeTTL)))
		}
		if processed, err := s.ProcessIdentityJob(ctx, provider); err != nil {
			return idp.ActivationCode{}, err
		} else if processed {
			continue
		}
		select {
		case <-ctx.Done():
			return idp.ActivationCode{}, fmt.Errorf("the account is not ready in the identity provider: %w", ctx.Err())
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (s *Store) RevokeExpiredCodes(ctx context.Context, provider IdentityProvider) error {
	ids, err := db.New(s.pool).ExpiredCodes(ctx, s.now())
	if err != nil {
		return fmt.Errorf("expired codes: %w", err)
	}
	var errs []error
	for _, id := range ids {
		if err := s.revokeCode(ctx, id, provider); err != nil {
			errs = append(errs, fmt.Errorf("revoke code of %s: %w", id, err))
		}
	}
	return errors.Join(errs...)
}

func (s *Store) revokeCode(ctx context.Context, id uuid.UUID, provider IdentityProvider) error {
	return s.inTx(ctx, func(q *db.Queries, _ func(events.Event, error) error) error {
		_, err := q.LockExpiredCode(ctx, db.LockExpiredCodeParams{PersonID: id, Now: s.now()})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("lock account: %w", err)
		}
		row, err := q.GetPerson(ctx, id)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("load person: %w", err)
		}
		if err == nil && organization.AccountState(row.AccountState) == organization.AccountInvited {
			subjects, err := q.SubjectsOfPerson(ctx, id)
			if err != nil {
				return fmt.Errorf("load identities: %w", err)
			}
			for _, subject := range subjects {
				methods, err := provider.AuthMethods(ctx, subject)
				if err != nil {
					return fmt.Errorf("methods: %w", err)
				}
				if idp.Activated(methods) {
					continue
				}
				if _, err := provider.ActivationCode(ctx, subject, 0); err != nil {
					return fmt.Errorf("replace code: %w", err)
				}
			}
		}
		return q.SetCodeExpiry(ctx, db.SetCodeExpiryParams{PersonID: id})
	})
}
