package http

import (
	"bufio"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/testcontainers/testcontainers-go/modules/redpanda"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"

	"github.com/Biniszer/clockwise/libs/go/infra/events"
	"github.com/Biniszer/clockwise/libs/go/infra/push"
	absv1 "github.com/Biniszer/clockwise/services/schedules/gen/proto/clockwise/absences/v1"
	"github.com/Biniszer/clockwise/services/schedules/internal/store"
)

type stream struct {
	status int
	events chan string
}

func (e env) watch(bearer string, persons ...uuid.UUID) *stream {
	e.t.Helper()
	q := make([]string, len(persons))
	for i, p := range persons {
		q[i] = "person=" + p.String()
	}
	req, err := http.NewRequestWithContext(context.Background(), "GET", e.url+"/v1/changes?"+strings.Join(q, "&"), nil)
	if err != nil {
		e.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { _ = resp.Body.Close() })
	s := &stream{status: resp.StatusCode, events: make(chan string, 64)}
	if resp.StatusCode != http.StatusOK {
		close(s.events)
		return s
	}
	go func() {
		defer close(s.events)
		scanner := bufio.NewScanner(resp.Body)
		event := ""
		for scanner.Scan() {
			if v, ok := strings.CutPrefix(scanner.Text(), "event: "); ok {
				event = v
			} else if v, ok := strings.CutPrefix(scanner.Text(), "data: "); ok {
				s.events <- event + " " + v
			}
		}
		_ = scanner.Err()
	}()
	return s
}

func (s *stream) next(t *testing.T) string {
	t.Helper()
	select {
	case got, ok := <-s.events:
		if !ok {
			t.Fatal("stream closed")
		}
		return got
	case <-time.After(2 * time.Second):
		t.Fatal("no event within 2 s")
	}
	return ""
}

func (s *stream) quiet(t *testing.T) {
	t.Helper()
	select {
	case got, ok := <-s.events:
		if ok {
			t.Fatalf("unexpected %s", got)
		}
	case <-time.After(300 * time.Millisecond):
	}
}

func (s *stream) ready(t *testing.T) *stream {
	t.Helper()
	if got := s.next(t); !strings.HasPrefix(got, "ready ") {
		t.Fatalf("first event %s", got)
	}
	s.quiet(t)
	return s
}

func changed(person uuid.UUID) string { return `changed {"personId":"` + person.String() + `"}` }

func TestPU01PublicationNotifiesOnlyThePublishedPerson(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	m := e.manager("piotr", organizationScope())
	anna, ewa := e.person("anna"), e.person("ewa")
	a := e.employment(anna, e.a, nil)
	e.employment(ewa, e.a, nil)
	s := e.watch(m, anna, ewa).ready(t)

	e.save(m, draft(a, "2026-06-03", shift{"06:00", "14:00", nil}))
	if got := s.next(t); got != changed(anna) {
		t.Fatalf("after draft %s", got)
	}
	s.quiet(t)
	e.publish(m, e.a, "2026-06-01", "2026-06-30", false).expect(t, http.StatusOK)
	if got := s.next(t); got != changed(anna) {
		t.Fatalf("after publication %s", got)
	}
	s.quiet(t)

	own := e.watch(token("anna"), anna).ready(t)
	e.call("PUT", "/v1/me/availability/2026-06-20", token("anna"), map[string]any{"note": "lekarz"}).expect(t, http.StatusNoContent)
	if got := own.next(t); got != changed(anna) {
		t.Fatalf("after availability %s", got)
	}
}

func TestPU05StreamAccessAndLimits(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	m := e.manager("piotr", departmentScope(e.a))
	anna, ewa, ola := e.person("anna"), e.person("ewa"), e.person("ola")
	e.employment(anna, e.a, nil)
	e.employment(ewa, e.b, nil)
	e.employment(ola, e.a, pdate(2025, 6, 30))

	if s := e.watch(m, anna, ewa); s.status != http.StatusForbidden {
		t.Fatalf("person out of scope: %d", s.status)
	}
	if s := e.watch(token("ewa"), anna); s.status != http.StatusForbidden {
		t.Fatalf("other person without scope: %d", s.status)
	}
	if s := e.watch(m); s.status != http.StatusBadRequest {
		t.Fatalf("no persons: %d", s.status)
	}
	many := make([]uuid.UUID, push.MaxPersons+1)
	for i := range many {
		many[i] = uuid.New()
	}
	if s := e.watch(m, many...); s.status != http.StatusBadRequest {
		t.Fatalf("%d persons: %d", len(many), s.status)
	}
	e.call("GET", "/v1/changes?person="+anna.String(), "", nil).expect(t, http.StatusUnauthorized)

	for range maxStreams {
		e.watch(m, anna, ola).ready(t)
	}
	if s := e.watch(token("anna"), anna); s.status != http.StatusServiceUnavailable {
		t.Fatalf("stream over the limit: %d", s.status)
	}
}

