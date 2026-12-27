package events

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kgo"
)

const (
	relayLock  = 0x0C10_C000_0001
	relayBatch = 5000
	relayPoll  = time.Second
	relayKey   = `$1::bigint + CASE current_schema() WHEN 'public' THEN 0 ELSE hashtext(current_schema()) END`
)

type Relay struct {
	Pool   *pgxpool.Pool
	Client *kgo.Client
}

func (r *Relay) Run(ctx context.Context) error {
	for {
		err := r.lead(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			slog.ErrorContext(ctx, "outbox relay", "error", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(relayPoll):
		}
	}
}

func (r *Relay) lead(ctx context.Context) error {
	pooled, err := r.Pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire: %w", err)
	}
	conn := pooled.Hijack()
	var locked bool
	defer func() {
		quiet := context.WithoutCancel(ctx)
		if locked {
			_, _ = conn.Exec(quiet, `SELECT pg_advisory_unlock(`+relayKey+`)`, relayLock)
		}
		_ = conn.Close(quiet)
	}()
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(`+relayKey+`)`, relayLock).Scan(&locked); err != nil {
		return fmt.Errorf("lock: %w", err)
	}
	if !locked {
		return nil
	}
	if _, err := conn.Exec(ctx, `LISTEN `+notifyChannel); err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	for {
		sent, err := r.drain(ctx)
		if err != nil {
			return err
		}
		if sent == relayBatch {
			continue
		}
		wait, cancel := context.WithTimeout(ctx, relayPoll)
		_, err = conn.WaitForNotification(wait)
		cancel()
		if err != nil && !errors.Is(err, context.DeadlineExceeded) {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("wait: %w", err)
		}
	}
}

func (r *Relay) drain(ctx context.Context) (int, error) {
	rows, err := r.Pool.Query(ctx,
		`SELECT id, topic, key, ce_id, ce_type, ce_source, payload, traceparent, created_at FROM outbox ORDER BY id LIMIT $1`,
		relayBatch)
	if err != nil {
		return 0, fmt.Errorf("read outbox: %w", err)
	}
	var (
		records []*kgo.Record
		sent    []int64
	)
	for rows.Next() {
		var (
			id     int64
			e      Event
			parent *string
			at     time.Time
		)
		if err := rows.Scan(&id, &e.Topic, &e.Key, &e.ID, &e.Type, &e.Source, &e.Payload, &parent, &at); err != nil {
			rows.Close()
			return 0, fmt.Errorf("scan outbox: %w", err)
		}
		records = append(records, record(e, parent, at))
		sent = append(sent, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("read outbox: %w", err)
	}
	if len(records) == 0 {
		return 0, nil
	}
	if err := r.Client.ProduceSync(ctx, records...).FirstErr(); err != nil {
		return 0, fmt.Errorf("produce: %w", err)
	}
	if _, err := r.Pool.Exec(context.WithoutCancel(ctx), `DELETE FROM outbox WHERE id = ANY($1)`, sent); err != nil {
		return 0, fmt.Errorf("delete outbox: %w", err)
	}
	return len(records), nil
}
