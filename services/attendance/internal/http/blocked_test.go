package http

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	orgv1 "github.com/Biniszer/clockwise/services/attendance/gen/proto/clockwise/organization/v1"
	"github.com/Biniszer/clockwise/services/attendance/internal/store"
)

func TestBlockedAccountIsRejectedAtOnce(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	person := uuid.Must(uuid.NewV7())
	identities := func(version int64, blocked bool) {
		e.feed(store.TopicIdentities, person, &orgv1.Identities{PersonId: person.String(), Subjects: []string{"anna"}, Version: version, Blocked: blocked})
	}
	allowed := func() {
		t.Helper()
		if r := e.call("POST", "/v1/me/attendance-events", token("anna"), map[string]any{"kind": "in", "source": "web", "remote": false}); r.code == "account_blocked" || r.status == http.StatusUnauthorized { // authenticated; the endpoint may still refuse
			t.Fatalf("got %d %q: %s", r.status, r.code, r.body)
		}
	}
	identities(1, false)
	allowed()
	identities(2, true)
	e.call("POST", "/v1/me/attendance-events", token("anna"), map[string]any{"kind": "in", "source": "web", "remote": false}).expect(t, http.StatusForbidden, "account_blocked")
	identities(3, false)
	allowed()
}
