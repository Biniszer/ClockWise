package events

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func changedItems(t *testing.T, pool *pgxpool.Pool, old, recent int) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `CREATE TABLE items (id text PRIMARY KEY, version bigint NOT NULL, changed_at timestamptz NOT NULL);
CREATE INDEX ON items (changed_at, id)`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO items SELECT 'old' || lpad(i::text, 6, '0'), 1, now() - interval '30 days' FROM generate_series(1, $1) i`, old); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO items SELECT 'new' || lpad(i::text, 6, '0'), 2, now() - interval '1 hour' FROM generate_series(1, $1) i`, recent); err != nil {
		t.Fatal(err)
	}
}

func changedSource(topic string) Source {
	return Source{Topic: topic, Tables: []string{"items"}, Page: func(ctx context.Context, tx pgx.Tx, since time.Time, after string, limit int) ([]Event, string, error) {
		at, key, err := ParseCursor(since, after)
		if err != nil {
			return nil, "", err
		}
		rows, err := tx.Query(ctx, `SELECT id, version, changed_at FROM items WHERE (changed_at, id) > ($1, $2)
ORDER BY changed_at, id LIMIT $3`, at, key, limit)
		if err != nil {
			return nil, "", err
		}
		var (
			page []Event
			last string
		)
		for rows.Next() {
			var (
				id      string
				v       int64
				changed time.Time
			)
			if err := rows.Scan(&id, &v, &changed); err != nil {
				return nil, "", err
			}
			page = append(page, itemEvent(topic, id, v))
			last = Cursor(changed, id)
		}
		return page, last, rows.Err()
	}}
}

func TestRepublishSincePublishesOnlyKeysChangedInTheWindow(t *testing.T) {
	t.Parallel()
	pool := database(t)
	changedItems(t, pool, 2500, 1500)
	window, full := topic(t, 3), topic(t, 3)

	if err := Republish(context.Background(), pool, kafka(t), []Source{changedSource(window)}, time.Now().Add(-RestoreWindow)); err != nil {
		t.Fatal(err)
	}
	if err := Republish(context.Background(), pool, kafka(t), []Source{changedSource(full)}, time.Time{}); err != nil {
		t.Fatal(err)
	}

	got := lastPerKey(t, window)
	if len(got) != 1500 {
		t.Fatalf("window published %d keys, want 1500", len(got))
	}
	for k, v := range got {
		if k[:3] != "new" || v != "2" {
			t.Fatalf("window published %s = %s", k, v)
		}
	}
	if n := len(lastPerKey(t, full)); n != 4000 {
		t.Fatalf("full republish published %d keys, want 4000", n)
	}
}

func TestAutoSinceIsTheLatestChangeMinusTheWindow(t *testing.T) {
	t.Parallel()
	pool := database(t)
	latest := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	for _, q := range []string{
		`CREATE TABLE a (changed_at timestamptz NOT NULL)`,
		`CREATE TABLE b (changed_at timestamptz NOT NULL)`,
		`CREATE TABLE c (id int)`,
		`INSERT INTO a VALUES ($1::timestamptz - interval '2 days')`,
		`INSERT INTO b VALUES ($1), ($1::timestamptz - interval '9 days')`,
	} {
		var args []any
		if q[0] == 'I' {
			args = []any{latest}
		}
		if _, err := pool.Exec(context.Background(), q, args...); err != nil {
			t.Fatal(err)
		}
	}

	since, err := AutoSince(context.Background(), pool, []Source{{Tables: []string{"a"}}, {Tables: []string{"b", "c"}}})

	if err != nil {
		t.Fatal(err)
	}
	if want := latest.Add(-RestoreWindow); !since.Equal(want) {
		t.Fatalf("since %s, want %s", since, want)
	}
}

func TestWindowResetReadsOverTheCopyAndAFullRebuildRemovesOrphansLater(t *testing.T) {
	t.Parallel()
	pool, name := rebuildFixture(t, 300)
	var savedBefore time.Time
	if err := pool.QueryRow(context.Background(), `SELECT now()`).Scan(&savedBefore); err != nil {
		t.Fatal(err)
	}

	if err := ResetOffsets(context.Background(), pool, Kafka{Brokers: brokers}, name, true); err != nil {
		t.Fatal(err)
	}
	_, stop := rebuildConsumer(t, pool, name, copying)

	eventually(t, "the topic read over the copy", func() bool {
		return count(t, pool, `SELECT coalesce(sum(next_offset), 0) FROM consumer_offsets WHERE topic = $1`, name) == 300
	})
	if n := count(t, pool, `SELECT count(*) FROM copy`); n != 301 {
		t.Fatalf("copy has %d keys, want 300 + the orphan", n)
	}
	if n := count(t, pool, `SELECT count(*) FROM consumer_rebuilds WHERE topic = $1`, name) +
		count(t, pool, `SELECT count(*) FROM rebuild_keys WHERE topic = $1`, name); n != 0 {
		t.Fatalf("%d rebuild rows in window mode", n)
	}
	var oldest time.Time
	if err := pool.QueryRow(context.Background(), `SELECT min(saved_at) FROM consumer_offsets WHERE topic = $1`, name).Scan(&oldest); err != nil {
		t.Fatal(err)
	}
	if !oldest.After(savedBefore) {
		t.Fatalf("saved_at %s not after %s", oldest, savedBefore)
	}

	stop()
	if err := ResetOffsets(context.Background(), pool, Kafka{Brokers: brokers}, name, false); err != nil {
		t.Fatal(err)
	}
	rebuildConsumer(t, pool, name, copying)

	eventually(t, "the full rebuild", rebuilt(t, pool, name, 300))
	if n := count(t, pool, `SELECT count(*) FROM copy WHERE key = 'orphan'`); n != 0 {
		t.Fatal("orphan kept after the full rebuild")
	}
}

func TestWindowResetIsRefusedWhileTheConsumerRuns(t *testing.T) {
	t.Parallel()
	pool, name := rebuildFixture(t, 10)
	c, _ := rebuildConsumer(t, pool, name, copying)
	eventually(t, "readiness", func() bool { return c.Check(context.Background()) == nil })

	err := ResetOffsets(context.Background(), pool, Kafka{Brokers: brokers}, name, true)

	if !errors.Is(err, ErrConsumerRunning) {
		t.Fatalf("window reset while running: %v", err)
	}
	if n := count(t, pool, `SELECT count(*) FROM consumer_offsets WHERE topic = $1`, name); n != 2 {
		t.Fatalf("%d offsets left, want 2", n)
	}
}
