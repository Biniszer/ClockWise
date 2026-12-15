package store

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Biniszer/clockwise/libs/go/infra/events"
	"github.com/Biniszer/clockwise/services/organization/gen/db"
	"github.com/Biniszer/clockwise/services/organization/internal/organization"
)

type BadgeKeys map[uuid.UUID]ed25519.PrivateKey

func ParseBadgeKeys(raw string) (BadgeKeys, error) {
	keys := BadgeKeys{}
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		id, seed, ok := strings.Cut(entry, ":")
		keyID, err := uuid.Parse(id)
		if !ok || err != nil {
			return nil, fmt.Errorf("badge key %q: expected <uuid>:<base64 seed>", id)
		}
		raw, err := base64.StdEncoding.DecodeString(seed)
		if err != nil || len(raw) != ed25519.SeedSize {
			return nil, fmt.Errorf("badge key %s: seed must be %d bytes of base64", keyID, ed25519.SeedSize)
		}
		keys[keyID] = ed25519.NewKeyFromSeed(raw)
	}
	return keys, nil
}

func GenerateBadgeKey() (uuid.UUID, string, error) {
	_, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		return uuid.UUID{}, "", fmt.Errorf("generate badge key: %w", err)
	}
	return newID(), base64.StdEncoding.EncodeToString(private.Seed()), nil
}

func (s *Store) WithBadgeKeys(keys BadgeKeys) *Store {
	s.badgeKeys = keys
	return s
}

func (s *Store) sign(keyID uuid.UUID, payload []byte) ([]byte, bool) {
	private, ok := s.badgeKeys[keyID]
	if !ok {
		return nil, false
	}
	return ed25519.Sign(private, payload), true
}

func (s *Store) CheckBadgeKeys(ctx context.Context) error {
	id, err := db.New(s.pool).ActiveBadgeKeyID(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load active badge key: %w", err)
	}
	if _, ok := s.badgeKeys[id]; !ok {
		return fmt.Errorf("active badge key %s has no seed in ORGANIZATION_BADGE_KEYS", id)
	}
	return nil
}

func badgeKey(row db.BadgeKey) organization.BadgeKey {
	return organization.BadgeKey{ID: row.ID, PublicKey: row.PublicKey, Status: organization.BadgeKeyStatus(row.Status), Version: row.Version}
}

func (s *Store) ActivateBadgeKey(ctx context.Context, id uuid.UUID) (organization.BadgeKey, error) {
	private, ok := s.badgeKeys[id]
	if !ok {
		return organization.BadgeKey{}, fmt.Errorf("badge key %s has no seed in ORGANIZATION_BADGE_KEYS", id)
	}
	k := organization.BadgeKey{ID: id, PublicKey: private.Public().(ed25519.PublicKey), Status: organization.BadgeKeyActive, Version: 1}
	err := s.inTx(ctx, func(q *db.Queries, publish func(events.Event, error) error) error {
		current, err := q.LockActiveBadgeKey(ctx)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			return fmt.Errorf("lock active badge key: %w", err)
		case current.ID == id:
			k = badgeKey(current)
			return nil
		default:
			retired := badgeKey(current)
			retired.Status, retired.Version = organization.BadgeKeyRetired, retired.Version+1
			if err := q.UpdateBadgeKey(ctx, db.UpdateBadgeKeyParams{ID: retired.ID, Status: string(retired.Status), Version: retired.Version}); err != nil {
				return fmt.Errorf("retire badge key: %w", err)
			}
			if err := publish(badgeKeyEvent(retired)); err != nil {
				return err
			}
		}
		existing, err := q.LockBadgeKey(ctx, id)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			if err := q.InsertBadgeKey(ctx, db.InsertBadgeKeyParams{ID: k.ID, PublicKey: k.PublicKey, Status: string(k.Status), Version: k.Version}); err != nil {
				return fmt.Errorf("insert badge key: %w", err)
			}
		case err != nil:
			return fmt.Errorf("lock badge key: %w", err)
		case existing.Status == string(organization.BadgeKeyRevoked):
			return fmt.Errorf("badge key %s is revoked", id)
		default:
			k.Version = existing.Version + 1
			if err := q.UpdateBadgeKey(ctx, db.UpdateBadgeKeyParams{ID: k.ID, Status: string(k.Status), Version: k.Version}); err != nil {
				return fmt.Errorf("activate badge key: %w", err)
			}
		}
		return publish(badgeKeyEvent(k))
	})
	return k, err
}

