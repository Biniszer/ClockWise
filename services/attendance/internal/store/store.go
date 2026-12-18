package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Biniszer/clockwise/libs/go/infra/auth"
	"github.com/Biniszer/clockwise/libs/go/infra/events"
	"github.com/Biniszer/clockwise/libs/go/infra/partitions"
	"github.com/Biniszer/clockwise/services/attendance/gen/db"
	"github.com/Biniszer/clockwise/services/attendance/internal/attendance"
)

type Store struct {
	pool         *pgxpool.Pool
	now          func() time.Time
	drift        time.Duration
	multiDevice  time.Duration
	Window       partitions.Window
	touched      *sync.Map
	SilenceHours int
}

var PartitionedTables = []string{"attendance_events"}

const (
	DefaultDrift        = 2 * time.Minute
	DefaultMultiDevice  = 10 * time.Minute
	DefaultSilenceHours = 24
)

func New(pool *pgxpool.Pool, now func() time.Time, drift, multiDevice time.Duration) *Store {
	return &Store{pool: pool, now: now, drift: drift, multiDevice: multiDevice, Window: partitions.Default, touched: &sync.Map{}, SilenceHours: DefaultSilenceHours}
}

var (
	ErrUnknownDevice = errors.New("unknown device")
	ErrForbidden     = errors.New("forbidden")
	ErrDeviceBlocked = errors.New("device blocked")
)

type Device struct {
	ID           uuid.UUID
	Name         string
	RetiringFrom *time.Time
}

func (s *Store) KioskDevice(ctx context.Context, id uuid.UUID) (Device, error) {
	row, err := db.New(s.pool).GetDevice(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Device{}, ErrUnknownDevice
	}
	if err != nil {
		return Device{}, fmt.Errorf("load device %s: %w", id, err)
	}
	switch row.Status {
	case "active":
		return Device{ID: id, Name: row.Name}, nil
	case "retiring":
		return Device{ID: id, Name: row.Name, RetiringFrom: row.RetiringFrom}, nil
	case "pending":
		return Device{}, ErrUnknownDevice
	}
	return Device{}, ErrDeviceBlocked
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

type KioskEvent struct {
	ID            uuid.UUID
	QR            string
	Kind          attendance.Kind
	At            time.Time
	DeviceTime    *time.Time
	UncertainTime bool
}

type Status string

const (
	Accepted  Status = "accepted"
	Duplicate Status = "duplicate"
	Rejected  Status = "rejected"
)

type Result struct {
	ID     uuid.UUID
	Status Status
	Reason string
}

func (s *Store) inTx(ctx context.Context, fn func(tx pgx.Tx, q *db.Queries) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := fn(tx, db.New(tx)); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

func lockPerson(ctx context.Context, tx pgx.Tx, person uuid.UUID) error {
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1::text, 0))", person); err != nil {
		return fmt.Errorf("lock person %s: %w", person, err)
	}
	return nil
}

