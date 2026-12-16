package events

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
)

type Handler func(ctx context.Context, tx pgx.Tx, batch []Received) error

var DefaultRetryDelays = []time.Duration{100 * time.Millisecond, time.Second, 5 * time.Second}

var ErrNotReady = errors.New("consumer has not caught up since start")

type Consumer struct {
	Pool        *pgxpool.Pool
	Brokers     []string
	Topic       string
	Handle      Handler
	RetryDelays []time.Duration

	CopyKeys string

	ready   atomic.Bool
	mu      sync.Mutex
	next    map[int32]int64
	target  map[int32]int64
	rebuild map[int32]int64
}

func (c *Consumer) Check(context.Context) error {
	if c.ready.Load() {
		return nil
	}
	return ErrNotReady
}

func (c *Consumer) Run(ctx context.Context) error {
	for {
		err := c.lead(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			slog.ErrorContext(ctx, "consumer", "topic", c.Topic, "error", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Second):
		}
	}
}

func (c *Consumer) lead(ctx context.Context) error {
	pooled, err := c.Pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire: %w", err)
	}
	conn := pooled.Hijack()
	var locked bool
	defer func() {
		quiet := context.WithoutCancel(ctx)
		if locked {
			_, _ = conn.Exec(quiet, `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, c.Topic)
		}
		_ = conn.Close(quiet)
	}()
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtextextended($1, 0))`, c.Topic).Scan(&locked); err != nil {
		return fmt.Errorf("lock: %w", err)
	}
	if !locked {
		c.ready.Store(true)
		return nil
	}

	next, err := c.storedOffsets(ctx)
	if err != nil {
		return err
	}
	if c.rebuild, err = c.rebuildTargets(ctx); err != nil {
		return err
	}
	if c.rebuild != nil {
		if next, err = c.restartLostRebuild(ctx, next); err != nil {
			return err
		}
		c.ready.Store(true)
	}
	client, err := kgo.NewClient(kgo.SeedBrokers(c.Brokers...))
	if err != nil {
		return fmt.Errorf("kafka client: %w", err)
	}
	ends, err := kadm.NewClient(client).ListEndOffsets(ctx, c.Topic)
	client.Close()
	if err != nil {
		return fmt.Errorf("end offsets: %w", err)
	}
	if err := ends.Error(); err != nil {
		if errors.Is(err, kerr.UnknownTopicOrPartition) {
			c.ready.Store(true)
		}
		return fmt.Errorf("end offsets: %w", err)
	}
	start := map[int32]kgo.Offset{}
	target := map[int32]int64{}
	ends.Each(func(o kadm.ListedOffset) {
		target[o.Partition] = o.Offset
		if n, ok := next[o.Partition]; ok {
			start[o.Partition] = kgo.NewOffset().At(n)
		} else {
			start[o.Partition] = kgo.NewOffset().AtStart()
		}
	})
	c.mu.Lock()
	c.next, c.target = next, target
	c.mu.Unlock()
	c.updateReady()

	consumer, err := kgo.NewClient(
		kgo.SeedBrokers(c.Brokers...),
		kgo.ConsumePartitions(map[string]map[int32]kgo.Offset{c.Topic: start}),
	)
	if err != nil {
		return fmt.Errorf("kafka consumer: %w", err)
	}
	defer consumer.Close()
	for {
		if err := c.finishRebuild(ctx); err != nil {
			return err
		}
		fetches := consumer.PollFetches(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err := fetches.Err0(); err != nil {
			return fmt.Errorf("fetch: %w", err)
		}
		var failed error
		fetches.EachPartition(func(p kgo.FetchTopicPartition) {
			if failed != nil || len(p.Records) == 0 {
				return
			}
			failed = c.process(ctx, consumer, p.Partition, p.Records)
		})
		if failed != nil {
			return failed
		}
	}
}

func (c *Consumer) storedOffsets(ctx context.Context) (map[int32]int64, error) {
	rows, err := c.Pool.Query(ctx, `SELECT partition, next_offset FROM consumer_offsets WHERE topic = $1`, c.Topic)
	if err != nil {
		return nil, fmt.Errorf("read offsets: %w", err)
	}
	next := map[int32]int64{}
	for rows.Next() {
		var (
			p int32
			o int64
		)
		if err := rows.Scan(&p, &o); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read offsets: %w", err)
		}
		next[p] = o
	}
	rows.Close()
	return next, rows.Err()
}

func (c *Consumer) process(ctx context.Context, client *kgo.Client, partition int32, records []*kgo.Record) error {
	batch := make([]Received, len(records))
	for i, r := range records {
		batch[i] = received(r)
	}
	if err := c.commit(ctx, partition, batch); err == nil {
		return nil
	}
	for _, one := range batch {
		if err := c.single(ctx, client, partition, one); err != nil {
			return err
		}
	}
	return nil
}

func (c *Consumer) single(ctx context.Context, client *kgo.Client, partition int32, r Received) error {
	delays := c.RetryDelays
	if delays == nil {
		delays = DefaultRetryDelays
	}
	err := c.commit(ctx, partition, []Received{r})
	for _, d := range delays {
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(d):
		}
		err = c.commit(ctx, partition, []Received{r})
	}
	if err == nil {
		return nil
	}
	slog.WarnContext(ctx, "event to dead letter topic", "topic", c.Topic, "offset", r.Offset, "ce_id", r.ID, "error", err)
	dead := &kgo.Record{Topic: c.Topic + ".dlq", Key: r.Key, Value: r.Payload, Headers: append(
		append([]kgo.RecordHeader(nil), r.record.Headers...),
		kgo.RecordHeader{Key: "x-error", Value: []byte(err.Error())},
	)}
	if err := client.ProduceSync(ctx, dead).FirstErr(); err != nil {
		return fmt.Errorf("dead letter: %w", err)
	}
	if err := c.markSeen(ctx, c.Pool, []Received{r}); err != nil {
		return err
	}
	return c.saveOffset(ctx, partition, r.Offset+1)
}

