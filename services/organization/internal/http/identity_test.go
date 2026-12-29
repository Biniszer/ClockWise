package http

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/google/uuid"

	"github.com/Biniszer/clockwise/libs/go/infra/auth"
	"github.com/Biniszer/clockwise/services/organization/gen/api"
	orgv1 "github.com/Biniszer/clockwise/services/organization/gen/proto/clockwise/organization/v1"
	idpapi "github.com/Biniszer/clockwise/services/organization/internal/idp"
	"github.com/Biniszer/clockwise/services/organization/internal/organization"
	"github.com/Biniszer/clockwise/services/organization/internal/store"
)

const (
	testIssuer   = "http://idp.test"
	testAudience = "clockwise"
	testClient   = "clockwise-web"
)

type issuer struct {
	key    *rsa.PrivateKey
	server *httptest.Server
}

func newIssuer() *issuer {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	i := &issuer{key: key}
	i.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{
			{Key: &key.PublicKey, KeyID: "test", Algorithm: string(jose.RS256), Use: "sig"},
		}})
	}))
	return i
}

func (i *issuer) authenticator(s *store.Store) *auth.Authenticator {
	return auth.New(testIssuer, testAudience, &auth.KeySet{URL: i.server.URL}, s.PersonBySubject)
}

func (i *issuer) logins() *auth.LoginVerifier {
	return auth.NewLoginVerifier(testIssuer, testClient, &auth.KeySet{URL: i.server.URL})
}

func (i *issuer) token(subject string) string {
	return i.sign(subject, testAudience, nil)
}

func (i *issuer) sign(subject, audience string, extra map[string]any) string {
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: i.key}, (&jose.SignerOptions{}).WithHeader("kid", "test"))
	if err != nil {
		panic(err)
	}
	now := time.Now()
	raw, err := jwt.Signed(signer).Claims(jwt.Claims{
		Issuer: testIssuer, Subject: subject, Audience: jwt.Audience{audience},
		IssuedAt: jwt.NewNumericDate(now), Expiry: jwt.NewNumericDate(now.Add(time.Hour)),
	}).Claims(extra).Serialize()
	if err != nil {
		panic(err)
	}
	return raw
}

func TestI01To03OnlyKnownIdentitiesGetIn(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.call("GET", "/v1/persons", nil).expect(t, http.StatusOK)
	e.token = ""
	e.call("GET", "/v1/persons", nil).expectProblem(t, http.StatusUnauthorized, "unauthenticated")
	e.token = "forged.token.value"
	e.call("GET", "/v1/persons", nil).expectProblem(t, http.StatusUnauthorized, "unauthenticated")
	e.token = idp.token("stranger")
	e.call("GET", "/v1/persons", nil).expectProblem(t, http.StatusForbidden, "unknown_identity")
	e.token = ""
	e.call("GET", "/readyz", nil).expect(t, http.StatusOK)
}

type fakeProvider struct {
	mu          sync.Mutex
	calls       []idpapi.NewUser
	codes       int
	deleted     []string
	err         error
	machines    []string
	keys        map[string][]string
	removed     []string
	deactivated []string
	deviceErr   error
	reactivated []string
	inactive    map[string]bool
	methods     map[string][]string
	sessions    map[string]idpapi.Session
	sessionErr  error
}

func (f *fakeProvider) CreateMachineUser(_ context.Context, userID, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deviceErr != nil {
		return f.deviceErr
	}
	f.machines = append(f.machines, userID)
	return nil
}

func (f *fakeProvider) AddMachineKey(_ context.Context, userID string, _ []byte) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deviceErr != nil {
		return "", f.deviceErr
	}
	if f.keys == nil {
		f.keys = map[string][]string{}
	}
	id := fmt.Sprintf("key-%d", len(f.keys[userID])+1)
	f.keys[userID] = append(f.keys[userID], id)
	return id, nil
}

