package attendance

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
)

type Kind string

var Kinds = []Kind{"in", "out", "private_out", "private_return", "business_out", "business_return", "break_start", "break_end"}

func ParseKind(s string) (Kind, error) {
	if k := Kind(s); slices.Contains(Kinds, k) {
		return k, nil
	}
	return "", errors.New("unknown kind " + s)
}

type Source string

const (
	SourceKiosk  Source = "kiosk"
	SourceMobile Source = "mobile"
	SourceWeb    Source = "web"
)

type Flag string

const (
	FlagDrift         Flag = "drift"
	FlagUncertainTime Flag = "uncertain_time"
	FlagBadgeRevoked  Flag = "badge_revoked"
	FlagUnknownBadge  Flag = "unknown_badge"
	FlagMultiDevice   Flag = "multi_device"
)

func WithFlag(flags []string, f Flag) ([]string, bool) {
	if slices.Contains(flags, string(f)) {
		return flags, false
	}
	out := append(slices.Clone(flags), string(f))
	slices.Sort(out)
	return out, true
}

type Event struct {
	ID         uuid.UUID
	PersonID   uuid.UUID
	Kind       Kind
	At         time.Time
	DeviceTime *time.Time
	ReceivedAt time.Time
	Source     Source
	Remote     bool
	DeviceID   *uuid.UUID
	BadgeID    *uuid.UUID
	KeyID      *uuid.UUID
	Flags      []string
	Version    int64
}

func Drifted(at time.Time, device *time.Time, threshold time.Duration) bool {
	if device == nil {
		return false
	}
	d := at.Sub(*device)
	return d > threshold || -d > threshold
}

const (
	qrVersion     = 1
	qrPayloadSize = 1 + 3*16
	qrSize        = qrPayloadSize + ed25519.SignatureSize
)

var ErrInvalidBadge = errors.New("invalid badge")

type Badge struct {
	PersonID  uuid.UUID
	BadgeID   uuid.UUID
	KeyID     uuid.UUID
	payload   []byte
	signature []byte
}

func ParseQR(qr string) (Badge, error) {
	raw, err := base64.RawURLEncoding.DecodeString(qr)
	if err != nil || len(raw) != qrSize || raw[0] != qrVersion {
		return Badge{}, ErrInvalidBadge
	}
	return Badge{
		PersonID:  uuid.UUID(raw[1:17]),
		BadgeID:   uuid.UUID(raw[17:33]),
		KeyID:     uuid.UUID(raw[33:49]),
		payload:   raw[:qrPayloadSize],
		signature: raw[qrPayloadSize:],
	}, nil
}

func (b Badge) SignedBy(public ed25519.PublicKey) bool {
	return len(public) == ed25519.PublicKeySize && ed25519.Verify(public, b.payload, b.signature)
}
