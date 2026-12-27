package http

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Biniszer/clockwise/services/organization/gen/api"
	orgv1 "github.com/Biniszer/clockwise/services/organization/gen/proto/clockwise/organization/v1"
	idpapi "github.com/Biniszer/clockwise/services/organization/internal/idp"
	"github.com/Biniszer/clockwise/services/organization/internal/store"
)

func (f *fakeProvider) Session(_ context.Context, id string) (idpapi.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sessionErr != nil {
		return idpapi.Session{}, f.sessionErr
	}
	s, ok := f.sessions[id]
	if !ok {
		return idpapi.Session{}, refused{}
	}
	return s, nil
}

func (e env) subject() string {
	e.t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(strings.Split(e.token, ".")[1])
	if err != nil {
		e.t.Fatal(err)
	}
	var claims struct {
		Subject string `json:"sub"`
	}
	if err := json.Unmarshal(raw, &claims); err != nil {
		e.t.Fatal(err)
	}
	return claims.Subject
}

func (e env) idToken(nonce string, session idpapi.Session) string {
	id := uuid.NewString()
	e.devices.mu.Lock()
	defer e.devices.mu.Unlock()
	if e.devices.sessions == nil {
		e.devices.sessions = map[string]idpapi.Session{}
	}
	e.devices.sessions[id] = session
	return idp.sign(e.subject(), testClient, map[string]any{"nonce": nonce, "sid": id})
}

func (e env) session(at time.Time) idpapi.Session {
	f := idpapi.Factor{VerifiedAt: at}
	return idpapi.Session{UserID: e.subject(), Password: f, Second: []idpapi.Factor{f}}
}

func (e env) now() time.Time { return time.Unix(0, e.clock.Load()) }

func (e env) freshLogin(c api.AccessChallenge) string {
	e.t.Helper()
	if c.Nonce == nil {
		e.t.Fatalf("no nonce: %+v", c)
	}
	return e.idToken(*c.Nonce, e.session(e.now()))
}

func (e env) confirm(c api.AccessChallenge, token string) response {
	e.t.Helper()
	return e.send("POST", "/v1/access-requests/"+c.Request.Id.String()+"/confirm", map[string]string{"idToken": token})
}

func (e env) challenge(method, path string, body any, ifMatch ...string) api.AccessChallenge {
	e.t.Helper()
	c := into[api.AccessChallenge](e.t, e.send(method, path, body, ifMatch...).expect(e.t, http.StatusAccepted))
	if c.Nonce == nil || c.Request.Status != api.AccessRequestStatusAwaitingConfirmation {
		e.t.Fatalf("challenge = %+v", c)
	}
	return c
}

func (e env) approve(id uuid.UUID) api.AccessChallenge {
	e.t.Helper()
	return into[api.AccessChallenge](e.t, e.send("POST", "/v1/access-requests/"+id.String()+"/approval", nil).expect(e.t, http.StatusAccepted))
}

func (e env) administrator(name string, department uuid.UUID) (env, uuid.UUID, employmentWritten) {
	e.t.Helper()
	p := e.person(name, nil)
	emp := e.employment(p.Id, department, "2026-01-01", nil, full())
	admin := e.login(p.Id)
	if _, err := e.pool.Exec(context.Background(), `INSERT INTO role_assignments (id, employment_id, person_id, role_id, scope, version) VALUES ($1, $2, $3, $4, '{"kind":"organization"}', 1)`,
		uuid.New(), emp.Id, p.Id, store.AdministratorRole); err != nil {
		e.t.Fatal(err)
	}
	e.activate(p.Id)
	return admin, p.Id, emp
}

func (e env) address(person uuid.UUID) {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(), `INSERT INTO accounts (person_id, email) VALUES ($1, 'administrator@example.com') ON CONFLICT (person_id) DO UPDATE SET email = excluded.email`, person); err != nil {
		e.t.Fatal(err)
	}
}