func (f *fakeProvider) RemoveOtherMachineKeys(_ context.Context, userID, keepKeyID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deviceErr != nil {
		return f.deviceErr
	}
	for _, id := range f.keys[userID] {
		if id != keepKeyID && !slices.Contains(f.removed, id) {
			f.removed = append(f.removed, id)
		}
	}
	return nil
}

func (f *fakeProvider) DeactivateUser(_ context.Context, userID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deviceErr != nil {
		return f.deviceErr
	}
	f.deactivated = append(f.deactivated, userID)
	if f.inactive == nil {
		f.inactive = map[string]bool{}
	}
	f.inactive[userID] = true
	return nil
}

func (f *fakeProvider) ReactivateUser(_ context.Context, userID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reactivated = append(f.reactivated, userID)
	delete(f.inactive, userID)
	return nil
}

func (f *fakeProvider) UserState(_ context.Context, userID string) (idpapi.UserState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.inactive[userID] {
		return idpapi.UserInactive, nil
	}
	return idpapi.UserActive, nil
}

func (f *fakeProvider) AuthMethods(_ context.Context, userID string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.methods[userID], nil
}

func (f *fakeProvider) DeleteUser(_ context.Context, subject string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, subject)
	return f.err
}

func (f *fakeProvider) CreateUser(_ context.Context, u idpapi.NewUser) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, u)
	if f.err != nil {
		return "", f.err
	}
	return "zitadel-" + u.Login, nil
}

func (f *fakeProvider) ActivationCode(_ context.Context, userID string, ttl time.Duration) (idpapi.ActivationCode, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return idpapi.ActivationCode{}, f.err
	}
	f.codes++
	code := fmt.Sprintf("SECRET%04d", f.codes)
	return idpapi.ActivationCode{Code: code, URL: "http://idp.test/ui/v2/login/verify?userId=" + userID + "&code=" + code, ExpiresAt: today.Add(ttl)}, nil
}

type refused struct{}

func (refused) Error() string   { return "user already exists" }
func (refused) Permanent() bool { return true }

func (e env) process(provider store.IdentityProvider) {
	e.t.Helper()
	if _, err := e.access.ProcessIdentityJob(context.Background(), provider); err != nil {
		e.t.Fatal(err)
	}
}

func account(login string) map[string]any { return map[string]any{"login": login} }

func TestL04LoginIsRequiredValidAndUnique(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.person("Bezmaila", nil)
	path := "/v1/persons/" + p.Id.String() + "/account"
	e.call("POST", path, nil, etag(p.Version)).expectProblem(t, http.StatusBadRequest, "validation")
	for _, bad := range []string{"ab", "Jan", "-jan", "jan.", "jan kowalski", strings.Repeat("a", 65)} {
		e.call("POST", path, account(bad), etag(p.Version)).expectProblem(t, http.StatusBadRequest, "validation")
	}
	pending := into[api.Person](t, e.call("POST", path, account("jan.bez-maila"), etag(p.Version)).expect(t, http.StatusOK))
	if pending.AccountState != api.PersonAccountStatePending || pending.Login == nil || *pending.Login != "jan.bez-maila" || pending.Version != p.Version {
		t.Fatalf("person = %+v", pending)
	}
	if n := len(e.outbox(store.TopicPersons)); n != 1 {
		t.Fatalf("an account request published %d person events", n-1)
	}
	e.call("POST", path, account("jan.bez-maila"), etag(p.Version)).expect(t, http.StatusOK)
	other := e.person("Drugi", nil)
	e.call("POST", "/v1/persons/"+other.Id.String()+"/account", account("jan.bez-maila"), etag(other.Version)).
		expectProblem(t, http.StatusUnprocessableEntity, "login_taken")
	e.process(&fakeProvider{})
	invited := into[api.Person](t, e.call("GET", "/v1/persons/"+p.Id.String(), nil).expect(t, http.StatusOK))
	e.call("POST", path, account("jan.inny"), etag(invited.Version)).expectProblem(t, http.StatusUnprocessableEntity, "login_immutable")
	e.call("POST", path, account("jan.bez-maila"), etag(invited.Version)).expect(t, http.StatusOK)
}