func TestPU06StreamClosesWhenTheTokenExpires(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	anna := e.person("anna")
	e.employment(anna, e.a, nil)
	s := e.watch(tokenFor("anna", 2*time.Second), anna)
	if got := s.next(t); !strings.HasPrefix(got, "ready ") {
		t.Fatalf("first event %s", got)
	}
	select {
	case _, ok := <-s.events:
		if ok {
			t.Fatal("unexpected event")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stream open after the token expired")
	}
}

func TestPU03RebuildOfTheAbsenceCopyDoesNotNotify(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rp, err := redpanda.Run(ctx, "redpandadata/redpanda:v26.2.6", redpanda.WithAutoCreateTopics())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rp.Terminate(ctx) })
	broker, err := rp.KafkaSeedBroker(ctx)
	if err != nil {
		t.Fatal(err)
	}
	producer, err := kgo.NewClient(kgo.SeedBrokers(broker), kgo.AllowAutoTopicCreation())
	if err != nil {
		t.Fatal(err)
	}
	defer producer.Close()
	person, employment := uuid.New(), uuid.New()
	absence := func(day int) {
		t.Helper()
		id := uuid.Must(uuid.NewV7())
		raw, err := proto.Marshal(&absv1.Absence{Id: id.String(), EmploymentId: employment.String(), PersonId: person.String(),
			TypeId: uuid.NewString(), Behaviour: absv1.AbsenceBehaviour_ABSENCE_BEHAVIOUR_PAID_ABSENCE,
			Span:  &absv1.Absence_Days{Days: &absv1.DaySpan{From: pdate(2026, 6, day), To: pdate(2026, 6, day)}},
			State: absv1.AbsenceState_ABSENCE_STATE_APPROVED, Version: 1})
		if err != nil {
			t.Fatal(err)
		}
		if err := producer.ProduceSync(ctx, &kgo.Record{Topic: store.TopicAbsences, Key: []byte(id.String()), Value: raw}).FirstErr(); err != nil {
			t.Fatal(err)
		}
	}
	for day := 1; day <= 3; day++ {
		absence(day)
	}

	e := newEnv(t, nil)
	listener, err := pgx.ConnectConfig(ctx, e.pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close(ctx) })
	if _, err := listener.Exec(ctx, "LISTEN "+push.Channel); err != nil {
		t.Fatal(err)
	}
	notified := func(wait time.Duration) []string {
		t.Helper()
		var got []string
		for {
			waitCtx, cancel := context.WithTimeout(ctx, wait)
			n, err := listener.WaitForNotification(waitCtx)
			cancel()
			if err != nil {
				return got
			}
			got = append(got, n.Payload)
			wait = 300 * time.Millisecond
		}
	}
	consume := func() context.CancelFunc {
		run, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		c := &events.Consumer{Pool: e.pool, Kafka: events.Kafka{Brokers: []string{broker}}, Topic: store.TopicAbsences,
			Handle: store.Handlers()[store.TopicAbsences], CopyKeys: store.CopyKeys[store.TopicAbsences]}
		go func() { _ = c.Run(run); close(done) }()
		return func() { cancel(); <-done }
	}
	copied := func(want int) {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for e.count(`SELECT count(*) FROM absences_copy`) != want || e.count(`SELECT count(*) FROM consumer_rebuilds`) != 0 {
			if time.Now().After(deadline) {
				t.Fatalf("absence copy has not %d rows", want)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}

	stop := consume()
	copied(3)
	if got := notified(300 * time.Millisecond); len(got) != 0 {
		t.Fatalf("catch-up notified %v", got)
	}
	stop()
	if err := events.ResetOffsets(ctx, e.pool, events.Kafka{Brokers: []string{broker}}, store.TopicAbsences, false); err != nil {
		t.Fatal(err)
	}
	stop = consume()
	t.Cleanup(stop)
	copied(3)
	if got := notified(300 * time.Millisecond); len(got) != 0 {
		t.Fatalf("rebuild notified %v", got)
	}

	absence(4)
	if got := notified(10 * time.Second); len(got) != 1 || got[0] != person.String() {
		t.Fatalf("live absence notified %v", got)
	}
}