func (e env) activate(person uuid.UUID) {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(), `UPDATE accounts SET state = 'active', email = coalesce(email, (SELECT lower(last_name) || '@example.com' FROM persons WHERE id = $1)) WHERE person_id = $1`, person); err != nil {
		e.t.Fatal(err)
	}
}

func (e env) outcomes() []string {
	e.t.Helper()
	page := into[api.AuditPage](e.t, e.call("GET", "/v1/assignment-audit?limit=500", nil).expect(e.t, http.StatusOK))
	var out []string
	for _, x := range page.Items {
		if x.Kind != api.AuditEntryKindRequest {
			continue
		}
		o := (*x.After)["outcome"].(string)
		if reason, ok := (*x.After)["reason"].(string); ok {
			o += ":" + reason
		}
		out = append(out, o)
	}
	return out
}

func (e env) expectOutcome(want string) {
	e.t.Helper()
	if got := e.outcomes(); len(got) == 0 || got[0] != want {
		e.t.Fatalf("newest outcome = %v, want %s", got, want)
	}
}

var testAdmin = uuid.MustParse("019a3a00-0000-7000-8000-0000000000aa")

func organizationScope() map[string]any { return map[string]any{"kind": "organization"} }

func TestM01OnlyAFreshLoginOfTheAuthorConfirmsAndOnlyOnce(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, _, production := e.tree()
	emp := e.employment(e.person("Anna", nil).Id, production.Id, "2026-01-01", nil, full())
	other := e.login(e.person("Obca", nil).Id)
	body := map[string]any{"employmentId": emp.Id, "roleId": employeeRole}
	c := e.challenge("POST", "/v1/role-assignments", body)
	granted := func() int { return e.count(`SELECT count(*) FROM role_assignments WHERE employment_id = $1`, emp.Id) }
	if granted() != 0 || len(e.outbox(store.TopicRoleAssignments)) != 0 {
		t.Fatal("the operation ran before the confirmation")
	}
	now, before := e.now(), e.now().Add(-time.Second)
	fresh, old := idpapi.Factor{VerifiedAt: now}, idpapi.Factor{VerifiedAt: before}
	me := e.subject()
	for name, x := range map[string]struct {
		token  string
		reason string
	}{
		"garbage":           {"x.y.z", "nonce"},
		"access token":      {e.token, "nonce"},
		"foreign nonce":     {e.idToken("other", e.session(now)), "nonce"},
		"other audience":    {idp.sign(me, testAudience, map[string]any{"nonce": *c.Nonce}), "nonce"},
		"no session":        {idp.sign(me, testClient, map[string]any{"nonce": *c.Nonce}), "login"},
		"unknown session":   {idp.sign(me, testClient, map[string]any{"nonce": *c.Nonce, "sid": "none"}), "login"},
		"login before":      {e.idToken(*c.Nonce, e.session(before)), "login"},
		"password only":     {e.idToken(*c.Nonce, idpapi.Session{UserID: me, Password: fresh}), "login"},
		"old second factor": {e.idToken(*c.Nonce, idpapi.Session{UserID: me, Password: fresh, Second: []idpapi.Factor{old}}), "login"},
		"old password":      {e.idToken(*c.Nonce, idpapi.Session{UserID: me, Password: old, Second: []idpapi.Factor{fresh}}), "login"},
		"unverified key":    {e.idToken(*c.Nonce, idpapi.Session{UserID: me, Passkey: fresh}), "login"},
		"foreign session":   {e.idToken(*c.Nonce, idpapi.Session{UserID: "other", Password: fresh, Second: []idpapi.Factor{fresh}}), "login"},
		"other person":      {other.idToken(*c.Nonce, other.session(now)), "login"},
	} {
		r := e.confirm(c, x.token)
		if r.status != http.StatusForbidden || r.problem.Code != "confirmation_refused" {
			t.Fatalf("%s: %d %s", name, r.status, r.body)
		}
		e.expectOutcome("refused:" + x.reason)
	}
	other.confirm(c, other.idToken(*c.Nonce, other.session(now))).expectProblem(t, http.StatusNotFound, "not_found")
	e.devices.sessionErr = errors.New("connection refused")
	e.confirm(c, e.freshLogin(c)).expectProblem(t, http.StatusServiceUnavailable, "idp_unavailable")
	e.devices.sessionErr = nil
	if granted() != 0 {
		t.Fatal("a refused confirmation changed the roles")
	}
	token := e.freshLogin(c)
	e.confirm(c, token).expect(t, http.StatusCreated)
	e.confirm(c, token).expectProblem(t, http.StatusForbidden, "confirmation_refused")
	if granted() != 1 {
		t.Fatalf("%d assignments, want 1", granted())
	}

	late := e.challenge("POST", "/v1/role-assignments", body)
	e.advance(store.ConfirmationTTL)
	e.confirm(late, e.freshLogin(late)).expectProblem(t, http.StatusForbidden, "confirmation_refused")
	e.expectOutcome("refused:expired")
	if err := e.access.ExpireRequests(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT count(*) FROM access_requests WHERE status = 'awaiting_confirmation'`); n != 0 {
		t.Fatalf("%d unconfirmed requests left", n)
	}
	if n := e.count(`SELECT count(*) FROM access_requests WHERE body IS NOT NULL`); n != 0 {
		t.Fatalf("%d settled requests keep their content", n)
	}

	passkey := e.challenge("POST", "/v1/role-assignments", body)
	e.confirm(passkey, e.idToken(*passkey.Nonce, idpapi.Session{UserID: me, Passkey: idpapi.Factor{VerifiedAt: e.now(), UserVerified: true}})).
		expect(t, http.StatusCreated)
}

func TestM02StoredContentRunsAndPermissionsAreCheckedAgain(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, _, production := e.tree()
	p := e.person("Anna", nil)
	e.employment(p.Id, production.Id, "2026-01-01", nil, full())
	c := e.challenge("POST", "/v1/persons/"+p.Id.String()+"/account", account("anna.pierwsza"), etag(1))
	r := e.send("POST", "/v1/access-requests/"+c.Request.Id.String()+"/confirm",
		map[string]string{"idToken": e.freshLogin(c), "login": "anna.podmieniona"}).expect(t, http.StatusOK)
	if got := into[api.Person](t, r); got.Login == nil || *got.Login != "anna.pierwsza" {
		t.Fatalf("person = %+v", got)
	}

	hr := e.person("Kadrowa", nil)
	g := e.grant(e.employment(hr.Id, production.Id, "2026-01-01", nil, full()).Id, hrRole, organizationScope())
	kadry := e.login(hr.Id)
	other := e.person("Bolek", nil)
	c = kadry.challenge("POST", "/v1/persons/"+other.Id.String()+"/account", account("bolek"), etag(1))
	e.call("DELETE", "/v1/role-assignments/"+g.Id.String(), nil, etag(1)).expect(t, http.StatusNoContent)
	kadry.confirm(c, kadry.freshLogin(c)).expectProblem(t, http.StatusForbidden, "forbidden")
	e.expectOutcome("failed:Forbidden")

	e.send("POST", "/v1/persons/"+other.Id.String()+"/account", account("anna.pierwsza"), etag(1)).
		expectProblem(t, http.StatusUnprocessableEntity, "login_taken")
}

func TestM03SecondAdministrator(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.activate(testAdmin)
	company, _, production := e.tree()
	anna := e.person("Anna", nil)
	annaEmp := e.employment(anna.Id, production.Id, "2026-01-01", nil, full())
	grant := map[string]any{"employmentId": annaEmp.Id, "roleId": store.AdministratorRole, "scope": organizationScope()}

	e.address(anna.Id)
	alone := e.challenge("POST", "/v1/role-assignments", grant)
	own := into[api.RoleAssignment](t, e.confirm(alone, e.freshLogin(alone)).expect(t, http.StatusCreated))
	annas := e.login(anna.Id)
	e.activate(anna.Id)

	bolek := e.person("Bolek", nil)
	e.address(bolek.Id)
	bolekEmp := e.employment(bolek.Id, production.Id, "2026-01-01", nil, full())
	grant["employmentId"] = bolekEmp.Id
	waiting := func(from env, method, path string, body any, ifMatch ...string) uuid.UUID {
		t.Helper()
		c := from.challenge(method, path, body, ifMatch...)
		w := into[api.AccessChallenge](t, from.confirm(c, from.freshLogin(c)).expect(t, http.StatusAccepted))
		if w.Nonce != nil || w.Request.Status != api.AccessRequestStatusAwaitingApproval {
			t.Fatalf("after the first confirmation = %+v", w)
		}
		return w.Request.Id
	}
	admins := func(person uuid.UUID) int {
		return e.count(`SELECT count(*) FROM role_assignments WHERE person_id = $1 AND role_id = $2`, person, store.AdministratorRole)
	}
	path := func(id uuid.UUID, action string) string { return "/v1/access-requests/" + id.String() + "/" + action }

	id := waiting(e, "POST", "/v1/role-assignments", grant)
	bolekToken := e.login(bolek.Id)
	e.send("POST", path(id, "approval"), nil).expectProblem(t, http.StatusConflict, "own_request")
	e.send("POST", path(id, "reject"), nil).expectProblem(t, http.StatusConflict, "own_request")
	bolekToken.send("POST", path(id, "approval"), nil).expectProblem(t, http.StatusNotFound, "not_found")
	seen := into[api.AccessRequestPage](t, annas.call("GET", "/v1/access-requests?status=awaiting_approval", nil).expect(t, http.StatusOK))
	if len(seen.Items) != 1 || !seen.Items[0].Approvable || seen.Items[0].SubjectPersonId == nil || *seen.Items[0].SubjectPersonId != bolek.Id ||
		(*seen.Items[0].After)["roleId"] != store.AdministratorRole.String() {
		t.Fatalf("waiting requests = %+v", seen.Items)
	}
	if admins(bolek.Id) != 0 {
		t.Fatal("granted without the second administrator")
	}
	stale := annas.approve(id)
	annas.confirm(stale, annas.idToken(*stale.Nonce, annas.session(annas.now().Add(-time.Second)))).
		expectProblem(t, http.StatusForbidden, "confirmation_refused")
	annas.confirm(stale, annas.freshLogin(stale)).expect(t, http.StatusCreated)
	if admins(bolek.Id) != 1 {
		t.Fatal("not granted after the approval")
	}
	audit := into[api.AuditPage](t, e.call("GET", "/v1/assignment-audit?limit=1", nil).expect(t, http.StatusOK)).Items[0]
	if audit.ActorPersonId == nil || *audit.ActorPersonId != testAdmin || audit.ApproverPersonId == nil || *audit.ApproverPersonId != anna.Id {
		t.Fatalf("audit = %+v", audit)
	}

	last := e.person("Celina", nil)
	e.address(last.Id)
	celina := e.employment(last.Id, production.Id, "2026-01-01", nil, full())
	grant["employmentId"] = celina.Id
	id = waiting(e, "POST", "/v1/role-assignments", grant)
	annas.send("POST", path(id, "withdraw"), nil).expectProblem(t, http.StatusNotFound, "not_found")
	annas.send("POST", path(id, "reject"), nil).expect(t, http.StatusOK)
	e.expectOutcome("rejected")
	annas.send("POST", path(id, "approval"), nil).expectProblem(t, http.StatusConflict, "request_closed")
	id = waiting(e, "POST", "/v1/role-assignments", grant)
	e.send("POST", path(id, "withdraw"), nil).expect(t, http.StatusOK)
	e.expectOutcome("withdrawn")
	id = waiting(e, "POST", "/v1/role-assignments", grant)
	e.advance(store.ApprovalTTL)
	annas.send("POST", path(id, "approval"), nil).expectProblem(t, http.StatusConflict, "request_closed")
	if err := e.access.ExpireRequests(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.expectOutcome("expired")

	id = waiting(e, "PUT", "/v1/role-assignments/"+own.Id.String()+"/scope", departments(company.Id), etag(1))
	if admins(anna.Id) != 1 {
		t.Fatal("narrowed without the second administrator")
	}
	c := annas.approve(id)
	annas.confirm(c, annas.freshLogin(c)).expect(t, http.StatusOK)
	annas.call("GET", "/v1/assignment-audit", nil).expectProblem(t, http.StatusForbidden, "forbidden")
}

func TestM04WhichOperationsNeedConfirmation(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.activate(testAdmin)
	company, _, production := e.tree()
	_, second, _ := e.administrator("Drugi", production.Id)
	p := e.person("Anna", nil)
	emp := e.employment(p.Id, production.Id, "2026-01-01", nil, full())
	g := e.grant(emp.Id, managerRole, departments(company.Id))
	e.login(p.Id)
	e.activate(p.Id)
	reader := into[api.Role](t, e.call("POST", "/v1/roles", map[string]any{"name": "Czytelnik", "permissions": []string{"person.read"}}).expect(t, http.StatusCreated))
	device := into[api.Device](t, e.call("POST", "/v1/devices", map[string]any{"name": "Brama"}).expect(t, http.StatusCreated))
	role := func(name string, permissions ...string) map[string]any {
		return map[string]any{"name": name, "permissions": append([]string{}, permissions...)}
	}
	steps := []struct {
		name    string
		method  string
		path    string
		body    any
		ifMatch string
		want    int
	}{
		{"rename role", "PUT", "/v1/roles/" + reader.Id.String(), role("Czytelniczka", "person.read"), etag(1), 0},
		{"add permission", "PUT", "/v1/roles/" + reader.Id.String(), role("Czytelnik", "person.read", "measures.read"), etag(2), 1},
		{"add administrator permission", "PUT", "/v1/roles/" + reader.Id.String(), role("Czytelnik", "person.read", "role.manage"), etag(2), 2},
		{"remove permission", "PUT", "/v1/roles/" + reader.Id.String(), role("Czytelnik"), etag(2), 0},
		{"narrow scope", "PUT", "/v1/role-assignments/" + g.Id.String() + "/scope", departments(production.Id), etag(1), 0},
		{"widen scope", "PUT", "/v1/role-assignments/" + g.Id.String() + "/scope", departments(company.Id), etag(2), 1},
		{"remove assignment", "DELETE", "/v1/role-assignments/" + g.Id.String(), nil, etag(2), 0},
		{"pairing code", "POST", "/v1/devices/" + device.Id.String() + "/pairing-code", nil, "", 1},
		{"block device", "POST", "/v1/devices/" + device.Id.String() + "/block", nil, etag(1), 0},
		{"reset", "POST", "/v1/persons/" + p.Id.String() + "/account/reset", nil, "", 1},
		{"block", "POST", "/v1/persons/" + p.Id.String() + "/account/block", nil, "", 0},
		{"unblock", "POST", "/v1/persons/" + p.Id.String() + "/account/unblock", nil, "", 1},
		{"block administrator", "POST", "/v1/persons/" + second.String() + "/account/block", nil, "", 2},
		{"reset administrator", "POST", "/v1/persons/" + second.String() + "/account/reset", nil, "", 2},
	}
	for _, x := range steps {
		var match []string
		if x.ifMatch != "" {
			match = []string{x.ifMatch}
		}
		r := e.send(x.method, x.path, x.body, match...)
		people := 0
		if r.status == http.StatusAccepted {
			people = 1
			if x.want == 2 {
				c := into[api.AccessChallenge](t, r)
				r = e.confirm(c, e.freshLogin(c))
				if r.status == http.StatusAccepted {
					people = 2
				}
			}
		}
		if people != x.want || r.status >= 400 {
			t.Fatalf("%s: %d people (%d %s), want %d", x.name, people, r.status, r.body, x.want)
		}
	}
	e.send("POST", "/v1/persons/"+testAdmin.String()+"/account/reset", nil).expectProblem(t, http.StatusConflict, "own_account")
}

func TestM05ResetReplacesTheAccountAndKeepsThePerson(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.requestAccount("ola.reset")
	path := "/v1/persons/" + p.Id.String()
	e.process(e.devices)
	e.activate(p.Id)
	person := e
	person.token = idp.token("zitadel-ola.reset")
	person.call("GET", "/v1/me", nil).expect(t, http.StatusOK)

	got := into[api.Person](t, e.call("POST", path+"/account/reset", nil).expect(t, http.StatusOK))
	if got.AccountState != api.PersonAccountStatePending || got.Login == nil || *got.Login != "ola.reset" {
		t.Fatalf("person = %+v", got)
	}
	person.call("GET", "/v1/me", nil).expectProblem(t, http.StatusForbidden, "unknown_identity")
	if ids := last(t, e.outbox(store.TopicIdentities), &orgv1.Identities{}); len(ids.GetSubjects()) != 0 {
		t.Fatalf("identities event = %v", ids)
	}
	if _, err := e.pool.Exec(context.Background(), `UPDATE idp_jobs SET next_attempt_at = now() - interval '1 hour' WHERE kind = 'create_account'`); err != nil {
		t.Fatal(err)
	}
	e.process(e.devices)
	if len(e.devices.calls) != 1 {
		t.Fatal("the new account was created before the old one was deleted")
	}
	if _, err := e.pool.Exec(context.Background(), `UPDATE idp_jobs SET next_attempt_at = now() + interval '1 hour' WHERE kind = 'create_account'`); err != nil {
		t.Fatal(err)
	}
	e.process(e.devices)
	if len(e.devices.deleted) != 1 || e.devices.deleted[0] != "zitadel-ola.reset" {
		t.Fatalf("deleted = %v", e.devices.deleted)
	}
	if _, err := e.pool.Exec(context.Background(), `UPDATE idp_jobs SET next_attempt_at = now() - interval '1 hour'`); err != nil {
		t.Fatal(err)
	}
	e.process(e.devices)
	invited := into[api.Person](t, e.call("GET", path, nil).expect(t, http.StatusOK))
	if invited.AccountState != api.PersonAccountStateInvited || len(e.devices.calls) != 2 {
		t.Fatalf("after the reset = %+v, calls %v", invited, e.devices.calls)
	}
	e.call("POST", path+"/activation-code", nil).expect(t, http.StatusOK)
}

func TestM06StaffCannotTakeOverAnAdministrator(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, _, production := e.tree()
	_, admin, _ := e.administrator("Szefowa", production.Id)
	hr := e.person("Kadrowa", nil)
	e.grant(e.employment(hr.Id, production.Id, "2026-01-01", nil, full()).Id, hrRole, organizationScope())
	kadry := e.login(hr.Id)
	for _, action := range []string{"/account/reset", "/activation-code"} {
		kadry.send("POST", "/v1/persons/"+admin.String()+action, nil).expectProblem(t, http.StatusForbidden, "escalation")
	}
}

func TestM07OrganizationProcessCannotReadRequests(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, table := range []string{"access_requests", "access_confirmations"} {
		if _, err := e.pools["organization_api"].Exec(context.Background(), "SELECT * FROM "+table); err == nil {
			t.Fatalf("organization_api reads %s", table)
		}
	}
}
