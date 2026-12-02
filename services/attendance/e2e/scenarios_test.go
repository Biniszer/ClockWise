//go:build e2e

package e2e

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Biniszer/clockwise/services/attendance/internal/attendance"
)

type fixture struct {
	seeded
	file  string
	clock *clock
	kiosk *kiosk
}

func setup(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	f := &fixture{seeded: seed(t), file: filepath.Join(t.TempDir(), "kiosk.json"), clock: &clock{wall: time.Now()}}
	k, err := bootKiosk(f.file, f.clock)
	if err != nil {
		t.Fatal(err)
	}
	f.kiosk, k.online = k, true
	if err := k.pair(ctx, f.PairingCode); err != nil {
		t.Fatalf("pair: %v", err)
	}
	eventually(t, "kiosk known to attendance", func() (bool, string) {
		err := k.takeAnchor(ctx)
		return err == nil, errString(err)
	})
	badge, err := attendance.ParseQR(f.QR)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "badge key in kiosk config", func() (bool, string) {
		err := k.loadConfig(ctx)
		return err == nil && badge.SignedBy(k.state.Keys[badge.KeyID]), errString(err)
	})
	return f
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func (k *kiosk) mustScan(t *testing.T, qr, kind string) kioskEvent {
	t.Helper()
	e, err := k.scan(qr, kind)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func (k *kiosk) mustFlush(t *testing.T) []result {
	t.Helper()
	results, err := k.flush(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return results
}

func expectStatuses(t *testing.T, results []result, status string, n int) {
	t.Helper()
	if len(results) != n {
		t.Fatalf("results = %+v, want %d × %s", results, n, status)
	}
	for _, r := range results {
		if r.Status != status {
			t.Fatalf("results = %+v, want %d × %s", results, n, status)
		}
	}
}

func (f *fixture) twoHoursOffline(t *testing.T) (kioskEvent, kioskEvent) {
	t.Helper()
	f.kiosk.online = false
	in := f.kiosk.mustScan(t, f.QR, "in")
	f.kiosk.advance(2 * time.Hour)
	out := f.kiosk.mustScan(t, f.QR, "out")
	if _, err := f.kiosk.flush(context.Background()); !errors.Is(err, errOffline) {
		t.Fatalf("flush offline: %v, want %v", err, errOffline)
	}
	f.kiosk.online = true
	return in, out
}

func (f *fixture) basicPath(t *testing.T) (kioskEvent, kioskEvent) {
	t.Helper()
	in, out := f.twoHoursOffline(t)
	expectStatuses(t, f.kiosk.mustFlush(t), "accepted", 2)
	expectSegment(t, f.PersonID, want{start: in.At, end: out.At, certain: true, presence: 120})
	return in, out
}

func TestE01BasicPath(t *testing.T) {
	setup(t).basicPath(t)
}

func TestE02RepeatedBatch(t *testing.T) {
	f := setup(t)
	in, out := f.twoHoursOffline(t)
	batch := append([]kioskEvent(nil), f.kiosk.state.Queue...)
	expectStatuses(t, f.kiosk.mustFlush(t), "accepted", 2)
	expectSegment(t, f.PersonID, want{start: in.At, end: out.At, certain: true, presence: 120})
	again, err := f.kiosk.submit(context.Background(), batch)
	if err != nil {
		t.Fatal(err)
	}
	expectStatuses(t, again, "duplicate", 2)
	expectSegment(t, f.PersonID, want{start: in.At, end: out.At, certain: true, presence: 120})
}

func TestE03RevokedBadge(t *testing.T) {
	f := setup(t)
	in, out := f.basicPath(t)
	_, raw := admin(t, http.MethodGet, organizationURL+"/v1/persons/"+f.PersonID.String()+"/badges", nil, "", http.StatusOK)
	list := decode[struct {
		Items []struct {
			ID       string    `json:"id"`
			IssuedAt time.Time `json:"issuedAt"`
			Version  int64     `json:"version"`
		} `json:"items"`
	}](t, raw)
	for _, b := range list.Items {
		if b.ID == f.BadgeID.String() {
			admin(t, http.MethodPost, organizationURL+"/v1/badges/"+b.ID+"/revoke", map[string]time.Time{"from": b.IssuedAt},
				strconv.Quote(strconv.FormatInt(b.Version, 10)), http.StatusOK)
		}
	}
	expectSegment(t, f.PersonID, want{start: in.At, end: out.At, certain: false, issue: "uncertain_attendance_event"})
}

func TestE04BlockedDevice(t *testing.T) {
	f := setup(t)
	in, out := f.basicPath(t)
	device := organizationURL + "/v1/devices/" + f.DeviceID.String()
	admin(t, http.MethodPost, device+"/block", nil, etagOf(t, device), http.StatusOK)
	f.kiosk.advance(time.Minute)
	f.kiosk.mustScan(t, f.QR, "in")
	eventually(t, "old token refused with device_blocked", func() (bool, string) {
		_, err := f.kiosk.flush(context.Background())
		var s *statusError
		return errors.As(err, &s) && s.status == http.StatusForbidden && problemCode(s.body) == "device_blocked", errString(err)
	})
	eventually(t, "new token refused by Zitadel", func() (bool, string) {
		_, err := f.kiosk.fetchToken(context.Background())
		return err != nil, "token still issued"
	})
	expectSegment(t, f.PersonID, want{start: in.At, end: out.At, certain: true, presence: 120})
}

func TestE05KioskCrash(t *testing.T) {
	f := setup(t)
	f.kiosk.online = false
	in := f.kiosk.mustScan(t, f.QR, "in")
	restarted, err := bootKiosk(f.file, f.clock)
	if err != nil {
		t.Fatal(err)
	}
	restarted.advance(2 * time.Hour)
	out := restarted.mustScan(t, f.QR, "out")
	if in.UncertainTime || !out.UncertainTime {
		t.Fatalf("in uncertain %v, out uncertain %v, want false and true", in.UncertainTime, out.UncertainTime)
	}
	restarted.online = true
	expectStatuses(t, restarted.mustFlush(t), "accepted", 2)
	expectSegment(t, f.PersonID, want{start: in.At, end: out.At, certain: false, issue: "uncertain_attendance_event"})
}

func TestE06ConnectionLostBeforeResponse(t *testing.T) {
	f := setup(t)
	proxy, dropped := dropFirstResponse(attendanceURL)
	defer proxy.Close()
	in, out := f.twoHoursOffline(t)
	f.kiosk.attendance = proxy.URL
	if _, err := f.kiosk.flush(context.Background()); err == nil {
		t.Fatal("first batch got a response through the dropping proxy")
	}
	if !dropped.Load() || len(f.kiosk.state.Queue) != 2 {
		t.Fatalf("dropped %v, queue %d, want true and 2", dropped.Load(), len(f.kiosk.state.Queue))
	}
	expectStatuses(t, f.kiosk.mustFlush(t), "duplicate", 2)
	expectSegment(t, f.PersonID, want{start: in.At, end: out.At, certain: true, presence: 120})
}

func TestE07AttendanceCrashWithBrokerDown(t *testing.T) {
	requireLocalStack(t)
	f := setup(t)
	in, out := f.twoHoursOffline(t)
	if err := docker("stop", redpanda); err != nil {
		t.Fatal(err)
	}
	expectStatuses(t, f.kiosk.mustFlush(t), "accepted", 2)
	if err := st.kill("attendance", syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if err := docker("start", redpanda); err != nil {
		t.Fatal(err)
	}
	if err := healthy(redpanda); err != nil {
		t.Fatal(err)
	}
	if err := st.start("attendance"); err != nil {
		t.Fatal(err)
	}
	expectSegment(t, f.PersonID, want{start: in.At, end: out.At, certain: true, presence: 120})
}

func TestE08WorktimeCrash(t *testing.T) {
	requireLocalStack(t)
	f := setup(t)
	in, out := f.twoHoursOffline(t)
	if err := st.kill("worktime", syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	expectStatuses(t, f.kiosk.mustFlush(t), "accepted", 2)
	if err := st.start("worktime"); err != nil {
		t.Fatal(err)
	}
	expectSegment(t, f.PersonID, want{start: in.At, end: out.At, certain: true, presence: 120})
	if err := st.kill("worktime", syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if err := st.start("worktime"); err != nil {
		t.Fatal(err)
	}
	expectSegment(t, f.PersonID, want{start: in.At, end: out.At, certain: true, presence: 120})
}

func dropFirstResponse(upstream string) (*httptest.Server, *atomic.Bool) {
	dropped := &atomic.Bool{}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req, err := http.NewRequestWithContext(r.Context(), r.Method, upstream+r.URL.RequestURI(), r.Body) //nolint:gosec
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		req.Header = r.Header.Clone()
		resp, err := http.DefaultClient.Do(req) //nolint:gosec
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		if r.Method == http.MethodPost && dropped.CompareAndSwap(false, true) {
			conn, _, err := http.NewResponseController(w).Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		for k, v := range resp.Header {
			w.Header()[k] = v
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(body)
	}))
	return proxy, dropped
}
