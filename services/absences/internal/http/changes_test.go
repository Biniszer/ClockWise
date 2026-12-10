package http

import (
	"bufio"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Biniszer/clockwise/libs/go/infra/push"
	"github.com/Biniszer/clockwise/services/absences/gen/api"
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

func TestPU02AbsenceChangesNotifyThePerson(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	boss := e.manager("piotr", organizationScope())
	anna, ewa := e.person("anna"), e.person("ewa")
	a := e.employment(anna, e.a, nil)
	e.employment(ewa, e.a, nil)
	s := e.watch(boss, anna, ewa).ready(t)

	e.entitle(boss, a, 2026, 26)
	if got := s.next(t); got != changed(anna) {
		t.Fatalf("after entitlement %s", got)
	}
	ab := into[api.AbsenceResult](t, e.request(token("anna"), ask(a, annualLeave, "2026-06-10", "2026-06-10")).expect(t, http.StatusCreated)).Absence
	if got := s.next(t); got != changed(anna) {
		t.Fatalf("after request %s", got)
	}
	start := time.Now()
	e.call("POST", "/v1/absences/"+ab.Id.String()+"/decision", boss, map[string]any{"approve": true}).expect(t, http.StatusOK)
	if got := s.next(t); got != changed(anna) {
		t.Fatalf("after decision %s", got)
	}
	t.Logf("decision to changed: %s", time.Since(start))
	e.call("POST", "/v1/absences/"+ab.Id.String()+"/cancellation", token("anna"), nil).expect(t, http.StatusOK)
	if got := s.next(t); got != changed(anna) {
		t.Fatalf("after cancellation request %s", got)
	}
	s.quiet(t)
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
	many := make([]uuid.UUID, push.MaxPersons+1)
	for i := range many {
		many[i] = uuid.New()
	}
	if s := e.watch(m, many...); s.status != http.StatusBadRequest {
		t.Fatalf("%d persons: %d", len(many), s.status)
	}
	for range maxStreams {
		e.watch(m, anna, ola).ready(t)
	}
	if s := e.watch(token("anna"), anna); s.status != http.StatusServiceUnavailable {
		t.Fatalf("stream over the limit: %d", s.status)
	}
}