func (c *Consumer) commit(ctx context.Context, partition int32, batch []Received) error {
	tx, err := c.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if c.caughtUp() {
		ctx = context.WithValue(ctx, liveKey{}, true)
	}
	if err := c.Handle(ctx, tx, batch); err != nil {
		return err
	}
	if err := c.markSeen(ctx, tx, batch); err != nil {
		return err
	}
	next := batch[len(batch)-1].Offset + 1
	if err := upsertOffset(ctx, tx, c.Topic, partition, next); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	c.advance(partition, next)
	return nil
}

func (c *Consumer) saveOffset(ctx context.Context, partition int32, next int64) error {
	if _, err := c.Pool.Exec(ctx, upsertOffsetSQL, c.Topic, partition, next); err != nil {
		return fmt.Errorf("save offset: %w", err)
	}
	c.advance(partition, next)
	return nil
}

const upsertOffsetSQL = `INSERT INTO consumer_offsets (topic, partition, next_offset) VALUES ($1, $2, $3)
ON CONFLICT (topic, partition) DO UPDATE SET next_offset = EXCLUDED.next_offset, saved_at = now()`

func upsertOffset(ctx context.Context, tx pgx.Tx, topic string, partition int32, next int64) error {
	if _, err := tx.Exec(ctx, upsertOffsetSQL, topic, partition, next); err != nil {
		return fmt.Errorf("save offset: %w", err)
	}
	return nil
}

func (c *Consumer) advance(partition int32, next int64) {
	c.mu.Lock()
	c.next[partition] = next
	c.mu.Unlock()
	c.updateReady()
}

func (c *Consumer) updateReady() {
	if c.ready.Load() {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for p, end := range c.target {
		if c.next[p] < end {
			return
		}
	}
	c.ready.Store(true)
}

type liveKey struct{}

func Live(ctx context.Context) bool {
	live, _ := ctx.Value(liveKey{}).(bool)
	return live
}

func (c *Consumer) caughtUp() bool {
	if c.rebuild != nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for p, end := range c.target {
		if c.next[p] < end {
			return false
		}
	}
	return true
}
