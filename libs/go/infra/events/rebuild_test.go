package events

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
)

func items(t *testing.T, pool *pgxpool.Pool, n int) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `CREATE TABLE items (id text PRIMARY KEY, version bigint NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), `INSERT INTO items SELECT lpad(i::text, 6, '0'), 1 FROM generate_series(1, $1) i`, n); err != nil {
		t.Fatal(err)
	}
}

func itemEvent(topic, id string, version int64) Event {
	return Event{Topic: topic, Type: "clockwise.test.v1", Source: "test", Key: []byte(id), ID: uuid.New(),
		Payload: []byte(strconv.FormatInt(version, 10))}
}

func itemSource(topic string) Source {
	return Source{Topic: topic, Tables: []string{"items"}, Page: func(ctx context.Context, tx pgx.Tx, _ time.Time, after string, limit int) ([]Event, string, error) {
		rows, err := tx.Query(ctx, `SELECT id, version FROM items WHERE id > $1 ORDER BY id LIMIT $2`, after, limit)
		if err != nil {
			return nil, "", err
		}
		var (
			page []Event
			last string
		)
		for rows.Next() {
			var v int64
			if err := rows.Scan(&last, &v); err != nil {
				return nil, "", err
			}
			page = append(page, itemEvent(topic, last, v))
		}
		return page, last, rows.Err()
	}}
}

func lastPerKey(t *testing.T, topic string) map[string]string {
	t.Helper()
	ends, err := kadm.NewClient(kafka(t)).ListEndOffsets(context.Background(), topic)
	if err != nil {
		t.Fatal(err)
	}
	total := 0
	ends.Each(func(o kadm.ListedOffset) { total += int(o.Offset) })
	reader, err := kgo.NewClient(kgo.SeedBrokers(brokers...), kgo.ConsumeTopics(topic),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	last, n := map[string]string{}, 0
	for n < total {
		fetches := reader.PollFetches(ctx)
		if ctx.Err() != nil {
			t.Fatalf("read %d of %d records", n, total)
		}
		fetches.EachRecord(func(r *kgo.Record) {
			last[string(r.Key)] = string(r.Value)
			n++
		})
	}
	return last
}

func TestRepublishKeepsTheNewestVersionLastUnderConcurrentWrites(t *testing.T) {
	t.Parallel()
	pool, name := database(t), topic(t, 3)
	items(t, pool, 5000)
	ctx, stop := context.WithCancel(context.Background())
	var (
		writes  sync.WaitGroup
		written atomic.Int64
	)
	writes.Go(func() {
		for i := 0; ctx.Err() == nil; i++ {
			id := strconv.Itoa(1 + i*37%5000)
			id = "000000"[len(id):] + id
			err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				var v int64
				if err := tx.QueryRow(ctx, `UPDATE items SET version = version + 1 WHERE id = $1 RETURNING version`, id).Scan(&v); err != nil {
					return err
				}
				return Enqueue(ctx, tx, itemEvent(name, id, v))
			})
			if err == nil {
				written.Add(1)
			}
		}
	})

	err := Republish(context.Background(), pool, kafka(t), []Source{itemSource(name)}, time.Time{})
	stop()
	writes.Wait()
	if err != nil {
		t.Fatal(err)
	}
	relay(t, pool)
	eventually(t, "an empty outbox", func() bool { return count(t, pool, `SELECT count(*) FROM outbox`) == 0 })

	got := lastPerKey(t, name)
	if written.Load() == 0 {
		t.Fatal("no concurrent writes happened")
	}
	rows, err := pool.Query(context.Background(), `SELECT id, version::text FROM items`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, version string
		if err := rows.Scan(&id, &version); err != nil {
			t.Fatal(err)
		}
		if got[id] != version {
			t.Fatalf("key %s: last record %q, database %q", id, got[id], version)
		}
	}
}

func TestRepublishReturnsAfterItsRowsAreSent(t *testing.T) {
	t.Parallel()
	pool, name := database(t), topic(t, 1)
	items(t, pool, 2500)

	if err := Republish(context.Background(), pool, kafka(t), []Source{itemSource(name)}, time.Time{}); err != nil {
		t.Fatal(err)
	}

	if n := count(t, pool, `SELECT count(*) FROM outbox`); n != 0 {
		t.Fatalf("%d rows left in the outbox", n)
	}
	if got := lastPerKey(t, name); len(got) != 2500 || got["000001"] != "1" {
		t.Fatalf("%d keys on the topic", len(got))
	}
}

func TestSelectRejectsAnUnknownTopic(t *testing.T) {
	t.Parallel()
	sources := []Source{{Topic: "a"}, {Topic: "b"}}
	if got, err := Select(sources, []string{"b"}); err != nil || len(got) != 1 || got[0].Topic != "b" {
		t.Fatalf("select b: %v %v", got, err)
	}
	if _, err := Select(sources, []string{"b", "c"}); !errors.Is(err, ErrUnknownTopic) {
		t.Fatalf("unknown topic: %v", err)
	}
}

func copying(ctx context.Context, tx pgx.Tx, batch []Received) error {
	for _, r := range batch {
		var err error
		if r.Payload == nil {
			_, err = tx.Exec(ctx, `DELETE FROM copy WHERE key = $1`, string(r.Key))
		} else {
			_, err = tx.Exec(ctx, `INSERT INTO copy (key, value) VALUES ($1, $2)
ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, string(r.Key), string(r.Payload))
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func rebuildFixture(t *testing.T, keys int) (*pgxpool.Pool, string) {
	t.Helper()
	pool, name := database(t), topic(t, 2)
	if _, err := pool.Exec(context.Background(), `CREATE TABLE copy (key text PRIMARY KEY, value text NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for i := range keys {
		enqueue(t, pool, name, "k"+strconv.Itoa(i), "v", true)
	}
	relay(t, pool)
	eventually(t, "published events", func() bool { return count(t, pool, `SELECT count(*) FROM outbox`) == 0 })
	if _, err := pool.Exec(context.Background(), `INSERT INTO copy VALUES ('orphan', 'v'), ('k0', 'v')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), `INSERT INTO consumer_offsets VALUES ($1, 0, 999999), ($1, 1, 999999)`, name); err != nil {
		t.Fatal(err)
	}
	return pool, name
}

