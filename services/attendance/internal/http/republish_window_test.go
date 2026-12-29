package http

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Biniszer/clockwise/libs/go/infra/events"
	orgv1 "github.com/Biniszer/clockwise/services/attendance/gen/proto/clockwise/organization/v1"
	"github.com/Biniszer/clockwise/services/attendance/internal/store"
)

func TestW01W02RepublishSincePublishesOnlyEventsChangedInTheWindow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t, nil)
	seed := emptyRedpanda(t)
	kiosk := e.device(orgv1.DeviceStatus_DEVICE_STATUS_ACTIVE, nil)
	person := uuid.Must(uuid.NewV7())
	old, updated := e.scan(person, e.badge(person, 1, nil), at(8, 0)), e.scan(person, e.badge(person, 2, nil), at(16, 0))
	e.submit(kiosk, old, updated)
	err := pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE attendance_events SET changed_at = now() - interval '30 days'`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var before time.Time
	if err := e.pool.QueryRow(ctx, `UPDATE attendance_events SET version = version + 1 WHERE id = $1 RETURNING changed_at`, updated.id).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if time.Since(before) > time.Minute {
		t.Fatalf("update left changed_at at %s", before)
	}
	if _, err := e.pool.Exec(ctx, `DELETE FROM outbox`); err != nil {
		t.Fatal(err)
	}

	since := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	if err := events.RepublishCommand(ctx, e.pool, events.Kafka{Brokers: seed}, []string{"--since", since}, store.Sources(), store.EnsureTopics); err != nil {
		t.Fatal(err)
	}

	got := records(t, seed, store.TopicEvents)
	if _, ok := got[updated.id.String()]; len(got) != 1 || !ok {
		t.Fatalf("republished %d events, want only %s", len(got), updated.id)
	}
}