func (s *Store) RevokeBadgeKey(ctx context.Context, id uuid.UUID) (organization.BadgeKey, error) {
	var k organization.BadgeKey
	err := s.inTx(ctx, func(q *db.Queries, publish func(events.Event, error) error) error {
		row, err := q.LockBadgeKey(ctx, id)
		if err != nil {
			return notFound("badge key", id, err)
		}
		k = badgeKey(row)
		switch k.Status {
		case organization.BadgeKeyRevoked:
			return nil
		case organization.BadgeKeyActive:
			return fmt.Errorf("badge key %s is active: activate another key first", id)
		case organization.BadgeKeyRetired:
		}
		k.Status, k.Version = organization.BadgeKeyRevoked, k.Version+1
		if err := q.UpdateBadgeKey(ctx, db.UpdateBadgeKeyParams{ID: k.ID, Status: string(k.Status), Version: k.Version}); err != nil {
			return fmt.Errorf("revoke badge key: %w", err)
		}
		return publish(badgeKeyEvent(k))
	})
	return k, err
}

type IssuedBadge struct {
	organization.Badge
	QR string
}

func badge(row db.Badge) organization.Badge {
	return organization.Badge{
		ID: row.ID, PersonID: row.PersonID, Carrier: organization.Carrier(row.Carrier), KeyID: row.KeyID,
		IssuedAt: row.IssuedAt.UTC(), RevokedFrom: utc(row.RevokedFrom), Version: row.Version,
	}
}

func utc(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

func (s *Store) withQR(b organization.Badge, keyStatus organization.BadgeKeyStatus) IssuedBadge {
	if b.RevokedFrom != nil || keyStatus == organization.BadgeKeyRevoked {
		return IssuedBadge{Badge: b}
	}
	payload := organization.QRPayload(b.PersonID, b.ID, b.KeyID)
	signature, ok := s.sign(b.KeyID, payload)
	if !ok {
		return IssuedBadge{Badge: b}
	}
	return IssuedBadge{Badge: b, QR: organization.QR(payload, signature)}
}

func (s *Store) IssueBadge(ctx context.Context, person uuid.UUID, carrier organization.Carrier) (IssuedBadge, error) {
	var issued IssuedBadge
	err := s.inTx(ctx, func(q *db.Queries, publish func(events.Event, error) error) error {
		var err error
		issued, err = s.issue(ctx, q, publish, person, carrier)
		return err
	})
	return issued, err
}

func (s *Store) issue(ctx context.Context, q *db.Queries, publish func(events.Event, error) error, person uuid.UUID, carrier organization.Carrier) (IssuedBadge, error) {
	if _, err := q.LockPerson(ctx, person); err != nil {
		return IssuedBadge{}, notFound("person", person, err)
	}
	key, err := q.LockActiveBadgeKey(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return IssuedBadge{}, organization.ErrNoSigningKey
	}
	if err != nil {
		return IssuedBadge{}, fmt.Errorf("lock active badge key: %w", err)
	}
	now := s.now().UTC()
	previous, err := q.LockActiveBadge(ctx, db.LockActiveBadgeParams{PersonID: person, Carrier: string(carrier)})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return IssuedBadge{}, fmt.Errorf("lock active badge: %w", err)
	default:
		old := badge(previous)
		if err := old.Revoke(now, now); err != nil {
			return IssuedBadge{}, err
		}
		if err := q.RevokeBadge(ctx, db.RevokeBadgeParams{ID: old.ID, RevokedFrom: old.RevokedFrom, Version: old.Version}); err != nil {
			return IssuedBadge{}, fmt.Errorf("revoke badge: %w", err)
		}
		if err := publish(badgeEvent(old)); err != nil {
			return IssuedBadge{}, err
		}
	}
	b := organization.Badge{ID: newID(), PersonID: person, Carrier: carrier, KeyID: key.ID, IssuedAt: now, Version: 1}
	if err := q.InsertBadge(ctx, db.InsertBadgeParams{
		ID: b.ID, PersonID: b.PersonID, Carrier: string(b.Carrier), KeyID: b.KeyID, IssuedAt: b.IssuedAt, Version: b.Version,
	}); err != nil {
		return IssuedBadge{}, fmt.Errorf("insert badge: %w", err)
	}
	if err := publish(badgeEvent(b)); err != nil {
		return IssuedBadge{}, err
	}
	issued := s.withQR(b, organization.BadgeKeyActive)
	if issued.QR == "" {
		return IssuedBadge{}, fmt.Errorf("active badge key %s has no seed", key.ID)
	}
	return issued, nil
}