func rebuildConsumer(t *testing.T, pool *pgxpool.Pool, name string, handle Handler) (*Consumer, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	c := &Consumer{Pool: pool, Kafka: Kafka{Brokers: brokers}, Topic: name, Handle: handle, CopyKeys: `SELECT key FROM copy`}
	done := make(chan struct{})
	go func() { _ = c.Run(ctx); close(done) }()
	stop := func() { cancel(); <-done }
	t.Cleanup(stop)
	return c, stop
}

func rebuilt(t *testing.T, pool *pgxpool.Pool, name string, keys int) func() bool {
	t.Helper()
	return func() bool {
		return count(t, pool, `SELECT count(*) FROM consumer_rebuilds WHERE topic = $1`, name) == 0 &&
			count(t, pool, `SELECT count(*) FROM copy`) == keys
	}
}

func TestResetRebuildsTheCopyAndRemovesOrphans(t *testing.T) {
	t.Parallel()
	pool, name := rebuildFixture(t, 300)

	if err := ResetOffsets(context.Background(), pool, Kafka{Brokers: brokers}, name, false); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	gated := func(ctx context.Context, tx pgx.Tx, batch []Received) error {
		<-release
		return copying(ctx, tx, batch)
	}
	c, _ := rebuildConsumer(t, pool, name, gated)

	eventually(t, "readiness during the rebuild", func() bool { return c.Check(context.Background()) == nil })
	close(release)
	eventually(t, "the rebuilt copy", rebuilt(t, pool, name, 300))
	if n := count(t, pool, `SELECT count(*) FROM copy WHERE key = 'orphan'`); n != 0 {
		t.Fatal("orphan kept")
	}
	if n := count(t, pool, `SELECT count(*) FROM rebuild_keys WHERE topic = $1`, name); n != 0 {
		t.Fatalf("%d rebuild keys left", n)
	}
	if n := count(t, pool, `SELECT sum(next_offset) FROM consumer_offsets WHERE topic = $1`, name); n != 300 {
		t.Fatalf("offsets sum to %d", n)
	}
}

func TestResetIsRefusedWhileTheConsumerRuns(t *testing.T) {
	t.Parallel()
	pool, name := rebuildFixture(t, 10)
	c, _ := rebuildConsumer(t, pool, name, copying)
	eventually(t, "readiness", func() bool { return c.Check(context.Background()) == nil })

	err := ResetOffsets(context.Background(), pool, Kafka{Brokers: brokers}, name, false)

	if !errors.Is(err, ErrConsumerRunning) {
		t.Fatalf("reset while running: %v", err)
	}
	if n := count(t, pool, `SELECT count(*) FROM consumer_rebuilds`); n != 0 {
		t.Fatalf("%d rebuild targets written", n)
	}
}

func TestResetOfAMissingTopicFails(t *testing.T) {
	t.Parallel()
	pool := database(t)
	if err := ResetOffsets(context.Background(), pool, Kafka{Brokers: brokers}, "missing-"+uuid.NewString(), false); err == nil {
		t.Fatal("reset of a missing topic succeeded")
	}
}

func TestRebuildSurvivesRestartAndLostKeys(t *testing.T) {
	t.Parallel()
	pool, name := rebuildFixture(t, 2000)
	if err := ResetOffsets(context.Background(), pool, Kafka{Brokers: brokers}, name, false); err != nil {
		t.Fatal(err)
	}
	var first atomic.Bool
	_, stop := rebuildConsumer(t, pool, name, func(ctx context.Context, tx pgx.Tx, batch []Received) error {
		if first.Swap(true) {
			<-ctx.Done()
			return ctx.Err()
		}
		return copying(ctx, tx, batch)
	})
	eventually(t, "a partial rebuild", func() bool {
		return count(t, pool, `SELECT count(*) FROM rebuild_keys WHERE topic = $1`, name) > 0
	})
	stop()
	if _, err := pool.Exec(context.Background(), `TRUNCATE rebuild_keys`); err != nil {
		t.Fatal(err)
	}

	rebuildConsumer(t, pool, name, copying)

	eventually(t, "the rebuilt copy", rebuilt(t, pool, name, 2000))
	if n := count(t, pool, `SELECT count(*) FROM copy WHERE key = 'orphan'`); n != 0 {
		t.Fatal("orphan kept")
	}
}

func TestResetRightAfterTheConsumerStopsFindsTheLockFree(t *testing.T) {
	t.Parallel()
	pool, name := rebuildFixture(t, 10)
	for i := range 20 {
		_, stop := rebuildConsumer(t, pool, name, copying)
		eventually(t, "the consumer holding the topic", func() bool {
			return errors.Is(ResetOffsets(context.Background(), pool, Kafka{Brokers: brokers}, name, true), ErrConsumerRunning)
		})
		stop()
		if err := ResetOffsets(context.Background(), pool, Kafka{Brokers: brokers}, name, true); err != nil {
			t.Fatalf("round %d: %v", i, err)
		}
	}
}
