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
	relayBatch = 500
	relayPoll  = time.Second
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
	conn, err := r.Pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire: %w", err)
	}
	defer conn.Release()
	var locked bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, relayLock).Scan(&locked); err != nil {
		return fmt.Errorf("lock: %w", err)
	}
	if !locked {
		return nil
	}
	defer func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock($1)`, relayLock)
	}()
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
		_, err = conn.Conn().WaitForNotification(wait)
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
		last    int64
	)
	for rows.Next() {
		var (
			e      Event
			parent *string
			at     time.Time
		)
		if err := rows.Scan(&last, &e.Topic, &e.Key, &e.ID, &e.Type, &e.Source, &e.Payload, &parent, &at); err != nil {
			rows.Close()
			return 0, fmt.Errorf("scan outbox: %w", err)
		}
		records = append(records, record(e, parent, at))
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
	if _, err := r.Pool.Exec(ctx, `DELETE FROM outbox WHERE id <= $1`, last); err != nil {
		return 0, fmt.Errorf("delete outbox: %w", err)
	}
	return len(records), nil
}
