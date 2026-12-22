package events

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/modules/redpanda"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
)

var (
	brokers  []string
	pgURL    string
	topicSeq atomic.Int64
)

func TestMain(m *testing.M) {
	ctx := context.Background()
	rp, err := redpanda.Run(ctx, "redpandadata/redpanda:v26.2.6")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	broker, err := rp.KafkaSeedBroker(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	brokers = []string{broker}
	pg, err := postgres.Run(ctx, "postgres:18.6", postgres.BasicWaitStrategies())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	pgURL, err = pg.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code := m.Run()
	_ = rp.Terminate(ctx)
	_ = pg.Terminate(ctx)
	os.Exit(code)
}

func database(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, pgURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close(ctx) }()
	name := "t" + strconv.FormatInt(topicSeq.Add(1), 10) + strconv.FormatInt(time.Now().UnixNano(), 36)
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgxpool.ParseConfig(pgURL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, Schema+`CREATE TABLE seen (key text, value text, at_offset bigint);`); err != nil {
		t.Fatal(err)
	}
	return pool
}

func topic(t *testing.T, partitions int32) string {
	t.Helper()
	name := "events-" + strconv.FormatInt(topicSeq.Add(1), 10) + "-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	client := kafka(t)
	if _, err := kadm.NewClient(client).CreateTopic(context.Background(), partitions, 1, nil, name); err != nil {
		t.Fatal(err)
	}
	if _, err := kadm.NewClient(client).CreateTopic(context.Background(), 1, 1, nil, name+".dlq"); err != nil {
		t.Fatal(err)
	}
	return name
}

func kafka(t *testing.T) *kgo.Client {
	t.Helper()
	client, err := kgo.NewClient(kgo.SeedBrokers(brokers...))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client
}

