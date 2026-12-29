package events

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel/propagation"
)

const Schema = `
CREATE TABLE IF NOT EXISTS outbox (
    id bigserial PRIMARY KEY,
    topic text NOT NULL,
    key bytea NOT NULL,
    ce_id uuid NOT NULL,
    ce_type text NOT NULL,
    ce_source text NOT NULL,
    payload bytea,
    traceparent text,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS consumer_offsets (
    topic text NOT NULL,
    partition integer NOT NULL,
    next_offset bigint NOT NULL,
    saved_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (topic, partition)
);
` + RebuildSchema

const RebuildSchema = `
CREATE TABLE IF NOT EXISTS consumer_rebuilds (
    topic text NOT NULL,
    partition integer NOT NULL,
    target bigint NOT NULL,
    PRIMARY KEY (topic, partition)
);
CREATE UNLOGGED TABLE IF NOT EXISTS rebuild_keys (
    topic text NOT NULL,
    key bytea NOT NULL,
    PRIMARY KEY (topic, key)
);
`

const notifyChannel = "outbox"

type Event struct {
	Topic   string
	Type    string
	Source  string
	Key     []byte
	ID      uuid.UUID
	Payload []byte
}

func Enqueue(ctx context.Context, tx pgx.Tx, e Event) error {
	return EnqueueTo(ctx, tx, pgx.Identifier{"outbox"}, e)
}

func EnqueueTo(ctx context.Context, tx pgx.Tx, outbox pgx.Identifier, e Event) error {
	carrier := propagation.MapCarrier{}
	propagation.TraceContext{}.Inject(ctx, carrier)
	var parent *string
	if tp, ok := carrier["traceparent"]; ok {
		parent = &tp
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO `+outbox.Sanitize()+` (topic, key, ce_id, ce_type, ce_source, payload, traceparent) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		e.Topic, e.Key, e.ID, e.Type, e.Source, e.Payload, parent,
	); err != nil {
		return fmt.Errorf("outbox insert: %w", err)
	}
	if _, err := tx.Exec(ctx, `SELECT pg_notify($1, '')`, notifyChannel); err != nil {
		return fmt.Errorf("outbox notify: %w", err)
	}
	return nil
}
