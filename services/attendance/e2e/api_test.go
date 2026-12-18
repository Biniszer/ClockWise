//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

const patience = 60 * time.Second

var warsaw = mustLocation("Europe/Warsaw")

func mustLocation(name string) *time.Location {
	l, err := time.LoadLocation(name)
	if err != nil {
		panic(err)
	}
	return l
}

func request(ctx context.Context, method, url, token string, body any, ifMatch string) (int, http.Header, []byte, error) {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, nil, err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if ifMatch != "" {
		req.Header.Set("If-Match", ifMatch)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, raw, err
}

func eventually(t *testing.T, what string, check func() (bool, string)) {
	t.Helper()
	deadline := time.Now().Add(patience)
	last := ""
	for time.Now().Before(deadline) {
		ok, detail := check()
		if ok {
			return
		}
		last = detail
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("%s: not reached in %s, last: %s", what, patience, last)
}

func admin(t *testing.T, method, url string, body any, ifMatch string, want int) (http.Header, []byte) {
	t.Helper()
	status, header, raw, err := request(context.Background(), method, url, st.admin, body, ifMatch)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	if status != want {
		t.Fatalf("%s %s: status %d, want %d: %s", method, url, status, want, raw)
	}
	return header, raw
}

func decode[T any](t *testing.T, raw []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return v
}

type seeded struct {
	DepartmentID uuid.UUID `json:"departmentId"`
	PersonID     uuid.UUID `json:"personId"`
	EmploymentID uuid.UUID `json:"employmentId"`
	BadgeID      uuid.UUID `json:"badgeId"`
	QR           string    `json:"qr"`
	DeviceID     uuid.UUID `json:"deviceId"`
	PairingCode  string    `json:"pairingCode"`
}

func seed(t *testing.T) seeded {
	t.Helper()
	var out string
	var err error
	if st.remoteSeed != "" {
		out, err = shell(st.remoteSeed)
	} else {
		out, err = st.withEnv("organization", st.services["organization"].bin, "seed-e2e")
	}
	if err != nil {
		t.Fatal(err)
	}
	s := decode[seeded](t, []byte(out))
	ensurePolicy(t, s.DepartmentID)
	return s
}

var (
	policyOnce sync.Once
	policyErr  error
)

var policyContent = map[string]any{
	"system": "basic", "period": map[string]int{"months": 1, "anchorMonth": 1}, "flexibleTime": false,
	"offPlanThreshold": 0, "latenessTolerance": 0, "duplicateMergeThreshold": 1, "privateExitCounted": false,
	"paidBreak": 15, "unpaidBreak": 0, "unpaidBreakWithoutAttendanceEvent": "not_deducted",
	"overtimeRateLower": 50, "overtimeRateHigher": 100, "overtimeDefault": "payout", "bankAtPeriodEnd": "payout",
	"nightStart": "22:00:00", "sundayHolidayStart": "22:00:00", "unreturnedDayOff": "higher_supplement",
	"managerial": false,
}

func ensurePolicy(t *testing.T, department uuid.UUID) {
	t.Helper()
	policyOnce.Do(func() { policyErr = assignPolicy(t, department) })
	if policyErr != nil {
		t.Fatal(policyErr)
	}
}

func assignPolicy(t *testing.T, department uuid.UUID) error {
	timeline := worktimeURL + "/v1/departments/" + department.String() + "/policy-timeline"
	var entries []struct {
		PolicyID *uuid.UUID `json:"policyId"`
		Until    *string    `json:"until"`
	}
	eventually(t, "administrator and department known to worktime", func() (bool, string) {
		status, _, raw, err := request(context.Background(), http.MethodGet, timeline, st.admin, nil, "")
		if err != nil || status != http.StatusOK {
			return false, fmt.Sprint(status, err, string(raw))
		}
		return json.Unmarshal(raw, &entries) == nil, string(raw)
	})
	for _, e := range entries {
		if e.PolicyID != nil && e.Until == nil {
			return nil
		}
	}
	// The timeline only needs the administrator's identity; policy.configure also needs the employment, role and
	// assignment copies, which arrive on other topics, so 403 (and 404 for a department not copied yet) is retried.
	raw := adminWhenCopied(t, http.MethodPost, worktimeURL+"/v1/policies", map[string]any{
		"name": "E2E", "firstVersion": map[string]any{"validFrom": "2000-01-01", "content": policyContent},
	}, http.StatusCreated, http.StatusForbidden)
	policy := decode[struct {
		ID uuid.UUID `json:"id"`
	}](t, raw)
	adminWhenCopied(t, http.MethodPut, worktimeURL+"/v1/departments/"+department.String()+"/policy", map[string]any{
		"policyId": policy.ID, "from": time.Now().UTC().Format(time.DateOnly),
	}, http.StatusOK, http.StatusForbidden, http.StatusNotFound)
	return nil
}

// adminWhenCopied repeats an administrator request while it answers one of the retry statuses (none of them
// changes anything) and fails on any other status than want.
func adminWhenCopied(t *testing.T, method, url string, body any, want int, retry ...int) []byte {
	t.Helper()
	var raw []byte
	eventually(t, method+" "+url, func() (bool, string) {
		status, _, out, err := request(context.Background(), method, url, st.admin, body, "")
		if err != nil {
			return false, err.Error()
		}
		if slices.Contains(retry, status) {
			return false, fmt.Sprint(status, " ", string(out))
		}
		if status != want {
			t.Fatalf("%s %s: status %d, want %d: %s", method, url, status, want, out)
		}
		raw = out
		return true, ""
	})
	return raw
}

type calculation struct {
	Segments []struct {
		Start   time.Time `json:"start"`
		End     time.Time `json:"end"`
		Certain bool      `json:"certain"`
	} `json:"segments"`
	Issues []struct {
		Code string `json:"code"`
	} `json:"issues"`
	Days []struct {
		Measures map[string]int64 `json:"measures"`
	} `json:"days"`
}

func (c calculation) presenceGross() int64 {
	var sum int64
	for _, d := range c.Days {
		sum += d.Measures["presence_gross"]
	}
	return sum
}

type want struct {
	start, end time.Time
	certain    bool
	presence   int64
	issue      string
}

func expectSegment(t *testing.T, person uuid.UUID, w want) {
	t.Helper()
	url := fmt.Sprintf("%s/v1/persons/%s/calculation?from=%s&to=%s", worktimeURL, person,
		w.start.In(warsaw).Format(time.DateOnly), w.end.In(warsaw).Format(time.DateOnly))
	eventually(t, "one segment in worktime", func() (bool, string) {
		status, _, raw, err := request(context.Background(), http.MethodGet, url, st.admin, nil, "")
		if err != nil || status != http.StatusOK {
			return false, fmt.Sprint(status, err, string(raw))
		}
		var c calculation
		if err := json.Unmarshal(raw, &c); err != nil {
			return false, err.Error()
		}
		if len(c.Segments) != 1 {
			return false, string(raw)
		}
		s := c.Segments[0]
		ok := s.Start.Equal(w.start) && s.End.Equal(w.end) && s.Certain == w.certain &&
			(w.presence == 0 || c.presenceGross() == w.presence) && (w.issue == "" || c.has(w.issue))
		return ok, string(raw)
	})
}

func etagOf(t *testing.T, url string) string {
	t.Helper()
	header, _ := admin(t, http.MethodGet, url, nil, "", http.StatusOK)
	return header.Get("ETag")
}

func problemCode(raw []byte) string {
	var p struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(raw, &p)
	return strings.TrimSpace(p.Code)
}

func (c calculation) has(code string) bool {
	for _, i := range c.Issues {
		if i.Code == code {
			return true
		}
	}
	return false
}