func (s *Store) SubmitKiosk(ctx context.Context, device Device, batch []KioskEvent) ([]Result, error) {
	results := make([]Result, len(batch))
	type parsed struct {
		index int
		badge attendance.Badge
	}
	var valid []parsed
	for i, e := range batch {
		results[i] = Result{ID: e.ID}
		if device.RetiringFrom != nil && !e.At.Before(*device.RetiringFrom) {
			results[i].Status, results[i].Reason = Rejected, "device_retired"
			continue
		}
		if !s.Window.Contains(s.now(), e.At) {
			results[i].Status, results[i].Reason = Rejected, "event_outside_hot_data_window"
			continue
		}
		badge, err := attendance.ParseQR(e.QR)
		if err != nil {
			results[i].Status, results[i].Reason = Rejected, "invalid_badge"
			continue
		}
		valid = append(valid, parsed{index: i, badge: badge})
	}
	slices.SortStableFunc(valid, func(a, b parsed) int { return bytes.Compare(a.badge.PersonID[:], b.badge.PersonID[:]) })
	received := s.now().UTC()
	err := s.inTx(ctx, func(tx pgx.Tx, q *db.Queries) error {
		var locked uuid.UUID
		for _, p := range valid {
			if p.badge.PersonID != locked {
				if err := lockPerson(ctx, tx, p.badge.PersonID); err != nil {
					return err
				}
				locked = p.badge.PersonID
			}
			e := batch[p.index]
			flags, err := s.badgeFlags(ctx, q, p.badge, e.At)
			if err != nil {
				return err
			}
			if attendance.Drifted(e.At, e.DeviceTime, s.drift) {
				flags, _ = attendance.WithFlag(flags, attendance.FlagDrift)
			}
			if e.UncertainTime {
				flags, _ = attendance.WithFlag(flags, attendance.FlagUncertainTime)
			}
			ev := attendance.Event{
				ID: e.ID, PersonID: p.badge.PersonID, Kind: e.Kind, At: e.At.UTC(), DeviceTime: utc(e.DeviceTime),
				ReceivedAt: received, Source: attendance.SourceKiosk, DeviceID: &device.ID,
				BadgeID: &p.badge.BadgeID, KeyID: &p.badge.KeyID, Flags: flags, Version: 1,
			}
			status, err := s.insertKiosk(ctx, tx, q, ev)
			if err != nil {
				return err
			}
			results[p.index].Status = status
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return results, nil
}

func (s *Store) badgeFlags(ctx context.Context, q *db.Queries, b attendance.Badge, at time.Time) ([]string, error) {
	unknown := []string{string(attendance.FlagUnknownBadge)}
	key, err := q.GetBadgeKey(ctx, b.KeyID)
	if errors.Is(err, pgx.ErrNoRows) {
		return unknown, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load badge key %s: %w", b.KeyID, err)
	}
	if key.Status == "revoked" || !b.SignedBy(key.PublicKey) {
		return unknown, nil
	}
	badge, err := q.GetBadge(ctx, b.BadgeID)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && badge.PersonID != b.PersonID {
		return unknown, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load badge %s: %w", b.BadgeID, err)
	}
	if badge.RevokedFrom != nil && !at.Before(*badge.RevokedFrom) {
		return []string{string(attendance.FlagBadgeRevoked)}, nil
	}
	return []string{}, nil
}

func (s *Store) insertKiosk(ctx context.Context, tx pgx.Tx, q *db.Queries, ev attendance.Event) (Status, error) {
	others, err := q.LockOtherKioskEvents(ctx, db.LockOtherKioskEventsParams{
		PersonID: ev.PersonID, DeviceID: ev.DeviceID, At: ev.At.Add(-s.multiDevice), At_2: ev.At.Add(s.multiDevice),
	})
	if err != nil {
		return "", fmt.Errorf("load nearby events: %w", err)
	}
	if len(others) > 0 {
		ev.Flags, _ = attendance.WithFlag(ev.Flags, attendance.FlagMultiDevice)
	}
	inserted, err := insert(ctx, q, ev)
	if err != nil {
		return "", err
	}
	if !inserted {
		return Duplicate, nil
	}
	if err := publish(ctx, tx, ev); err != nil {
		return "", err
	}
	for _, o := range others {
		if err := addFlag(ctx, tx, q, event(o), attendance.FlagMultiDevice); err != nil {
			return "", err
		}
	}
	return Accepted, nil
}

func insert(ctx context.Context, q *db.Queries, ev attendance.Event) (bool, error) {
	existing, err := q.GetEvent(ctx, ev.ID)
	if err == nil {
		if !existing.At.Equal(ev.At) {
			slog.Warn("attendance event id resent with another time, first one kept", "id", ev.ID, "at", existing.At, "resent_at", ev.At)
		}
		return false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return false, fmt.Errorf("load attendance event %s: %w", ev.ID, err)
	}
	n, err := q.InsertEvent(ctx, db.InsertEventParams{
		ID: ev.ID, PersonID: ev.PersonID, Kind: string(ev.Kind), At: ev.At, DeviceTime: ev.DeviceTime,
		ReceivedAt: ev.ReceivedAt, Source: string(ev.Source), Remote: ev.Remote, DeviceID: ev.DeviceID,
		BadgeID: ev.BadgeID, KeyID: ev.KeyID, Flags: ev.Flags,
	})
	if err != nil {
		return false, fmt.Errorf("insert attendance event %s: %w", ev.ID, err)
	}
	return n == 1, nil
}

func addFlag(ctx context.Context, tx pgx.Tx, q *db.Queries, ev attendance.Event, f attendance.Flag) error {
	flags, added := attendance.WithFlag(ev.Flags, f)
	if !added {
		return nil
	}
	ev.Flags, ev.Version = flags, ev.Version+1
	if err := q.SetEventFlags(ctx, db.SetEventFlagsParams{ID: ev.ID, Flags: ev.Flags, Version: ev.Version}); err != nil {
		return fmt.Errorf("flag attendance event %s: %w", ev.ID, err)
	}
	return publish(ctx, tx, ev)
}

func (s *Store) RecordOwn(ctx context.Context, person uuid.UUID, kind attendance.Kind, source attendance.Source, remote bool) (attendance.Event, error) {
	now := s.now().UTC()
	ev := attendance.Event{
		ID: uuid.Must(uuid.NewV7()), PersonID: person, Kind: kind, At: now, ReceivedAt: now,
		Source: source, Remote: remote, Flags: []string{}, Version: 1,
	}
	err := s.inTx(ctx, func(tx pgx.Tx, q *db.Queries) error {
		if _, err := insert(ctx, q, ev); err != nil {
			return err
		}
		return publish(ctx, tx, ev)
	})
	return ev, err
}

type Key struct {
	ID        uuid.UUID
	PublicKey []byte
}

type RevokedBadge struct {
	ID          uuid.UUID
	RevokedFrom time.Time
}

func (s *Store) KioskConfig(ctx context.Context) ([]Key, []RevokedBadge, error) {
	q := db.New(s.pool)
	keyRows, err := q.UsableBadgeKeys(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("load badge keys: %w", err)
	}
	keys := make([]Key, 0, len(keyRows))
	for _, k := range keyRows {
		keys = append(keys, Key{ID: k.ID, PublicKey: k.PublicKey})
	}
	revokedRows, err := q.RevokedBadges(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("load revoked badges: %w", err)
	}
	revoked := make([]RevokedBadge, 0, len(revokedRows))
	for _, r := range revokedRows {
		if r.RevokedFrom != nil {
			revoked = append(revoked, RevokedBadge{ID: r.ID, RevokedFrom: r.RevokedFrom.UTC()})
		}
	}
	return keys, revoked, nil
}

func event(row db.AttendanceEvent) attendance.Event {
	return attendance.Event{
		ID: row.ID, PersonID: row.PersonID, Kind: attendance.Kind(row.Kind), At: row.At.UTC(), DeviceTime: utc(row.DeviceTime),
		ReceivedAt: row.ReceivedAt.UTC(), Source: attendance.Source(row.Source), Remote: row.Remote,
		DeviceID: row.DeviceID, BadgeID: row.BadgeID, KeyID: row.KeyID, Flags: row.Flags, Version: row.Version,
	}
}

func utc(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

func publish(ctx context.Context, tx pgx.Tx, ev attendance.Event) error {
	e, err := eventOf(ev)
	if err != nil {
		return err
	}
	return events.Enqueue(ctx, tx, e)
}
