package events

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
)

var ErrConsumerRunning = errors.New("consumer of the topic is running")

type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func ResetOffsets(ctx context.Context, pool *pgxpool.Pool, brokers []string, topic string, window bool) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire: %w", err)
	}
	defer conn.Release()
	var locked bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtextextended($1, 0))`, topic).Scan(&locked); err != nil {
		return fmt.Errorf("lock: %w", err)
	}
	if !locked {
		return fmt.Errorf("%w: %s", ErrConsumerRunning, topic)
	}
	defer func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, topic)
	}()
	ends, err := endOffsets(ctx, brokers, topic)
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		for _, q := range []string{
			`DELETE FROM consumer_offsets WHERE topic = $1`,
			`DELETE FROM rebuild_keys WHERE topic = $1`,
			`DELETE FROM consumer_rebuilds WHERE topic = $1`,
		} {
			if _, err := tx.Exec(ctx, q, topic); err != nil {
				return fmt.Errorf("reset %s: %w", topic, err)
			}
		}
		if window {
			return nil
		}
		for p, end := range ends {
			if _, err := tx.Exec(ctx, `INSERT INTO consumer_rebuilds (topic, partition, target) VALUES ($1, $2, $3)`,
				topic, p, end); err != nil {
				return fmt.Errorf("rebuild target: %w", err)
			}
		}
		return nil
	})
}

func endOffsets(ctx context.Context, brokers []string, topic string) (map[int32]int64, error) {
	client, err := kgo.NewClient(kgo.SeedBrokers(brokers...))
	if err != nil {
		return nil, fmt.Errorf("kafka client: %w", err)
	}
	defer client.Close()
	listed, err := kadm.NewClient(client).ListEndOffsets(ctx, topic)
	if err != nil {
		return nil, fmt.Errorf("end offsets: %w", err)
	}
	if listed.Error() != nil {
		return nil, fmt.Errorf("end offsets %s: %w", topic, listed.Error())
	}
	ends := map[int32]int64{}
	listed.Each(func(o kadm.ListedOffset) { ends[o.Partition] = o.Offset })
	if len(ends) == 0 {
		return nil, fmt.Errorf("%w: %s", ErrUnknownTopic, topic)
	}
	return ends, nil
}

func (c *Consumer) rebuildTargets(ctx context.Context) (map[int32]int64, error) {
	rows, err := c.Pool.Query(ctx, `SELECT partition, target FROM consumer_rebuilds WHERE topic = $1`, c.Topic)
	if err != nil {
		return nil, fmt.Errorf("read rebuild: %w", err)
	}
	defer rows.Close()
	var rebuild map[int32]int64
	for rows.Next() {
		var (
			p int32
			t int64
		)
		if err := rows.Scan(&p, &t); err != nil {
			return nil, fmt.Errorf("read rebuild: %w", err)
		}
		if rebuild == nil {
			rebuild = map[int32]int64{}
		}
		rebuild[p] = t
	}
	return rebuild, rows.Err()
}

func (c *Consumer) restartLostRebuild(ctx context.Context, next map[int32]int64) (map[int32]int64, error) {
	started := false
	for _, n := range next {
		started = started || n > 0
	}
	if !started {
		return next, nil
	}
	var seen bool
	if err := c.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM rebuild_keys WHERE topic = $1)`, c.Topic).Scan(&seen); err != nil {
		return nil, fmt.Errorf("read rebuild keys: %w", err)
	}
	if seen {
		return next, nil
	}
	slog.WarnContext(ctx, "rebuild keys lost, rebuilding from the start", "topic", c.Topic)
	if _, err := c.Pool.Exec(ctx, `DELETE FROM consumer_offsets WHERE topic = $1`, c.Topic); err != nil {
		return nil, fmt.Errorf("reset offsets: %w", err)
	}
	return map[int32]int64{}, nil
}

func (c *Consumer) markSeen(ctx context.Context, db execer, batch []Received) error {
	if c.rebuild == nil {
		return nil
	}
	keys := make([][]byte, len(batch))
	for i, r := range batch {
		keys[i] = r.Key
	}
	if _, err := db.Exec(ctx, `INSERT INTO rebuild_keys (topic, key) SELECT $1, k FROM unnest($2::bytea[]) k
ON CONFLICT DO NOTHING`, c.Topic, keys); err != nil {
		return fmt.Errorf("rebuild keys: %w", err)
	}
	return nil
}

func (c *Consumer) finishRebuild(ctx context.Context) error {
	if c.rebuild == nil {
		return nil
	}
	c.mu.Lock()
	for p, target := range c.rebuild {
		if c.next[p] < target {
			c.mu.Unlock()
			return nil
		}
	}
	c.mu.Unlock()
	removed, err := c.sweep(ctx)
	if err != nil {
		return err
	}
	if err := pgx.BeginFunc(ctx, c.Pool, func(tx pgx.Tx) error {
		for _, q := range []string{`DELETE FROM rebuild_keys WHERE topic = $1`, `DELETE FROM consumer_rebuilds WHERE topic = $1`} {
			if _, err := tx.Exec(ctx, q, c.Topic); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("finish rebuild: %w", err)
	}
	c.rebuild = nil
	slog.InfoContext(ctx, "rebuild finished", "topic", c.Topic, "orphans", removed)
	return nil
}

func (c *Consumer) sweep(ctx context.Context) (int, error) {
	if c.CopyKeys == "" {
		return 0, nil
	}
	rows, err := c.Pool.Query(ctx, `SELECT c.k FROM (`+c.CopyKeys+`) c(k)
WHERE NOT EXISTS (SELECT 1 FROM rebuild_keys r WHERE r.topic = $1 AND r.key = convert_to(c.k, 'UTF8'))`, c.Topic)
	if err != nil {
		return 0, fmt.Errorf("orphans: %w", err)
	}
	orphans, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, fmt.Errorf("orphans: %w", err)
	}
	for start := 0; start < len(orphans); start += RepublishBatch {
		chunk := orphans[start:min(start+RepublishBatch, len(orphans))]
		batch := make([]Received, len(chunk))
		for i, k := range chunk {
			batch[i] = Received{Topic: c.Topic, Partition: -1, Offset: -1, Key: []byte(k)}
		}
		if err := pgx.BeginFunc(ctx, c.Pool, func(tx pgx.Tx) error {
			if err := c.Handle(ctx, tx, batch); err != nil {
				return err
			}
			return c.markSeen(ctx, tx, batch)
		}); err != nil {
			return start, fmt.Errorf("orphans: %w", err)
		}
	}
	return len(orphans), nil
}
