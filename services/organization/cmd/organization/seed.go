package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Biniszer/clockwise/libs/go/infra/config"
	"github.com/Biniszer/clockwise/services/organization/gen/permissions"
	"github.com/Biniszer/clockwise/services/organization/internal/organization"
	"github.com/Biniszer/clockwise/services/organization/internal/store"
)

const e2eInstance = "e2e"

type e2eSeed struct {
	DepartmentID uuid.UUID `json:"departmentId"`
	PersonID     uuid.UUID `json:"personId"`
	EmploymentID uuid.UUID `json:"employmentId"`
	BadgeID      uuid.UUID `json:"badgeId"`
	QR           string    `json:"qr"`
	DeviceID     uuid.UUID `json:"deviceId"`
	PairingCode  string    `json:"pairingCode"`
}

func seedE2E() error {
	cfg, err := config.Load(service, ":8101", os.LookupEnv)
	if err != nil {
		return err
	}
	if cfg.Instance != e2eInstance && os.Getenv("CLOCKWISE_TEST_DATA") != "true" {
		return fmt.Errorf("seed-e2e runs only on instance %q or with CLOCKWISE_TEST_DATA=true, not on %q", e2eInstance, cfg.Instance)
	}
	values, err := env("ZITADEL_URL", "ZITADEL_KEY_FILE")
	if err != nil {
		return err
	}
	provider, err := identityProvider(values)
	if err != nil {
		return err
	}
	keys, err := store.ParseBadgeKeys(os.Getenv("ORGANIZATION_BADGE_KEYS"))
	if err != nil {
		return fmt.Errorf("invalid configuration:\nORGANIZATION_BADGE_KEYS: %w", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("database pool: %w", err)
	}
	defer pool.Close()
	s := store.New(pool, permissions.All, time.Now).WithBadgeKeys(keys)
	out, err := seed(ctx, s, provider.Subject(), organization.DateOf(time.Now()))
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(out)
}

func seed(ctx context.Context, s *store.Store, adminSubject string, today organization.Date) (e2eSeed, error) {
	root, err := rootDepartment(ctx, s, today)
	if err != nil {
		return e2eSeed{}, err
	}
	if err := administrator(ctx, s, adminSubject, root, today); err != nil {
		return e2eSeed{}, err
	}
	person, err := s.CreatePerson(ctx, organization.PersonData{FirstName: "E2E", LastName: "Kiosk"})
	if err != nil {
		return e2eSeed{}, fmt.Errorf("create person: %w", err)
	}
	employment, err := employ(ctx, s, person.ID, root, today)
	if err != nil {
		return e2eSeed{}, err
	}
	badge, err := s.IssueBadge(ctx, person.ID, organization.CarrierPlastic)
	if err != nil {
		return e2eSeed{}, fmt.Errorf("issue badge: %w", err)
	}
	device, err := s.CreateDevice(ctx, "E2E kiosk")
	if err != nil {
		return e2eSeed{}, fmt.Errorf("create device: %w", err)
	}
	code, _, err := s.CreatePairingCode(ctx, device.ID)
	if err != nil {
		return e2eSeed{}, fmt.Errorf("create pairing code: %w", err)
	}
	return e2eSeed{
		DepartmentID: root, PersonID: person.ID, EmploymentID: employment, BadgeID: badge.ID, QR: badge.QR,
		DeviceID: device.ID, PairingCode: code,
	}, nil
}

func rootDepartment(ctx context.Context, s *store.Store, today organization.Date) (uuid.UUID, error) {
	all, err := s.ListDepartments(ctx)
	if err != nil {
		return uuid.UUID{}, fmt.Errorf("list departments: %w", err)
	}
	for _, d := range all {
		if parent, ok := d.Axes.Parent.At(today); ok && !parent.Valid {
			return d.ID, nil
		}
	}
	d, err := s.CreateDepartment(ctx, "E2E", today, organization.Opt[uuid.UUID]{}, organization.Some("Europe/Warsaw"))
	if err != nil {
		return uuid.UUID{}, fmt.Errorf("create root department: %w", err)
	}
	return d.ID, nil
}

func administrator(ctx context.Context, s *store.Store, subject string, root uuid.UUID, today organization.Date) error {
	if _, ok, err := s.PersonBySubject(ctx, subject); err != nil || ok {
		return err
	}
	p, err := s.CreatePerson(ctx, organization.PersonData{FirstName: "E2E", LastName: "Administrator"})
	if err != nil {
		return fmt.Errorf("create administrator: %w", err)
	}
	employment, err := employ(ctx, s, p.ID, root, today)
	if err != nil {
		return err
	}
	if _, err := s.CreateRoleAssignment(ctx, employment, store.AdministratorRole, &organization.Scope{Kind: organization.ScopeOrganization}); err != nil {
		return fmt.Errorf("assign administrator role: %w", err)
	}
	if err := s.AddIdentity(ctx, p.ID, subject); err != nil {
		return fmt.Errorf("add administrator identity: %w", err)
	}
	return nil
}

func employ(ctx context.Context, s *store.Store, person, department uuid.UUID, today organization.Date) (uuid.UUID, error) {
	e, _, err := s.CreateEmployment(ctx, store.EmploymentInput{
		PersonID: person, Start: today, DepartmentID: department,
		Fte: organization.Fte{Fraction: organization.Fraction{Numerator: 1, Denominator: 1}},
	})
	if err != nil {
		return uuid.UUID{}, fmt.Errorf("create employment: %w", err)
	}
	return e.ID, nil
}
