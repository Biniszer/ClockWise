package events

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kgo"
)

const (
	RepublishBatch   = 1000
	RepublishBacklog = 100_000
	drainPoll        = 200 * time.Millisecond
	backlogPoll      = 20 * time.Millisecond
)

var ErrUnknownTopic = errors.New("unknown topic")

type Source struct {
	Topic  string
	Tables []string
	Page   func(ctx context.Context, tx pgx.Tx, since time.Time, after string, limit int) (page []Event, last string, err error)
}

func Select(sources []Source, topics []string) ([]Source, error) {
	if len(topics) == 0 {
		return sources, nil
	}
	var chosen []Source
	for _, t := range topics {
		i := slices.IndexFunc(sources, func(s Source) bool { return s.Topic == t })
		if i < 0 {
			return nil, fmt.Errorf("%w: %s", ErrUnknownTopic, t)
		}
		chosen = append(chosen, sources[i])
	}
	return chosen, nil
}

func Republish(ctx context.Context, pool *pgxpool.Pool, client *kgo.Client, sources []Source, since time.Time) error {
	relayCtx, stopRelay := context.WithCancel(ctx)
	relayDone := make(chan struct{})
	go func() {
		_ = (&Relay{Pool: pool, Client: client}).Run(relayCtx)
		close(relayDone)
	}()
	defer func() { stopRelay(); <-relayDone }()

	for _, s := range sources {
		started := time.Now()
		n, err := republishSource(ctx, pool, s, since)
		if err != nil {
			return fmt.Errorf("republish %s: %w", s.Topic, err)
		}
		slog.InfoContext(ctx, "republished", "topic", s.Topic, "since", since, "keys", n, "seconds", time.Since(started).Seconds())
	}
	var last int64
	if err := pool.QueryRow(ctx, `SELECT coalesce(max(id), 0) FROM outbox`).Scan(&last); err != nil {
		return fmt.Errorf("outbox end: %w", err)
	}
	for {
		var pending bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM outbox WHERE id <= $1)`, last).Scan(&pending); err != nil {
			return fmt.Errorf("outbox drain: %w", err)
		}
		if !pending {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(drainPoll):
		}
	}
}

func republishSource(ctx context.Context, pool *pgxpool.Pool, s Source, since time.Time) (int, error) {
	total, after := 0, ""
	lock := `LOCK TABLE ` + strings.Join(s.Tables, ", ") + ` IN SHARE MODE`
	for {
		if err := waitForBacklog(ctx, pool); err != nil {
			return total, err
		}
		var n int
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, lock); err != nil {
				return fmt.Errorf("lock: %w", err)
			}
			page, last, err := s.Page(ctx, tx, since, after, RepublishBatch)
			if err != nil {
				return err
			}
			n, after = len(page), last
			return EnqueueAll(ctx, tx, page)
		})
		if err != nil {
			return total, err
		}
		total += n
		if n < RepublishBatch {
			return total, nil
		}
	}
}

func waitForBacklog(ctx context.Context, pool *pgxpool.Pool) error {
	for {
		var backlog int64
		if err := pool.QueryRow(ctx, `SELECT coalesce(max(id) - min(id), 0) FROM outbox`).Scan(&backlog); err != nil {
			return fmt.Errorf("outbox backlog: %w", err)
		}
		if backlog < RepublishBacklog {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backlogPoll):
		}
	}
}

func EnqueueAll(ctx context.Context, tx pgx.Tx, page []Event) error {
	if len(page) == 0 {
		return nil
	}
	rows := make([][]any, len(page))
	for i, e := range page {
		rows[i] = []any{e.Topic, e.Key, e.ID, e.Type, e.Source, e.Payload}
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"outbox"},
		[]string{"topic", "key", "ce_id", "ce_type", "ce_source", "payload"}, pgx.CopyFromRows(rows)); err != nil {
		return fmt.Errorf("outbox copy: %w", err)
	}
	if _, err := tx.Exec(ctx, `SELECT pg_notify($1, '')`, notifyChannel); err != nil {
		return fmt.Errorf("outbox notify: %w", err)
	}
	return nil
}

const RestoreWindow = 7 * 24 * time.Hour

func Cursor(changedAt time.Time, key string) string {
	return changedAt.UTC().Format(time.RFC3339Nano) + " " + key
}

func ParseCursor(since time.Time, cursor string) (time.Time, string, error) {
	if cursor == "" {
		return since, "", nil
	}
	at, key, ok := strings.Cut(cursor, " ")
	if !ok {
		return time.Time{}, "", fmt.Errorf("cursor %q: no key", cursor)
	}
	t, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return time.Time{}, "", fmt.Errorf("cursor %q: %w", cursor, err)
	}
	return t, key, nil
}

func AutoSince(ctx context.Context, pool *pgxpool.Pool, sources []Source) (time.Time, error) {
	var latest time.Time
	for _, s := range sources {
		for _, t := range s.Tables {
			var has bool
			if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_attribute
				WHERE attrelid = $1::regclass AND attname = 'changed_at' AND NOT attisdropped)`, t).Scan(&has); err != nil {
				return time.Time{}, fmt.Errorf("changed_at in %s: %w", t, err)
			}
			if !has {
				continue
			}
			var at *time.Time
			if err := pool.QueryRow(ctx, `SELECT max(changed_at) FROM `+pgx.Identifier{t}.Sanitize()).Scan(&at); err != nil {
				return time.Time{}, fmt.Errorf("latest change in %s: %w", t, err)
			}
			if at != nil && at.After(latest) {
				latest = *at
			}
		}
	}
	if latest.IsZero() {
		return time.Time{}, nil
	}
	return latest.Add(-RestoreWindow), nil
}
