package events

import (
	"context"
	"strconv"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
)

type liveness struct {
	mu   sync.Mutex
	seen map[string]bool
}

func (l *liveness) handle(next Handler) Handler {
	return func(ctx context.Context, tx pgx.Tx, batch []Received) error {
		l.mu.Lock()
		for _, r := range batch {
			l.seen[string(r.Key)] = Live(ctx)
		}
		l.mu.Unlock()
		return next(ctx, tx, batch)
	}
}

func (l *liveness) of(key string) (live, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	live, ok = l.seen[key]
	return live, ok
}

func (l *liveness) anyLive() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, live := range l.seen {
		if live {
			return true
		}
	}
	return false
}

func TestBatchesAreLiveOnlyAfterCatchingUpWithTheEndFromTheTakeover(t *testing.T) {
	t.Parallel()
	pool, name := database(t), topic(t, 1)
	for i := range 50 {
		enqueue(t, pool, name, "old"+strconv.Itoa(i), "v", true)
	}
	relay(t, pool)
	eventually(t, "published events", func() bool { return count(t, pool, `SELECT count(*) FROM outbox`) == 0 })
	l := &liveness{seen: map[string]bool{}}
	c, _ := consume(t, pool, name, l.handle(recording))
	eventually(t, "readiness", func() bool { return c.Check(context.Background()) == nil })
	if l.anyLive() {
		t.Fatal("catch-up batch marked live")
	}

	enqueue(t, pool, name, "new", "v", true)
	eventually(t, "the new event", func() bool { _, ok := l.of("new"); return ok })
	if live, _ := l.of("new"); !live {
		t.Fatal("event after catching up not live")
	}
}

func TestRebuildIsNeverLive(t *testing.T) {
	t.Parallel()
	pool, name := rebuildFixture(t, 100)
	if err := ResetOffsets(context.Background(), pool, Kafka{Brokers: brokers}, name, false); err != nil {
		t.Fatal(err)
	}
	l := &liveness{seen: map[string]bool{}}
	rebuildConsumer(t, pool, name, l.handle(copying))
	eventually(t, "the rebuilt copy", rebuilt(t, pool, name, 100))
	if l.anyLive() {
		t.Fatal("rebuild batch marked live")
	}

	enqueue(t, pool, name, "after", "v", true)
	eventually(t, "the event after the rebuild", func() bool { _, ok := l.of("after"); return ok })
	if live, _ := l.of("after"); !live {
		t.Fatal("event after the rebuild not live")
	}
}