func enqueue(t *testing.T, pool *pgxpool.Pool, topic, key, value string, commit bool) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	e := Event{Topic: topic, Type: "clockwise.test.v1", Source: "test", Key: []byte(key), ID: uuid.New(), Payload: []byte(value)}
	if err := Enqueue(ctx, tx, e); err != nil {
		t.Fatal(err)
	}
	if commit {
		err = tx.Commit(ctx)
	} else {
		err = tx.Rollback(ctx)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func relay(t *testing.T, pool *pgxpool.Pool) context.CancelFunc {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r := &Relay{Pool: pool, Client: kafka(t)}
	done := make(chan struct{})
	go func() { _ = r.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return cancel
}

func recording(ctx context.Context, tx pgx.Tx, batch []Received) error {
	for _, r := range batch {
		if _, err := tx.Exec(ctx, `INSERT INTO seen (key, value, at_offset) VALUES ($1, $2, $3)`,
			string(r.Key), string(r.Payload), r.Offset); err != nil {
			return err
		}
	}
	return nil
}

func consume(t *testing.T, pool *pgxpool.Pool, topic string, handle Handler) (*Consumer, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	c := &Consumer{Pool: pool, Kafka: Kafka{Brokers: brokers}, Topic: topic, Handle: handle,
		RetryDelays: []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}}
	done := make(chan struct{})
	go func() { _ = c.Run(ctx); close(done) }()
	stop := func() { cancel(); <-done }
	t.Cleanup(stop)
	return c, stop
}

func count(t *testing.T, pool *pgxpool.Pool, query string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestOnlyCommittedEventsArePublished(t *testing.T) {
	t.Parallel()
	pool, name := database(t), topic(t, 1)
	enqueue(t, pool, name, "a", "rolled back", false)
	enqueue(t, pool, name, "a", "committed", true)
	relay(t, pool)
	consume(t, pool, name, recording)

	eventually(t, "the committed event", func() bool { return count(t, pool, `SELECT count(*) FROM seen`) == 1 })
	eventually(t, "an empty outbox", func() bool { return count(t, pool, `SELECT count(*) FROM outbox`) == 0 })
	if n := count(t, pool, `SELECT count(*) FROM seen WHERE value = 'rolled back'`); n != 0 {
		t.Fatalf("rolled back event published %d times", n)
	}
}

func TestNilPayloadIsPublishedAsTombstone(t *testing.T) {
	t.Parallel()
	pool, name := database(t), topic(t, 1)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := Enqueue(ctx, tx, Event{Topic: name, Type: "clockwise.test.v1", Source: "test", Key: []byte("gone"), ID: uuid.New()}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	relay(t, pool)
	reader, err := kgo.NewClient(kgo.SeedBrokers(brokers...), kgo.ConsumeTopics(name),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	records := reader.PollFetches(ctx).Records()
	if len(records) != 1 || string(records[0].Key) != "gone" || records[0].Value != nil {
		t.Fatalf("tombstone: %v", records)
	}
}

func TestOrderPerKeyIsKept(t *testing.T) {
	t.Parallel()
	pool, name := database(t), topic(t, 3)
	for i := range 1000 {
		enqueue(t, pool, name, "k"+strconv.Itoa(i%10), fmt.Sprintf("%06d", i), true)
	}
	relay(t, pool)
	consume(t, pool, name, recording)

	eventually(t, "1000 events", func() bool { return count(t, pool, `SELECT count(*) FROM seen`) == 1000 })
	rows, err := pool.Query(context.Background(), `SELECT key, value FROM seen ORDER BY ctid`)
	if err != nil {
		t.Fatal(err)
	}
	last := map[string]string{}
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			t.Fatal(err)
		}
		if value <= last[key] {
			t.Fatalf("key %s: %s after %s", key, value, last[key])
		}
		last[key] = value
	}
	rows.Close()
}

func TestSecondRelayTakesOverWhenTheFirstStops(t *testing.T) {
	t.Parallel()
	pool, name := database(t), topic(t, 1)
	stopFirst := relay(t, pool)
	relay(t, pool)
	consume(t, pool, name, recording)
	enqueue(t, pool, name, "a", "1", true)
	eventually(t, "first event", func() bool { return count(t, pool, `SELECT count(*) FROM seen`) == 1 })
	leaders := count(t, pool, `SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND objid = $1
		AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`, relayLock&0xffffffff)
	if leaders != 1 {
		t.Fatalf("%d relays hold the lock", leaders)
	}

	stopFirst()
	enqueue(t, pool, name, "a", "2", true)

	eventually(t, "event after takeover", func() bool { return count(t, pool, `SELECT count(*) FROM seen`) == 2 })
}

type cancelAfterAcks struct {
	left   atomic.Int64
	cancel context.CancelFunc
}

func (c *cancelAfterAcks) OnProduceRecordUnbuffered(_ *kgo.Record, err error) {
	if err == nil && c.left.Add(-1) == 0 {
		c.cancel()
	}
}

func TestRelayStoppedAfterTheBrokerAckHandsOverWithoutDuplicates(t *testing.T) {
	t.Parallel()
	const events = 1000
	pool, name := database(t), topic(t, 1)
	if _, err := pool.Exec(context.Background(), `INSERT INTO outbox (topic, key, ce_id, ce_type, ce_source, payload)
		SELECT $1, convert_to('k' || i, 'UTF8'), gen_random_uuid(), 'clockwise.test.v1', 'test', convert_to(i::text, 'UTF8')
		FROM generate_series(1, $2) i`, name, events); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	hook := &cancelAfterAcks{cancel: cancel}
	hook.left.Store(events)
	client, err := kgo.NewClient(kgo.SeedBrokers(brokers...), kgo.WithHooks(hook))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	_ = (&Relay{Pool: pool, Client: client}).Run(ctx)

	relay(t, pool)

	eventually(t, "an empty outbox", func() bool { return count(t, pool, `SELECT count(*) FROM outbox`) == 0 })
	ends, err := kadm.NewClient(kafka(t)).ListEndOffsets(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	if end, _ := ends.Lookup(name, 0); end.Offset != events {
		t.Fatalf("%d records on the topic, want %d", end.Offset, events)
	}
}

func TestConsumerResumesFromTheStoredOffset(t *testing.T) {
	t.Parallel()
	pool, name := database(t), topic(t, 1)
	for i := range 1000 {
		enqueue(t, pool, name, "k", strconv.Itoa(i), true)
	}
	relay(t, pool)
	var handled atomic.Int64
	slow := func(ctx context.Context, tx pgx.Tx, batch []Received) error {
		for _, r := range batch {
			if err := recording(ctx, tx, []Received{r}); err != nil {
				return err
			}
		}
		handled.Add(int64(len(batch)))
		return nil
	}
	_, stop := consume(t, pool, name, slow)
	eventually(t, "half of the events", func() bool { return count(t, pool, `SELECT count(*) FROM seen`) >= 500 })
	stop()
	before := count(t, pool, `SELECT count(*) FROM seen`)

	consume(t, pool, name, recording)

	eventually(t, "all events", func() bool { return count(t, pool, `SELECT count(*) FROM seen`) == 1000 })
	if distinct := count(t, pool, `SELECT count(DISTINCT at_offset) FROM seen`); distinct != 1000 {
		t.Fatalf("%d distinct offsets after restart at %d", distinct, before)
	}
}

func TestPoisonEventGoesToTheDeadLetterTopic(t *testing.T) {
	t.Parallel()
	pool, name := database(t), topic(t, 1)
	for _, key := range []string{"a", "poison", "b"} {
		enqueue(t, pool, name, key, key, true)
	}
	relay(t, pool)
	refusing := func(ctx context.Context, tx pgx.Tx, batch []Received) error {
		for _, r := range batch {
			if string(r.Key) == "poison" {
				return errors.New("cannot apply")
			}
		}
		return recording(ctx, tx, batch)
	}
	consume(t, pool, name, refusing)

	eventually(t, "the healthy events", func() bool { return count(t, pool, `SELECT count(*) FROM seen`) == 2 })
	dlq, err := kgo.NewClient(kgo.SeedBrokers(brokers...), kgo.ConsumeTopics(name+".dlq"),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	if err != nil {
		t.Fatal(err)
	}
	defer dlq.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	fetches := dlq.PollFetches(ctx)
	records := fetches.Records()
	if len(records) != 1 || string(records[0].Key) != "poison" {
		t.Fatalf("dead letters: %v", records)
	}
	if !slices.ContainsFunc(records[0].Headers, func(h kgo.RecordHeader) bool {
		return h.Key == "x-error" && string(h.Value) == "cannot apply"
	}) {
		t.Fatalf("no x-error header: %v", records[0].Headers)
	}
}

func TestReadyOnlyAfterCatchingUpSinceStart(t *testing.T) {
	t.Parallel()
	pool, name := database(t), topic(t, 2)
	for i := range 100 {
		enqueue(t, pool, name, strconv.Itoa(i), "x", true)
	}
	relay(t, pool)
	eventually(t, "published events", func() bool { return count(t, pool, `SELECT count(*) FROM outbox`) == 0 })
	release := make(chan struct{})
	gated := func(ctx context.Context, tx pgx.Tx, batch []Received) error {
		<-release
		return recording(ctx, tx, batch)
	}

	c, _ := consume(t, pool, name, gated)

	time.Sleep(500 * time.Millisecond)
	if err := c.Check(context.Background()); !errors.Is(err, ErrNotReady) {
		t.Fatalf("ready before catching up: %v", err)
	}
	close(release)
	eventually(t, "readiness", func() bool { return c.Check(context.Background()) == nil })
}

func TestLeadersDoNotHoldPoolConnections(t *testing.T) {
	t.Parallel()
	cfg := database(t).Config()
	cfg.MaxConns = 2
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	names := []string{topic(t, 1), topic(t, 1), topic(t, 1)}
	for _, name := range names {
		enqueue(t, pool, name, name, "x", true)
	}
	relay(t, pool)
	var consumers []*Consumer
	for _, name := range names {
		c, _ := consume(t, pool, name, recording)
		consumers = append(consumers, c)
	}

	eventually(t, "readiness", func() bool {
		for _, c := range consumers {
			if c.Check(context.Background()) != nil {
				return false
			}
		}
		return true
	})
	eventually(t, "consumed events", func() bool { return count(t, pool, `SELECT count(*) FROM seen`) == len(names) })
}

func TestNoEventIsLostWhenLowerIDsCommitLate(t *testing.T) {
	t.Parallel()
	pool, name := database(t), topic(t, 3)
	relay(t, pool)
	consume(t, pool, name, recording)
	const writers, each = 16, 150
	var wg sync.WaitGroup
	for w := range writers {
		wg.Go(func() {
			ctx := context.Background()
			for i := range each {
				tx, err := pool.Begin(ctx)
				if err != nil {
					t.Error(err)
					return
				}
				key := fmt.Sprintf("w%d-%d", w, i)
				if err := Enqueue(ctx, tx, Event{Topic: name, Type: "clockwise.test.v1", Source: "test", Key: []byte(key), ID: uuid.New(), Payload: []byte(key)}); err != nil {
					t.Error(err)
					return
				}
				time.Sleep(time.Duration(i%7) * time.Millisecond)
				if err := tx.Commit(ctx); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()

	eventually(t, "an empty outbox", func() bool { return count(t, pool, `SELECT count(*) FROM outbox`) == 0 })
	eventually(t, "every event", func() bool { return count(t, pool, `SELECT count(DISTINCT key) FROM seen`) == writers*each })
}

func TestConsumerStartedBeforeItsTopicReadsItOnceCreated(t *testing.T) {
	t.Parallel()
	pool := database(t)
	name := "late-" + strconv.FormatInt(topicSeq.Add(1), 10) + "-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	c, _ := consume(t, pool, name, recording)
	eventually(t, "readiness without the topic", func() bool { return c.Check(context.Background()) == nil })

	adm := kadm.NewClient(kafka(t))
	for _, n := range []string{name, name + ".dlq"} {
		if _, err := adm.CreateTopic(context.Background(), 1, 1, nil, n); err != nil {
			t.Fatal(err)
		}
	}
	enqueue(t, pool, name, "k", "v", true)
	relay(t, pool)

	eventually(t, "the event", func() bool { return count(t, pool, `SELECT count(*) FROM seen`) == 1 })
}
