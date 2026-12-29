package store

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Biniszer/clockwise/libs/go/infra/events"
	"github.com/Biniszer/clockwise/services/organization/gen/db"
	"github.com/Biniszer/clockwise/services/organization/internal/organization"
)

type ProviderError struct{ Err error }

func (e *ProviderError) Error() string { return "identity provider: " + e.Err.Error() }

func (e *ProviderError) Unwrap() error { return e.Err }

type Pairing struct {
	DeviceID uuid.UUID
	Subject  string
	KeyID    string
}

func (s *Store) CreatePairingCode(ctx context.Context, device uuid.UUID) (string, time.Time, error) {
	code := organization.NewPairingCode()
	expires := s.now().UTC().Add(organization.PairingCodeLifetime)
	err := s.inTx(ctx, func(q *db.Queries, _ func(events.Event, error) error) error {
		row, err := q.LockDevice(ctx, device)
		if err != nil {
			return notFound("device", device, err)
		}
		d := organization.Device{Status: organization.DeviceStatus(row.Status)}
		if err := d.CanPair(); err != nil {
			return err
		}
		if err := q.UpsertPairingCode(ctx, db.UpsertPairingCodeParams{
			CodeHash: organization.PairingCodeHash(code), DeviceID: device, ExpiresAt: expires,
		}); err != nil {
			return fmt.Errorf("store pairing code: %w", err)
		}
		return audit(ctx, q, "pairing_code", device, nil, nil, map[string]any{"name": row.Name})
	})
	return organization.FormatPairingCode(code), expires, err
}

func ParseDevicePublicKey(raw string) ([]byte, error) {
	block, _ := pem.Decode([]byte(raw))
	if block == nil || block.Type != "PUBLIC KEY" {
		return nil, &organization.InvalidError{Reason: "publicKey must be a PEM PUBLIC KEY"}
	}
	key, err := x509.ParsePKIXPublicKey(block.Bytes)
	rsaKey, ok := key.(*rsa.PublicKey)
	if err != nil || !ok || rsaKey.N.BitLen() < 2048 {
		return nil, &organization.InvalidError{Reason: "publicKey must be an RSA key of at least 2048 bits"}
	}
	return pem.EncodeToMemory(block), nil
}

func (s *Store) Pair(ctx context.Context, provider IdentityProvider, code string, publicKeyPEM []byte) (Pairing, error) {
	var p Pairing
	err := s.inTx(ctx, func(q *db.Queries, publish func(events.Event, error) error) error {
		pc, err := q.LockPairingCode(ctx, organization.PairingCodeHash(code))
		if errors.Is(err, pgx.ErrNoRows) {
			return organization.ErrInvalidPairingCode
		}
		if err != nil {
			return fmt.Errorf("lock pairing code: %w", err)
		}
		if !s.now().Before(pc.ExpiresAt) {
			return organization.ErrInvalidPairingCode
		}
		row, err := q.LockDevice(ctx, pc.DeviceID)
		if err != nil {
			return notFound("device", pc.DeviceID, err)
		}
		d := device(row)
		if err := d.Pair(); err != nil {
			return organization.ErrInvalidPairingCode
		}
		if d.Subject == "" {
			if err := provider.CreateMachineUser(ctx, d.ID.String(), d.Name); err != nil {
				return &ProviderError{Err: err}
			}
			d.Subject = d.ID.String()
		}
		keyID, err := provider.AddMachineKey(ctx, d.Subject, publicKeyPEM)
		if err != nil {
			return &ProviderError{Err: err}
		}
		if err := provider.RemoveOtherMachineKeys(ctx, d.Subject, keyID); err != nil {
			return &ProviderError{Err: err}
		}
		if err := q.SetDeviceAccount(ctx, db.SetDeviceAccountParams{
			ID: d.ID, Status: string(d.Status), Subject: &d.Subject, IdpKeyID: &keyID, Version: d.Version,
		}); err != nil {
			return fmt.Errorf("store device account: %w", err)
		}
		if err := q.DeletePairingCode(ctx, d.ID); err != nil {
			return fmt.Errorf("delete pairing code: %w", err)
		}
		p = Pairing{DeviceID: d.ID, Subject: d.Subject, KeyID: keyID}
		return publish(deviceEvent(d))
	})
	return p, err
}
