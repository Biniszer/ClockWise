//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

type sse struct {
	name string
	at   time.Time
}

func openStream(ctx context.Context, t *testing.T, url string) <-chan sse {
	t.Helper()
	var resp *http.Response
	eventually(t, "stream opened", func() (bool, string) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Accept", "text/event-stream")
		req.Header.Set("Authorization", "Bearer "+st.admin)
		resp, err = http.DefaultClient.Do(req) //nolint:bodyclose
		if err != nil {
			return false, err.Error()
		}
		if resp.StatusCode != http.StatusOK {
			_ = resp.Body.Close()
			return false, resp.Status
		}
		return true, ""
	})
	events := make(chan sse, 64)
	go func() {
		defer func() { _ = resp.Body.Close() }()
		defer close(events)
		lines := bufio.NewScanner(resp.Body)
		for lines.Scan() {
			if name, ok := strings.CutPrefix(lines.Text(), "event: "); ok {
				events <- sse{name: name, at: time.Now()}
			}
		}
	}()
	return events
}

func next(t *testing.T, events <-chan sse, name string, within time.Duration) sse {
	t.Helper()
	deadline := time.After(within)
	for {
		select {
		case e, ok := <-events:
			if !ok {
				t.Fatal("stream closed")
			}
			if e.name == name {
				return e
			}
		case <-deadline:
			t.Fatalf("no %s event within %v", name, within)
		}
	}
}

func drain(events <-chan sse, quiet time.Duration) {
	for {
		select {
		case <-events:
		case <-time.After(quiet):
			return
		}
	}
}

func TestS07PunchReachesThePersonStreamWithinTwoSeconds(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := openStream(ctx, t, streamURL+"/v1/persons/"+f.PersonID.String()+"/changes")
	next(t, events, "ready", 5*time.Second)
	drain(events, time.Second)
	var latencies []time.Duration
	for i := range 20 {
		kind := "in"
		if i%2 == 1 {
			kind = "out"
		}
		f.kiosk.advance(2 * time.Second)
		f.kiosk.mustScan(t, f.QR, kind)
		expectStatuses(t, f.kiosk.mustFlush(t), "accepted", 1)
		responded := time.Now()
		changed := next(t, events, "changed", 5*time.Second)
		latencies = append(latencies, changed.at.Sub(responded))
		drain(events, 200*time.Millisecond)
	}
	slices.Sort(latencies)
	t.Logf("kiosk response to changed event over %d punches: p50 %v, max %v", len(latencies), latencies[len(latencies)/2], latencies[len(latencies)-1])
	if latencies[len(latencies)-1] >= 2*time.Second {
		t.Fatalf("slowest change took %v, want < 2s", latencies[len(latencies)-1])
	}
}
