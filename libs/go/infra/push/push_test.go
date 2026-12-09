package push

import (
	"bufio"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/Biniszer/clockwise/libs/go/infra/auth"
)

var pgURL string

func TestMain(m *testing.M) {
	ctx := context.Background()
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
	_ = pg.Terminate(ctx)
	os.Exit(code)
}

type fixture struct {
	pool   *pgxpool.Pool
	hub    *Hub
	app    string
	server *httptest.Server
	stop   context.CancelFunc
	done   chan struct{}
}

func start(t *testing.T, maxStreams int, expiry time.Duration) *fixture {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), pgURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	config := pool.Config().ConnConfig.Copy()
	config.RuntimeParams["application_name"] = "hub-" + uuid.NewString()[:8]
	hub := NewHub(config, maxStreams)
	ctx, stop := context.WithCancel(context.Background())
	f := &fixture{pool: pool, hub: hub, app: config.RuntimeParams["application_name"], stop: stop, done: make(chan struct{})}
	go func() { _ = hub.Run(ctx); close(f.done) }()
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var persons []uuid.UUID
		for _, p := range r.URL.Query()["person"] {
			persons = append(persons, uuid.MustParse(p))
		}
		ctx := r.Context()
		if expiry > 0 {
			ctx = auth.WithExpiry(ctx, time.Now().Add(expiry))
		}
		hub.Serve(w, r.WithContext(ctx), persons)
	}))
	t.Cleanup(func() { stop(); <-f.done; f.server.Close() })
	listening(t, f)
	return f
}

type stream struct {
	resp   *http.Response
	events chan string
}

func (f *fixture) open(t *testing.T, persons ...uuid.UUID) *stream {
	t.Helper()
	q := make([]string, len(persons))
	for i, p := range persons {
		q[i] = "person=" + p.String()
	}
	resp, err := http.Get(f.server.URL + "?" + strings.Join(q, "&")) //nolint:noctx
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	s := &stream{resp: resp, events: make(chan string, 64)}
	if resp.StatusCode != http.StatusOK {
		close(s.events)
		return s
	}
	go func() {
		defer close(s.events)
		scanner := bufio.NewScanner(resp.Body)
		var event string
		for scanner.Scan() {
			line := scanner.Text()
			switch {
			case strings.HasPrefix(line, "event: "):
				event = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				s.events <- event + " " + strings.TrimPrefix(line, "data: ")
			}
		}
		_ = scanner.Err()
	}()
	return s
}

func (s *stream) next(t *testing.T) string {
	t.Helper()
	select {
	case e, ok := <-s.events:
		if !ok {
			t.Fatal("stream closed")
		}
		return e
	case <-time.After(5 * time.Second):
		t.Fatal("no event")
	}
	return ""
}

func (s *stream) quiet(t *testing.T, d time.Duration) {
	t.Helper()
	select {
	case e, ok := <-s.events:
		if ok {
			t.Fatalf("unexpected event %s", e)
		}
	case <-time.After(d):
	}
}

func (s *stream) closed(t *testing.T) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case _, ok := <-s.events:
			if !ok {
				return
			}
		case <-deadline:
			t.Fatal("stream still open")
		}
	}
}

func (f *fixture) notify(t *testing.T, persons ...uuid.UUID) {
	t.Helper()
	if err := pgx.BeginFunc(context.Background(), f.pool, func(tx pgx.Tx) error {
		return Notify(context.Background(), tx, persons)
	}); err != nil {
		t.Fatal(err)
	}
}

func changed(id uuid.UUID) string { return `changed {"personId":"` + id.String() + `"}` }

func listening(t *testing.T, f *fixture) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var n int
		if err := f.pool.QueryRow(context.Background(),
			`SELECT count(*) FROM pg_stat_activity WHERE application_name = $1 AND query = 'LISTEN `+Channel+`'`, f.app).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("hub not listening")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestChangedReachesOnlyTheSubscribedPerson(t *testing.T) {
	f := start(t, 10, 0)
	a, b, other := uuid.New(), uuid.New(), uuid.New()
	s := f.open(t, a, b)
	if got := s.next(t); !strings.HasPrefix(got, `ready {"personIds":[`) || !strings.Contains(got, a.String()) || !strings.Contains(got, b.String()) {
		t.Fatalf("ready = %s", got)
	}
	listening(t, f)
	s.quiet(t, 200*time.Millisecond)

	f.notify(t, other)
	f.notify(t, a, a)
	if got := s.next(t); got != changed(a) {
		t.Fatalf("got %s", got)
	}
	s.quiet(t, 300*time.Millisecond)
}

func TestNotificationIsSentOnlyOnCommit(t *testing.T) {
	f := start(t, 10, 0)
	a := uuid.New()
	s := f.open(t, a)
	s.next(t)
	s.quiet(t, 200*time.Millisecond)

	tx, err := f.pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := Notify(context.Background(), tx, []uuid.UUID{a}); err != nil {
		t.Fatal(err)
	}
	_ = tx.Rollback(context.Background())
	s.quiet(t, 300*time.Millisecond)
}

func TestLostListenConnectionNotifiesEverySubscriberAfterReturn(t *testing.T) {
	f := start(t, 10, 0)
	a, b := uuid.New(), uuid.New()
	sa, sb := f.open(t, a), f.open(t, b)
	sa.next(t)
	sb.next(t)
	sa.quiet(t, 200*time.Millisecond)
	sb.quiet(t, 0)

	if _, err := f.pool.Exec(context.Background(),
		`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE application_name = $1`, f.app); err != nil {
		t.Fatal(err)
	}
	if got := sa.next(t); got != changed(a) {
		t.Fatalf("a got %s", got)
	}
	if got := sb.next(t); got != changed(b) {
		t.Fatalf("b got %s", got)
	}
	listening(t, f)
	f.notify(t, b)
	if got := sb.next(t); got != changed(b) {
		t.Fatalf("b after return got %s", got)
	}
}

func TestStreamsOverTheLimitAreRefused(t *testing.T) {
	f := start(t, 2, 0)
	f.open(t, uuid.New()).next(t)
	f.open(t, uuid.New()).next(t)
	if s := f.open(t, uuid.New()); s.resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("third stream status %d", s.resp.StatusCode)
	}
}

func TestStreamClosesWhenTheTokenExpires(t *testing.T) {
	f := start(t, 10, 300*time.Millisecond)
	s := f.open(t, uuid.New())
	s.next(t)
	s.closed(t)
}

func TestStopClosesStreamsWithoutWaitingForPing(t *testing.T) {
	f := start(t, 10, 0)
	s := f.open(t, uuid.New())
	s.next(t)
	f.stop()
	s.closed(t)
}

func TestMaxStreams(t *testing.T) {
	env := func(v string, ok bool) func(string) (string, bool) {
		return func(string) (string, bool) { return v, ok }
	}
	for _, c := range []struct {
		value string
		set   bool
		want  int
		fails bool
	}{{"", false, DefaultMax, false}, {"2", true, 2, false}, {"0", true, 0, true}, {"x", true, 0, true}} {
		got, err := MaxStreams("X_SSE_MAX", env(c.value, c.set))
		if (err != nil) != c.fails || got != c.want {
			t.Errorf("%q: got %d, %v", c.value, got, err)
		}
	}
}
