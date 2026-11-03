package organization

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
)

var (
	ErrNoSigningKey            = errors.New("no active badge signing key")
	ErrBadgeRevoked            = errors.New("badge already revoked")
	ErrDeviceBlocked           = errors.New("device blocked")
	ErrInvalidDeviceTransition = errors.New("invalid device transition")
)

const (
	CodeRevocationInFuture         = "revocation_in_future"
	CodeRevocationBeforeIssue      = "revocation_before_issue"
	CodeRetirementNotInFuture      = "retirement_not_in_future"
	DefaultRetirementDuration      = 72 * time.Hour
	QRFormatVersion           byte = 1
)

type Carrier string

const (
	CarrierPlastic Carrier = "plastic"
	CarrierPhone   Carrier = "phone"
)

func ParseCarrier(s string) (Carrier, error) {
	switch c := Carrier(s); c {
	case CarrierPlastic, CarrierPhone:
		return c, nil
	}
	return "", invalid("unknown carrier %q", s)
}

type Badge struct {
	ID          uuid.UUID
	PersonID    uuid.UUID
	Carrier     Carrier
	KeyID       uuid.UUID
	IssuedAt    time.Time
	RevokedFrom *time.Time
	Version     int64
}

func (b *Badge) Revoke(from, now time.Time) error {
	switch {
	case b.RevokedFrom != nil:
		return ErrBadgeRevoked
	case from.After(now):
		return rule(CodeRevocationInFuture, "revocation from %s is after now", from.Format(time.RFC3339))
	case from.Before(b.IssuedAt):
		return rule(CodeRevocationBeforeIssue, "badge issued at %s", b.IssuedAt.Format(time.RFC3339))
	}
	from = from.UTC()
	b.RevokedFrom = &from
	b.Version++
	return nil
}

func QRPayload(person, badge, key uuid.UUID) []byte {
	payload := make([]byte, 0, 1+3*16)
	payload = append(payload, QRFormatVersion)
	payload = append(payload, person[:]...)
	payload = append(payload, badge[:]...)
	return append(payload, key[:]...)
}

func QR(payload, signature []byte) string {
	return base64.RawURLEncoding.EncodeToString(append(slices.Clip(payload), signature...))
}

type BadgeKeyStatus string

const (
	BadgeKeyActive  BadgeKeyStatus = "active"
	BadgeKeyRetired BadgeKeyStatus = "retired"
	BadgeKeyRevoked BadgeKeyStatus = "revoked"
)

type BadgeKey struct {
	ID        uuid.UUID
	PublicKey ed25519.PublicKey
	Status    BadgeKeyStatus
	Version   int64
}

type DeviceStatus string

const (
	DevicePending  DeviceStatus = "pending"
	DeviceActive   DeviceStatus = "active"
	DeviceRetiring DeviceStatus = "retiring"
	DeviceBlocked  DeviceStatus = "blocked"
)

type Device struct {
	ID            uuid.UUID
	Name          string
	Status        DeviceStatus
	RetiringFrom  *time.Time
	RetiringUntil *time.Time
	Subject       string
	Version       int64
}

func NewDevice(id uuid.UUID, name string) (Device, error) {
	if name == "" {
		return Device{}, invalid("name is required")
	}
	return Device{ID: id, Name: name, Status: DevicePending, Version: 1}, nil
}

func (d *Device) Rename(name string) error {
	if name == "" {
		return invalid("name is required")
	}
	d.Name = name
	d.Version++
	return nil
}

func (d *Device) Retire(until, now time.Time) error {
	if d.Status != DeviceActive {
		return d.refuse()
	}
	if !until.After(now) {
		return rule(CodeRetirementNotInFuture, "retirement until %s is not after now", until.Format(time.RFC3339))
	}
	until, from := until.UTC(), now.UTC()
	d.Status, d.RetiringFrom, d.RetiringUntil = DeviceRetiring, &from, &until
	d.Version++
	return nil
}

func (d *Device) Block() error {
	if d.Status == DeviceBlocked {
		return ErrDeviceBlocked
	}
	d.Status, d.RetiringFrom, d.RetiringUntil = DeviceBlocked, nil, nil
	d.Version++
	return nil
}

func (d *Device) refuse() error {
	if d.Status == DeviceBlocked {
		return ErrDeviceBlocked
	}
	return ErrInvalidDeviceTransition
}