func (s *Store) keyStatuses(ctx context.Context, q *db.Queries) (map[uuid.UUID]organization.BadgeKeyStatus, error) {
	rows, err := q.BadgeKeyStatuses(ctx)
	if err != nil {
		return nil, fmt.Errorf("load badge key statuses: %w", err)
	}
	statuses := make(map[uuid.UUID]organization.BadgeKeyStatus, len(rows))
	for _, r := range rows {
		statuses[r.ID] = organization.BadgeKeyStatus(r.Status)
	}
	return statuses, nil
}

func (s *Store) Badges(ctx context.Context, person uuid.UUID) ([]IssuedBadge, error) {
	q := db.New(s.pool)
	if _, err := q.GetPerson(ctx, person); err != nil {
		return nil, notFound("person", person, err)
	}
	rows, err := q.BadgesOfPerson(ctx, person)
	if err != nil {
		return nil, fmt.Errorf("load badges of %s: %w", person, err)
	}
	statuses, err := s.keyStatuses(ctx, q)
	if err != nil {
		return nil, err
	}
	out := make([]IssuedBadge, 0, len(rows))
	for _, r := range rows {
		out = append(out, s.withQR(badge(r), statuses[r.KeyID]))
	}
	return out, nil
}

func (s *Store) GetBadge(ctx context.Context, id uuid.UUID) (organization.Badge, error) {
	row, err := db.New(s.pool).GetBadge(ctx, id)
	if err != nil {
		return organization.Badge{}, notFound("badge", id, err)
	}
	return badge(row), nil
}

func (s *Store) RevokeBadge(ctx context.Context, id uuid.UUID, version int64, from *time.Time) (organization.Badge, error) {
	var b organization.Badge
	err := s.inTx(ctx, func(q *db.Queries, publish func(events.Event, error) error) error {
		row, err := q.LockBadge(ctx, id)
		if err != nil {
			return notFound("badge", id, err)
		}
		if err := checkVersion(row.Version, version); err != nil {
			return err
		}
		b = badge(row)
		now := s.now().UTC()
		at := now
		if from != nil {
			at = *from
		}
		if err := b.Revoke(at, now); err != nil {
			return err
		}
		if err := q.RevokeBadge(ctx, db.RevokeBadgeParams{ID: b.ID, RevokedFrom: b.RevokedFrom, Version: b.Version}); err != nil {
			return fmt.Errorf("revoke badge: %w", err)
		}
		return publish(badgeEvent(b))
	})
	return b, err
}

func (s *Store) PhoneBadge(ctx context.Context, person uuid.UUID) (IssuedBadge, bool, error) {
	var (
		out     IssuedBadge
		created bool
	)
	err := s.inTx(ctx, func(q *db.Queries, publish func(events.Event, error) error) error {
		if _, err := q.LockPerson(ctx, person); err != nil {
			return notFound("person", person, err)
		}
		row, err := q.GetActiveBadge(ctx, db.GetActiveBadgeParams{PersonID: person, Carrier: string(organization.CarrierPhone)})
		if err == nil {
			statuses, err := s.keyStatuses(ctx, q)
			if err != nil {
				return err
			}
			if out = s.withQR(badge(row), statuses[row.KeyID]); out.QR != "" {
				return nil
			}
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("load phone badge: %w", err)
		}
		created = true
		out, err = s.issue(ctx, q, publish, person, organization.CarrierPhone)
		return err
	})
	return out, created, err
}

func device(row db.Device) organization.Device {
	d := organization.Device{ID: row.ID, Name: row.Name, Status: organization.DeviceStatus(row.Status), RetiringFrom: utc(row.RetiringFrom), RetiringUntil: utc(row.RetiringUntil), Version: row.Version}
	if row.Subject != nil {
		d.Subject = *row.Subject
	}
	return d
}

func (s *Store) CreateDevice(ctx context.Context, name string) (organization.Device, error) {
	d, err := organization.NewDevice(newID(), strings.TrimSpace(name))
	if err != nil {
		return organization.Device{}, err
	}
	err = s.inTx(ctx, func(q *db.Queries, publish func(events.Event, error) error) error {
		if err := q.InsertDevice(ctx, db.InsertDeviceParams{ID: d.ID, Name: d.Name, Status: string(d.Status), Version: d.Version}); err != nil {
			return fmt.Errorf("insert device: %w", err)
		}
		return publish(deviceEvent(d))
	})
	return d, err
}