func (e env) requestAccount(login string) api.Person {
	e.t.Helper()
	p := into[api.Person](e.t, e.call("POST", "/v1/persons", map[string]any{
		"firstName": "Ola", "lastName": "Konto", "email": login + "@example.com",
	}).expect(e.t, http.StatusCreated))
	return into[api.Person](e.t, e.call("POST", "/v1/persons/"+p.Id.String()+"/account", map[string]any{"login": login, "email": login + "@example.com"}, etag(1)).
		expect(e.t, http.StatusOK))
}

func TestL01AccountWithEmailPassesLoginAndEmail(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.requestAccount("ola.konto")
	provider := &fakeProvider{}
	e.process(provider)
	if len(provider.calls) != 1 || provider.calls[0].Login != "ola.konto" || provider.calls[0].Email == nil || *provider.calls[0].Email != "ola.konto@example.com" {
		t.Fatalf("calls = %+v", provider.calls)
	}
	bare := e.person("Bezmaila", nil)
	e.call("POST", "/v1/persons/"+bare.Id.String()+"/account", account("bez.maila"), etag(bare.Version)).expect(t, http.StatusOK)
	e.process(provider)
	if len(provider.calls) != 2 || provider.calls[1].Email != nil {
		t.Fatalf("calls = %+v", provider.calls)
	}
}

func TestL05ActivationCodeNeedsAnInvitedAccountAndPersonManage(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, _, production := e.tree()
	p := e.person("Kodowa", nil)
	emp := e.employment(p.Id, production.Id, "2026-01-01", nil, full())
	path := "/v1/persons/" + p.Id.String() + "/activation-code"
	e.call("POST", path, nil).expectProblem(t, http.StatusUnprocessableEntity, "account_not_ready")
	e.call("POST", "/v1/persons/"+p.Id.String()+"/account", account("kodowa"), etag(p.Version)).expect(t, http.StatusOK)
	e.call("POST", path, nil).expectProblem(t, http.StatusUnprocessableEntity, "account_not_ready")
	e.process(&fakeProvider{})
	code := into[api.ActivationCode](t, e.call("POST", path, nil).expect(t, http.StatusOK))
	if code.Code == "" || !strings.Contains(code.Url, "userId=zitadel-kodowa") || !code.ExpiresAt.Equal(today.Add(7*24*time.Hour)) {
		t.Fatalf("code = %+v", code)
	}
	expectQR(t, code.Qr, code.Url)
	again := into[api.ActivationCode](t, e.call("POST", path, nil).expect(t, http.StatusOK))
	if again.Code == code.Code {
		t.Fatalf("same code twice: %s", code.Code)
	}
	e.grant(emp.Id, employeeRole, map[string]any{"kind": "self"})
	e.login(p.Id).call("POST", path, nil).expectProblem(t, http.StatusForbidden, "forbidden")
	e.call("POST", "/v1/persons/"+uuid.Must(uuid.NewV7()).String()+"/activation-code", nil).expectProblem(t, http.StatusNotFound, "not_found")
}

func TestL06ActivationCodeFailuresAndTheCodeNeverReachesLogs(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	defer slog.SetDefault(previous)
	e := newEnv(t)
	p := e.requestAccount("logowa")
	e.process(&fakeProvider{})
	path := "/v1/persons/" + p.Id.String() + "/activation-code"
	code := into[api.ActivationCode](t, e.call("POST", path, nil).expect(t, http.StatusOK))
	e.devices.err = errors.New("dial tcp: connection refused")
	e.call("POST", path, nil).expectProblem(t, http.StatusServiceUnavailable, "idp_unavailable")
	e.devices.err = refused{}
	e.call("POST", path, nil).expectProblem(t, http.StatusUnprocessableEntity, "idp_rejected")
	if !strings.Contains(logs.String(), "identity provider unavailable") {
		t.Fatalf("failure not logged: %s", logs.String())
	}
	if strings.Contains(logs.String(), code.Code) {
		t.Fatalf("activation code in logs: %s", logs.String())
	}
}

