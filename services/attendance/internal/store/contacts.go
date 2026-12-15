package store

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/Biniszer/clockwise/services/attendance/gen/db"
)

const PermissionDevices = "device.manage"

// contactPrecision bounds writes of the last contact: a kiosk polling every few seconds is written once a minute.
const contactPrecision = time.Minute

// TouchDevice records a contact of the device; a batch of events is always written, other requests at most once per
// contactPrecision per process.
func (s *Store) TouchDevice(ctx context.Context, device uuid.UUID, batch bool) error {
	now := s.now().UTC()
	if last, ok := s.touched.Load(device); !batch && ok && now.Sub(last.(time.Time)) < contactPrecision {
		return nil
	}
	if err := db.New(s.pool).TouchDevice(ctx, db.TouchDeviceParams{DeviceID: device, At: now, Batch: batch}); err != nil {
		return fmt.Errorf("touch device %s: %w", device, err)
	}
	s.touched.Store(device, now)
	return nil
}

type DeviceContact struct {
	Device    uuid.UUID
	LastSeen  time.Time
	LastBatch *time.Time
}

func (s *Store) DeviceContacts(ctx context.Context, actor uuid.UUID, devices []uuid.UUID) ([]DeviceContact, error) {
	allowed, err := s.OrganizationWide(ctx, actor, PermissionDevices)
	if err != nil {
		return nil, err
	}
	if !allowed {
		return nil, ErrForbidden
	}
	rows, err := db.New(s.pool).DeviceContacts(ctx, devices)
	if err != nil {
		return nil, fmt.Errorf("device contacts: %w", err)
	}
	out := make([]DeviceContact, 0, len(rows))
	for _, r := range rows {
		out = append(out, DeviceContact{Device: r.DeviceID, LastSeen: r.LastContactAt, LastBatch: r.LastBatchAt})
	}
	return out, nil
}