func (s *Store) GetDevice(ctx context.Context, id uuid.UUID) (organization.Device, error) {
	row, err := db.New(s.pool).GetDevice(ctx, id)
	if err != nil {
		return organization.Device{}, notFound("device", id, err)
	}
	return device(row), nil
}

func (s *Store) ListDevices(ctx context.Context, page Page) ([]organization.Device, string, error) {
	after, err := afterID(page.Cursor)
	if err != nil {
		return nil, "", err
	}
	rows, err := db.New(s.pool).ListDevices(ctx, db.ListDevicesParams{AfterID: after, MaxRows: int32(page.Limit + 1)}) //nolint:gosec
	if err != nil {
		return nil, "", fmt.Errorf("list devices: %w", err)
	}
	list := make([]organization.Device, 0, len(rows))
	for _, r := range rows {
		list = append(list, device(r))
	}
	list, cursor := next(list, page.Limit, func(d organization.Device) string { return encodeCursor(d.ID.String()) })
	return list, cursor, nil
}

func (s *Store) UpdateDevice(ctx context.Context, id uuid.UUID, version int64, change func(d *organization.Device, now time.Time) error) (organization.Device, error) {
	var d organization.Device
	err := s.inTx(ctx, func(q *db.Queries, publish func(events.Event, error) error) error {
		row, err := q.LockDevice(ctx, id)
		if err != nil {
			return notFound("device", id, err)
		}
		if err := checkVersion(row.Version, version); err != nil {
			return err
		}
		d = device(row)
		before := d.Status
		if err := change(&d, s.now().UTC()); err != nil {
			return err
		}
		if err := deactivateIfBlocked(ctx, q, before, d); err != nil {
			return err
		}
		return saveDevice(ctx, q, publish, d)
	})
	return d, err
}

func saveDevice(ctx context.Context, q *db.Queries, publish func(events.Event, error) error, d organization.Device) error {
	if err := q.UpdateDevice(ctx, db.UpdateDeviceParams{
		ID: d.ID, Name: d.Name, Status: string(d.Status), RetiringFrom: d.RetiringFrom, RetiringUntil: d.RetiringUntil, Version: d.Version,
	}); err != nil {
		return fmt.Errorf("update device: %w", err)
	}
	return publish(deviceEvent(d))
}

func (s *Store) BlockRetiredDevices(ctx context.Context) (int, error) {
	var blocked int
	err := s.inTx(ctx, func(q *db.Queries, publish func(events.Event, error) error) error {
		now := s.now().UTC()
		rows, err := q.LockExpiredDevices(ctx, &now)
		if err != nil {
			return fmt.Errorf("lock expired devices: %w", err)
		}
		for _, r := range rows {
			d := device(r)
			before := d.Status
			if err := d.Block(); err != nil {
				return err
			}
			if err := deactivateIfBlocked(ctx, q, before, d); err != nil {
				return err
			}
			if err := saveDevice(ctx, q, publish, d); err != nil {
				return err
			}
		}
		blocked = len(rows)
		return nil
	})
	return blocked, err
}

func deactivateIfBlocked(ctx context.Context, q *db.Queries, before organization.DeviceStatus, d organization.Device) error {
	if before == organization.DeviceBlocked || d.Status != organization.DeviceBlocked || d.Subject == "" {
		return nil
	}
	if err := q.InsertDeactivateDeviceJob(ctx, db.InsertDeactivateDeviceJobParams{ID: newID(), Subject: &d.Subject}); err != nil {
		return fmt.Errorf("queue device deactivation: %w", err)
	}
	return nil
}

type BadgeKeyView struct {
	ID          uuid.UUID
	Status      string
	ValidBadges int64
}

func (s *Store) BadgeKeys(ctx context.Context) ([]BadgeKeyView, error) {
	rows, err := db.New(s.pool).BadgeKeyOverview(ctx)
	if err != nil {
		return nil, fmt.Errorf("badge keys: %w", err)
	}
	out := make([]BadgeKeyView, 0, len(rows))
	for _, r := range rows {
		out = append(out, BadgeKeyView{ID: r.ID, Status: r.Status, ValidBadges: r.ValidBadges})
	}
	return out, nil
}
