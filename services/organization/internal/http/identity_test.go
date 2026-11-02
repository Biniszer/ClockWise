package http

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	"github.com/Biniszer/clockwise/libs/go/infra/auth"
	"github.com/Biniszer/clockwise/services/organization/gen/api"
	orgv1 "github.com/Biniszer/clockwise/services/organization/gen/proto/clockwise/organization/v1"
	"github.com/Biniszer/clockwise/services/organization/internal/organization"
	"github.com/Biniszer/clockwise/services/organization/internal/store"
)

const (
	testIssuer   = "http://idp.test"
	testAudience = "clockwise"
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

func (i *issuer) token(subject string) string {
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: i.key}, (&jose.SignerOptions{}).WithHeader("kid", "test"))
	if err != nil {
		panic(err)
	}
	now := time.Now()
	raw, err := jwt.Signed(signer).Claims(jwt.Claims{
		Issuer: testIssuer, Subject: subject, Audience: jwt.Audience{testAudience},
		IssuedAt: jwt.NewNumericDate(now), Expiry: jwt.NewNumericDate(now.Add(time.Hour)),
	}).Serialize()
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
	calls       []string
	deleted     []string
	err         error
	machines    []string
	keys        map[string][]string
	removed     []string
	deactivated []string
	deviceErr   error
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

func (f *fakeProvider) RemoveMachineKey(_ context.Context, _, keyID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removed = append(f.removed, keyID)
	return f.deviceErr
}

func (f *fakeProvider) DeactivateUser(_ context.Context, userID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deviceErr != nil {
		return f.deviceErr
	}
	f.deactivated = append(f.deactivated, userID)
	return nil
}

func (f *fakeProvider) DeleteUser(_ context.Context, subject string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, subject)
	return f.err
}

func (f *fakeProvider) CreateUser(_ context.Context, _, _, email string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, email)
	if f.err != nil {
		return "", f.err
	}
	return "zitadel-" + email, nil
}

type refused struct{}

func (refused) Error() string   { return "user already exists" }
func (refused) Permanent() bool { return true }

func (e env) process(provider store.IdentityProvider) {
	e.t.Helper()
	if _, err := e.store.ProcessIdentityJob(context.Background(), provider); err != nil {
		e.t.Fatal(err)
	}
}

func TestI05AccountNeedsEmail(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.person("Bezmaila", nil)
	e.call("POST", "/v1/persons/"+p.Id.String()+"/account", nil, etag(p.Version)).
		expectProblem(t, http.StatusUnprocessableEntity, "email_required")
	withEmail := into[api.Person](t, e.call("POST", "/v1/persons", map[string]any{
		"firstName": "Ola", "lastName": "Mail", "email": "ola@example.com",
	}).expect(t, http.StatusCreated))
	pending := into[api.Person](t, e.call("POST", "/v1/persons/"+withEmail.Id.String()+"/account", nil, etag(1)).
		expect(t, http.StatusAccepted))
	if pending.AccountState != api.PersonAccountStatePending || pending.Version != 2 {
		t.Fatalf("person = %+v", pending)
	}
	if got := last(t, e.outbox(store.TopicPersons), &orgv1.Person{}); got.GetAccountState() != orgv1.AccountState_ACCOUNT_STATE_PENDING {
		t.Fatalf("event = %v", got)
	}
	e.call("POST", "/v1/persons/"+withEmail.Id.String()+"/account", nil, etag(2)).expect(t, http.StatusOK)
}

func (e env) requestAccount(email string) api.Person {
	e.t.Helper()
	p := into[api.Person](e.t, e.call("POST", "/v1/persons", map[string]any{
		"firstName": "Ola", "lastName": "Konto", "email": email,
	}).expect(e.t, http.StatusCreated))
	return into[api.Person](e.t, e.call("POST", "/v1/persons/"+p.Id.String()+"/account", nil, etag(1)).
		expect(e.t, http.StatusAccepted))
}

func TestI06SuccessfulJobPublishesTheIdentity(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.requestAccount("ok@example.com")
	e.process(&fakeProvider{})
	got := into[api.Person](t, e.call("GET", "/v1/persons/"+p.Id.String(), nil).expect(t, http.StatusOK))
	if got.AccountState != api.PersonAccountStateInvited {
		t.Fatalf("person = %+v", got)
	}
	ids := last(t, e.outbox(store.TopicIdentities), &orgv1.Identities{})
	if ids.GetPersonId() != p.Id.String() || len(ids.GetSubjects()) != 1 || ids.GetSubjects()[0] != "zitadel-ok@example.com" || ids.GetVersion() != 1 {
		t.Fatalf("identities = %v", ids)
	}
	e.token = idp.token("zitadel-ok@example.com")
	e.call("GET", "/v1/persons", nil).expect(t, http.StatusOK)
}

func TestI07TransientFailureIsRetriedLater(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.requestAccount("later@example.com")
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
	p := e.requestAccount("taken@example.com")
	e.process(&fakeProvider{err: refused{}})
	got := into[api.Person](t, e.call("GET", "/v1/persons/"+p.Id.String(), nil).expect(t, http.StatusOK))
	if got.AccountState != api.PersonAccountStateFailed || got.AccountError == nil || *got.AccountError != "user already exists" {
		t.Fatalf("person = %+v", got)
	}
	var jobs int
	if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM idp_jobs`).Scan(&jobs); err != nil || jobs != 0 {
		t.Fatalf("%d jobs left: %v", jobs, err)
	}
	again := into[api.Person](t, e.call("POST", "/v1/persons/"+p.Id.String()+"/account", nil, etag(got.Version)).expect(t, http.StatusAccepted))
	if again.AccountState != api.PersonAccountStatePending {
		t.Fatalf("retried = %+v", again)
	}
}

func TestI09BootstrapCreatesTheFirstAdministratorOnce(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	in := store.BootstrapInput{FirstName: "Admin", LastName: "IT", Email: "admin@example.com"}
	if _, err := e.store.Bootstrap(ctx, in); !errors.Is(err, organization.ErrAdministratorExists) {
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
	if _, err := bare.store.Bootstrap(ctx, in); !errors.Is(err, organization.ErrNoRootDepartment) {
		t.Fatalf("bootstrap without a root department = %v", err)
	}
	company, _, _ := e.tree()
	dropAdministrators()
	p, err := e.store.Bootstrap(ctx, in)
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
	if len(ras.Items) != 1 || ras.Items[0].RoleId != uuid.MustParse("019a3a00-0000-7000-8000-000000000004") || ras.Items[0].Scope.Kind != api.Organization {
		t.Fatalf("assignments = %+v", ras.Items)
	}
	if _, err := e.store.Bootstrap(ctx, in); err == nil {
		t.Fatal("second bootstrap succeeded")
	}
	var events []published
	for _, topic := range []string{store.TopicPersons, store.TopicEmployments, store.TopicRoleAssignments} {
		events = append(events, e.outbox(topic)...)
	}
	var person orgv1.Person
	if err := proto.Unmarshal(e.outbox(store.TopicPersons)[len(e.outbox(store.TopicPersons))-1].payload, &person); err != nil ||
		person.GetAccountState() != orgv1.AccountState_ACCOUNT_STATE_PENDING {
		t.Fatalf("person event = %v, %v", &person, err)
	}
	if len(events) < 3 {
		t.Fatalf("published %d events", len(events))
	}
}
