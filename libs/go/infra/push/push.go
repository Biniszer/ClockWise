package push

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel/trace"

	"github.com/Biniszer/clockwise/libs/go/infra/auth"
	"github.com/Biniszer/clockwise/libs/go/infra/events"
)

const (
	Channel    = "person_changed"
	MaxPersons = 500
	DefaultMax = 1000
	pingEvery  = 20 * time.Second
	minDelay   = 100 * time.Millisecond
	maxDelay   = 10 * time.Second
)

func Notify(ctx context.Context, tx pgx.Tx, persons []uuid.UUID) error {
	if len(persons) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `SELECT pg_notify('`+Channel+`', p::text) FROM (SELECT DISTINCT unnest($1::uuid[]) p) s`, persons); err != nil {
		return fmt.Errorf("notify: %w", err)
	}
	return nil
}

func Notifying(handle events.Handler, person func(events.Received) (uuid.UUID, bool)) events.Handler {
	return func(ctx context.Context, tx pgx.Tx, batch []events.Received) error {
		if err := handle(ctx, tx, batch); err != nil {
			return err
		}
		if !events.Live(ctx) {
			return nil
		}
		var persons []uuid.UUID
		for _, r := range batch {
			if p, ok := person(r); ok {
				persons = append(persons, p)
			}
		}
		return Notify(ctx, tx, persons)
	}
}

type subscriber struct {
	mu      sync.Mutex
	pending map[uuid.UUID]struct{}
	wake    chan struct{}
}

func (s *subscriber) add(id uuid.UUID) {
	s.mu.Lock()
	s.pending[id] = struct{}{}
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *subscriber) take() []uuid.UUID {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := make([]uuid.UUID, 0, len(s.pending))
	for id := range s.pending {
		ids = append(ids, id)
	}
	clear(s.pending)
	slices.SortFunc(ids, compare)
	return ids
}

func compare(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) }

type Hub struct {
	config *pgx.ConnConfig
	max    int
	done   chan struct{}

	mu   sync.Mutex
	subs map[uuid.UUID]map[*subscriber]struct{}
	open int
}

func MaxStreams(name string, lookup func(string) (string, bool)) (int, error) {
	raw, ok := lookup(name)
	if !ok || strings.TrimSpace(raw) == "" {
		return DefaultMax, nil
	}
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n < 1 {
		return 0, fmt.Errorf("invalid configuration:\n%s: integer >= 1", name)
	}
	return n, nil
}

func NewHub(config *pgx.ConnConfig, maxStreams int) *Hub {
	return &Hub{config: config, max: maxStreams, done: make(chan struct{}), subs: map[uuid.UUID]map[*subscriber]struct{}{}}
}

func (h *Hub) Run(ctx context.Context) error {
	defer close(h.done)
	delay := minDelay
	for {
		err := h.listen(ctx, &delay)
		if ctx.Err() != nil {
			return nil
		}
		slog.WarnContext(ctx, "listen "+Channel, "error", err, "retry", delay)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(delay):
		}
		delay = min(delay*2, maxDelay)
	}
}

func (h *Hub) listen(ctx context.Context, delay *time.Duration) error {
	conn, err := pgx.ConnectConfig(ctx, h.config.Copy())
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	if _, err := conn.Exec(ctx, "LISTEN "+Channel); err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	*delay = minDelay
	h.broadcast()
	for {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			return fmt.Errorf("wait: %w", err)
		}
		id, err := uuid.Parse(n.Payload)
		if err != nil {
			slog.WarnContext(ctx, "notification without person id", "payload", n.Payload)
			continue
		}
		h.send(id)
	}
}

func (h *Hub) send(id uuid.UUID) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for s := range h.subs[id] {
		s.add(id)
	}
}

func (h *Hub) broadcast() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for id, subs := range h.subs {
		for s := range subs {
			s.add(id)
		}
	}
}

func (h *Hub) subscribe(persons []uuid.UUID) (*subscriber, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.open >= h.max {
		return nil, false
	}
	h.open++
	s := &subscriber{pending: map[uuid.UUID]struct{}{}, wake: make(chan struct{}, 1)}
	for _, id := range persons {
		if h.subs[id] == nil {
			h.subs[id] = map[*subscriber]struct{}{}
		}
		h.subs[id][s] = struct{}{}
	}
	return s, true
}

func (h *Hub) unsubscribe(s *subscriber, persons []uuid.UUID) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.open--
	for _, id := range persons {
		delete(h.subs[id], s)
		if len(h.subs[id]) == 0 {
			delete(h.subs, id)
		}
	}
}

func (h *Hub) Serve(w http.ResponseWriter, r *http.Request, persons []uuid.UUID) {
	persons = slices.Clone(persons)
	slices.SortFunc(persons, compare)
	persons = slices.Compact(persons)
	s, ok := h.subscribe(persons)
	if !ok {
		problem(w, r, http.StatusServiceUnavailable, "too_many_streams")
		return
	}
	defer h.unsubscribe(s, persons)
	var expired <-chan time.Time
	if exp, ok := auth.Expiry(r.Context()); ok {
		t := time.NewTimer(time.Until(exp))
		defer t.Stop()
		expired = t.C
	}
	rc := http.NewResponseController(w)
	if err := errors.Join(rc.SetReadDeadline(time.Time{}), rc.SetWriteDeadline(time.Time{})); err != nil {
		slog.WarnContext(r.Context(), "stream keeps server timeouts", "error", err)
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	write := func(event string) bool {
		if _, err := fmt.Fprint(w, event); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	if !write(message("ready", map[string]any{"personIds": persons})) {
		return
	}
	ping := time.NewTicker(pingEvery)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-h.done:
			return
		case <-expired:
			return
		case <-ping.C:
			if !write(": ping\n\n") {
				return
			}
		case <-s.wake:
			for _, id := range s.take() {
				if !write(message("changed", map[string]any{"personId": id})) {
					return
				}
			}
		}
	}
}

func message(event string, data any) string {
	raw, _ := json.Marshal(data)
	return "event: " + event + "\ndata: " + string(raw) + "\n\n"
}

func problem(w http.ResponseWriter, r *http.Request, status int, code string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type":    "about:blank",
		"title":   http.StatusText(status),
		"status":  status,
		"code":    code,
		"traceId": trace.SpanContextFromContext(r.Context()).TraceID().String(),
	})
}