func TestL09MeReturnsTheActorAndItsPermissions(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, _, production := e.tree()
	anna := e.person("Anna", nil)
	emp := e.employment(anna.Id, production.Id, "2026-01-01", nil, full())
	e.grant(emp.Id, employeeRole, map[string]any{"kind": "self"})
	me := into[api.Me](t, e.login(anna.Id).call("GET", "/v1/me", nil).expect(t, http.StatusOK))
	if me.PersonId != anna.Id || me.LastName != "Anna" || me.Permissions == nil || len(me.Permissions) != 0 {
		t.Fatalf("employee me = %+v", me)
	}
	ctx := context.Background()
	if _, err := e.pool.Exec(ctx, `DELETE FROM role_assignments`); err != nil {
		t.Fatal(err)
	}
	admin, err := e.access.Bootstrap(ctx, store.BootstrapInput{Login: "admin", FirstName: "Admin", LastName: "IT", Email: "it@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	role := into[api.Role](t, e.call("GET", "/v1/roles/"+store.AdministratorRole.String(), nil).expect(t, http.StatusOK))
	me = into[api.Me](t, e.login(admin.ID).call("GET", "/v1/me", nil).expect(t, http.StatusOK))
	want := slices.Sorted(slices.Values(role.Permissions))
	if me.PersonId != admin.ID || me.Login == nil || *me.Login != "admin" || !slices.Equal(me.Permissions, want) {
		t.Fatalf("administrator me = %+v, want %v", me, want)
	}
	e.token = idp.token("stranger")
	e.call("GET", "/v1/me", nil).expectProblem(t, http.StatusForbidden, "unknown_identity")
}

func TestI06SuccessfulJobPublishesTheIdentity(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.requestAccount("ok.konto")
	e.process(&fakeProvider{})
	got := into[api.Person](t, e.call("GET", "/v1/persons/"+p.Id.String(), nil).expect(t, http.StatusOK))
	if got.AccountState != api.PersonAccountStateInvited {
		t.Fatalf("person = %+v", got)
	}
	ids := last(t, e.outbox(store.TopicIdentities), &orgv1.Identities{})
	if ids.GetPersonId() != p.Id.String() || len(ids.GetSubjects()) != 1 || ids.GetSubjects()[0] != "zitadel-ok.konto" || ids.GetVersion() != 1 {
		t.Fatalf("identities = %v", ids)
	}
	e.token = idp.token("zitadel-ok.konto")
	e.call("GET", "/v1/persons", nil).expect(t, http.StatusOK)
}

func TestI07TransientFailureIsRetriedLater(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.requestAccount("later")
	provider := &fakeProvider{err: errors.New("status 503")}
	e.process(provider)
	var attempts int
	var next time.Time
	if err := e.pool.QueryRow(context.Background(), `SELECT attempts, next_attempt_at FROM idp_jobs WHERE person_id = $1`, p.Id).
		Scan(&attempts, &next); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 || !next.After(today) {
		t.Fatalf("job after failure: %d attempts, next %v", attempts, next)
	}
	if got := into[api.Person](t, e.call("GET", "/v1/persons/"+p.Id.String(), nil).expect(t, http.StatusOK)); got.AccountState != api.PersonAccountStatePending {
		t.Fatalf("person = %+v", got)
	}
	if _, err := e.pool.Exec(context.Background(), `UPDATE idp_jobs SET next_attempt_at = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	provider.err = nil
	e.process(provider)
	if got := into[api.Person](t, e.call("GET", "/v1/persons/"+p.Id.String(), nil).expect(t, http.StatusOK)); got.AccountState != api.PersonAccountStateInvited {
		t.Fatalf("person after retry = %+v", got)
	}
}

func TestI08PermanentFailureMarksTheAccountFailed(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.requestAccount("taken")
	e.process(&fakeProvider{err: refused{}})
	got := into[api.Person](t, e.call("GET", "/v1/persons/"+p.Id.String(), nil).expect(t, http.StatusOK))
	if got.AccountState != api.PersonAccountStateFailed || got.AccountError == nil || *got.AccountError != "user already exists" {
		t.Fatalf("person = %+v", got)
	}
	var jobs int
	if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM idp_jobs`).Scan(&jobs); err != nil || jobs != 0 {
		t.Fatalf("%d jobs left: %v", jobs, err)
	}
	again := into[api.Person](t, e.call("POST", "/v1/persons/"+p.Id.String()+"/account", account("taken"), etag(got.Version)).expect(t, http.StatusOK))
	if again.AccountState != api.PersonAccountStatePending {
		t.Fatalf("retried = %+v", again)
	}
}

func TestI09BootstrapCreatesTheFirstAdministratorOnce(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	in := store.BootstrapInput{Login: "admin", FirstName: "Admin", LastName: "IT", Email: "admin@example.com"}
	if _, err := e.access.Bootstrap(ctx, in); !errors.Is(err, organization.ErrAdministratorExists) {
		t.Fatalf("bootstrap next to an administrator = %v", err)
	}
	dropAdministrators := func() {
		if _, err := e.pool.Exec(ctx, `DELETE FROM role_assignments`); err != nil {
			t.Fatal(err)
		}
	}
	bare := newEnv(t)
	if _, err := bare.pool.Exec(ctx, `DELETE FROM role_assignments`); err != nil {
		t.Fatal(err)
	}
	if _, err := bare.access.Bootstrap(ctx, in); !errors.Is(err, organization.ErrNoRootDepartment) {
		t.Fatalf("bootstrap without a root department = %v", err)
	}
	company, _, _ := e.tree()
	dropAdministrators()
	p, err := e.access.Bootstrap(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(ctx, `INSERT INTO identities (subject, person_id) VALUES ('boot', $1)`, p.ID); err != nil {
		t.Fatal(err)
	}
	e.token = idp.token("boot")
	if p.Account != "pending" {
		t.Fatalf("account = %s", p.Account)
	}
	emps := into[api.EmploymentPage](t, e.call("GET", "/v1/employments?personId="+p.ID.String(), nil).expect(t, http.StatusOK))
	if len(emps.Items) != 1 || emps.Items[0].Department[0].DepartmentId != company.Id {
		t.Fatalf("employments = %+v", emps.Items)
	}
	ras := into[api.RoleAssignmentPage](t, e.call("GET", "/v1/role-assignments?employmentId="+emps.Items[0].Id.String(), nil).expect(t, http.StatusOK))
	if len(ras.Items) != 1 || ras.Items[0].RoleId != uuid.MustParse("019a3a00-0000-7000-8000-000000000004") || ras.Items[0].Scope.Kind != api.ScopeKindOrganization {
		t.Fatalf("assignments = %+v", ras.Items)
	}
	if _, err := e.access.Bootstrap(ctx, in); err == nil {
		t.Fatal("second bootstrap succeeded")
	}
	if got := last(t, e.outbox(store.TopicPersons), &orgv1.Person{}); got.GetId() != p.ID.String() {
		t.Fatalf("person event = %v", got)
	}
	if got := last(t, e.outbox(store.TopicEmployments), &orgv1.Employment{}); got.GetPersonId() != p.ID.String() {
		t.Fatalf("employment event = %v", got)
	}
	if got := last(t, e.outbox(store.TopicRoleAssignments), &orgv1.RoleAssignment{}); got.GetPersonId() != p.ID.String() {
		t.Fatalf("role assignment event = %v", got)
	}
}

func TestL09BlockedAccountIsRejectedAtOnceAndActivationNeedsMFA(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	p := e.requestAccount("ola.blok")
	provider := &fakeProvider{methods: map[string][]string{}}
	e.process(provider)
	const subject = "zitadel-ola.blok"
	path := "/v1/persons/" + p.Id.String() + "/account/"
	state := func(want api.PersonAccountState) {
		t.Helper()
		got := into[api.Person](t, e.call("GET", "/v1/persons/"+p.Id.String(), nil).expect(t, http.StatusOK))
		if got.AccountState != want {
			t.Fatalf("account state = %s, want %s", got.AccountState, want)
		}
	}
	identities := func() *orgv1.Identities {
		t.Helper()
		return last(t, e.outbox(store.TopicIdentities), &orgv1.Identities{})
	}
	activate := func() {
		t.Helper()
		if err := e.access.ActivateInvitedAccounts(ctx, provider); err != nil {
			t.Fatal(err)
		}
	}
	person := e
	person.token = idp.token(subject)

	none := e.person("Bezkonta", nil)
	e.call("POST", "/v1/persons/"+none.Id.String()+"/account/block", nil).expectProblem(t, http.StatusUnprocessableEntity, "account_not_ready")
	person.call("POST", path+"block", nil).expectProblem(t, http.StatusForbidden, "forbidden")

	activate()
	state(api.PersonAccountStateInvited)
	provider.methods[subject] = []string{"AUTHENTICATION_METHOD_TYPE_PASSWORD"}
	activate()
	state(api.PersonAccountStateInvited)
	provider.methods[subject] = append(provider.methods[subject], "AUTHENTICATION_METHOD_TYPE_TOTP")
	activate()
	state(api.PersonAccountStateActive)
	person.call("GET", "/v1/me", nil).expect(t, http.StatusOK)

	before := identities().GetVersion()
	blocked := into[api.Person](t, e.call("POST", path+"block", nil).expect(t, http.StatusOK))
	if blocked.AccountState != api.PersonAccountStateBlocked {
		t.Fatalf("blocked = %+v", blocked)
	}
	if got := identities(); !got.GetBlocked() || got.GetVersion() != before+1 || !slices.Equal(got.GetSubjects(), []string{subject}) {
		t.Fatalf("identities event = %v", got)
	}
	e.call("POST", path+"block", nil).expect(t, http.StatusOK)
	person.call("GET", "/v1/me", nil).expectProblem(t, http.StatusForbidden, "account_blocked")
	e.process(provider)
	if !slices.Equal(provider.deactivated, []string{subject}) {
		t.Fatalf("deactivated = %v", provider.deactivated)
	}

	unblocked := into[api.Person](t, e.call("POST", path+"unblock", nil).expect(t, http.StatusOK))
	if unblocked.AccountState != api.PersonAccountStateInvited || identities().GetBlocked() {
		t.Fatalf("unblocked = %+v, identities = %v", unblocked, identities())
	}
	e.call("POST", path+"unblock", nil).expect(t, http.StatusOK)
	person.call("GET", "/v1/me", nil).expect(t, http.StatusOK)
	e.process(provider)
	if !slices.Equal(provider.reactivated, []string{subject}) {
		t.Fatalf("reactivated = %v", provider.reactivated)
	}
	state(api.PersonAccountStateActive)

	e.call("POST", path+"block", nil).expect(t, http.StatusOK)
	e.call("POST", path+"unblock", nil).expect(t, http.StatusOK)
	e.process(provider)
	if len(provider.deactivated) != 1 {
		t.Fatalf("block then unblock before the job deactivated the user: %v", provider.deactivated)
	}
	state(api.PersonAccountStateActive)
	e.call("POST", "/v1/persons/"+uuid.Must(uuid.NewV7()).String()+"/account/block", nil).expectProblem(t, http.StatusNotFound, "not_found")
}
