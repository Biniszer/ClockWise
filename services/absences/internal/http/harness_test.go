package http

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"google.golang.org/protobuf/proto"

	"github.com/Biniszer/clockwise/libs/go/infra/auth"
	"github.com/Biniszer/clockwise/libs/go/infra/events"
	"github.com/Biniszer/clockwise/libs/go/infra/health"
	"github.com/Biniszer/clockwise/libs/go/infra/push"
	commonv1 "github.com/Biniszer/clockwise/services/absences/gen/proto/clockwise/common/v1"
	orgv1 "github.com/Biniszer/clockwise/services/absences/gen/proto/clockwise/organization/v1"
	"github.com/Biniszer/clockwise/services/absences/internal/store"
	"github.com/Biniszer/clockwise/services/absences/migrations"
)

const (
	testIssuer   = "http://idp.test"
	testAudience = "clockwise"
)

var (
	pgURL   string
	dbSeq   atomic.Int64
	signing *rsa.PrivateKey
	jwks    *httptest.Server
	today   = time.Date(2026, time.June, 1, 10, 0, 0, 0, time.UTC)
)

func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	ctx := context.Background()
	pg, err := postgres.Run(ctx, "postgres:18.6", postgres.BasicWaitStrategies())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() { _ = pg.Terminate(ctx) }()
	if pgURL, err = pg.ConnectionString(ctx, "sslmode=disable"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if signing, err = rsa.GenerateKey(rand.Reader, 2048); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	jwks = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{
			{Key: &signing.PublicKey, KeyID: "test", Algorithm: string(jose.RS256), Use: "sig"},
		}})
	}))
	defer jwks.Close()
	admin, err := pgx.Connect(ctx, pgURL)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if _, err := admin.Exec(ctx, "CREATE DATABASE migrated"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	_ = admin.Close(ctx)
	p, err := pool(ctx, "migrated")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	err = migrations.Up(ctx, p)
	p.Close()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return m.Run()
}

func pool(ctx context.Context, name string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(pgURL)
	if err != nil {
		return nil, err
	}
	cfg.ConnConfig.Database = name
	return pgxpool.NewWithConfig(ctx, cfg)
}

func token(subject string) string { return tokenFor(subject, time.Hour) }

func tokenFor(subject string, ttl time.Duration) string {
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: signing}, (&jose.SignerOptions{}).WithHeader("kid", "test"))
	if err != nil {
		panic(err)
	}
	now := time.Now()
	raw, err := jwt.Signed(signer).Claims(jwt.Claims{
		Issuer: testIssuer, Subject: subject, Audience: jwt.Audience{testAudience},
		IssuedAt: jwt.NewNumericDate(now), Expiry: jwt.NewNumericDate(now.Add(ttl)),
	}).Serialize()
	if err != nil {
		panic(err)
	}
	return raw
}

const maxStreams = 3

type env struct {
	t     *testing.T
	pool  *pgxpool.Pool
	url   string
	clock *atomic.Int64
	root  uuid.UUID
	a, b  uuid.UUID
	fte   *[2]int32
}

func newEnv(t *testing.T, checks map[string]health.Check) env {
	t.Helper()
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, pgURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close(ctx) }()
	name := "t" + strconv.FormatInt(dbSeq.Add(1), 10)
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name+" TEMPLATE migrated"); err != nil {
		t.Fatal(err)
	}
	p, err := pool(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	clock := &atomic.Int64{}
	clock.Store(today.UnixNano())
	now := func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	s := store.New(p, now)
	if checks == nil {
		checks = map[string]health.Check{}
	}
	hub := push.NewHub(p.Config().ConnConfig, maxStreams)
	srv := httptest.NewServer(NewRouter(s, checks, auth.New(testIssuer, testAudience, &auth.KeySet{URL: jwks.URL}, s.PersonBySubject), hub))
	t.Cleanup(srv.Close)
	hubCtx, stopHub := context.WithCancel(ctx)
	hubDone := make(chan struct{})
	go func() { _ = hub.Run(hubCtx); close(hubDone) }()
	t.Cleanup(func() { stopHub(); <-hubDone })
	for listening := false; !listening; time.Sleep(5 * time.Millisecond) {
		if err := p.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE datname = current_database() AND state = 'idle' AND query = $1)`, "LISTEN "+push.Channel).Scan(&listening); err != nil {
			t.Fatal(err)
		}
	}
	e := env{t: t, pool: p, url: srv.URL, clock: clock, root: uuid.New(), a: uuid.New(), b: uuid.New(), fte: &[2]int32{1, 1}}
	warsaw := "Europe/Warsaw"
	e.department(e.root, nil, &warsaw)
	e.department(e.a, &e.root, nil)
	e.department(e.b, &e.root, nil)
	return e
}

func pdate(y int, m time.Month, d int) *commonv1.Date {
	return &commonv1.Date{Year: int32(y), Month: int32(m), Day: int32(d)} //nolint:gosec
}

func (e env) feed(topic string, key uuid.UUID, msg proto.Message) {
	e.t.Helper()
	ctx := context.Background()
	var payload []byte
	if msg != nil {
		var err error
		if payload, err = proto.Marshal(msg); err != nil {
			e.t.Fatal(err)
		}
	}
	err := pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		return store.Handlers()[topic](ctx, tx, []events.Received{{Topic: topic, Key: []byte(key.String()), Payload: payload}})
	})
	if err != nil {
		e.t.Fatal(err)
	}
}

func (e env) department(id uuid.UUID, parent *uuid.UUID, zone *string) {
	e.t.Helper()
	d := &orgv1.Department{Id: id.String(), Name: "D", StartDate: pdate(2000, 1, 1), Version: 1,
		TimeZone: []*orgv1.TimeZoneEntry{{From: pdate(2000, 1, 1), TimeZone: zone}}}
	entry := &orgv1.ParentEntry{From: pdate(2000, 1, 1)}
	if parent != nil {
		s := parent.String()
		entry.ParentId = &s
	}
	d.Parent = []*orgv1.ParentEntry{entry}
	e.feed(store.TopicDepartments, id, d)
}

func (e env) person(subject string) uuid.UUID {
	e.t.Helper()
	id := uuid.Must(uuid.NewV7())
	e.feed(store.TopicPersons, id, &orgv1.Person{Id: id.String(), FirstName: "Anna", LastName: subject, Version: 1})
	e.feed(store.TopicIdentities, id, &orgv1.Identities{PersonId: id.String(), Subjects: []string{subject}, Version: 1})
	return id
}

func (e env) employment(person, department uuid.UUID, end *commonv1.Date) uuid.UUID {
	e.t.Helper()
	id := uuid.Must(uuid.NewV7())
	e.feed(store.TopicEmployments, id, &orgv1.Employment{Id: id.String(), PersonId: person.String(), StartDate: pdate(2025, 1, 1),
		EndDate: end, Department: []*orgv1.DepartmentEntry{{From: pdate(2025, 1, 1), DepartmentId: department.String()}},
		Fte:          []*orgv1.FteEntry{{From: pdate(2025, 1, 1), Fte: &commonv1.Fte{Numerator: e.fte[0], Denominator: e.fte[1]}}},
		FullTimeNorm: []*orgv1.FullTimeNormEntry{{From: pdate(2025, 1, 1), DailyMinutes: 480, WeeklyMinutes: 2400}}, Version: 1})
	return id
}

func (e env) grant(employment uuid.UUID, sc *orgv1.Scope, permissions ...string) {
	e.t.Helper()
	role := uuid.Must(uuid.NewV7())
	e.feed(store.TopicRoles, role, &orgv1.Role{Id: role.String(), Name: "r", Permissions: permissions, Version: 1})
	id := uuid.Must(uuid.NewV7())
	e.feed(store.TopicRoleAssignment, id, &orgv1.RoleAssignment{Id: id.String(), EmploymentId: employment.String(), PersonId: proto.String(e.holder(employment).String()), RoleId: role.String(), Scope: sc, Version: 1})
}

func organizationScope() *orgv1.Scope {
	return &orgv1.Scope{Kind: &orgv1.Scope_Organization{Organization: &orgv1.OrganizationScope{}}}
}

func departmentScope(d uuid.UUID) *orgv1.Scope {
	return &orgv1.Scope{Kind: &orgv1.Scope_Departments{Departments: &orgv1.DepartmentsScope{
		Entries: []*orgv1.DepartmentScope{{DepartmentId: d.String(), IncludeSubtree: true}}}}}
}

func (e env) manager(subject string, sc *orgv1.Scope, extra ...string) string {
	e.t.Helper()
	p := e.person(subject)
	e.grant(e.employment(p, e.root, nil), sc, append([]string{store.PermissionApprove, store.PermissionEnter, store.PermissionEntitlement}, extra...)...)
	return token(subject)
}

type response struct {
	status int
	body   []byte
	code   string
}

func (e env) call(method, path, bearer string, body any) response {
	e.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			e.t.Fatal(err)
		}
	}
	req, err := http.NewRequestWithContext(context.Background(), method, e.url+path, &buf)
	if err != nil {
		e.t.Fatal(err)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out bytes.Buffer
	_, _ = out.ReadFrom(resp.Body)
	r := response{status: resp.StatusCode, body: out.Bytes()}
	var p struct{ Code string }
	_ = json.Unmarshal(r.body, &p)
	r.code = p.Code
	return r
}

func (r response) expect(t *testing.T, status int, code ...string) response {
	t.Helper()
	if r.status != status || len(code) > 0 && r.code != code[0] {
		t.Fatalf("got %d %q, want %d %v: %s", r.status, r.code, status, code, r.body)
	}
	return r
}

func into[T any](t *testing.T, r response) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(r.body, &v); err != nil {
		t.Fatalf("%v: %s", err, r.body)
	}
	return v
}

func eventsOf(topic string, key, payload []byte) []events.Received {
	return []events.Received{{Topic: topic, Key: key, Payload: payload}}
}

func (e env) holder(employment uuid.UUID) uuid.UUID {
	e.t.Helper()
	var person uuid.UUID
	if err := e.pool.QueryRow(context.Background(), `SELECT person_id FROM employments_copy WHERE id = $1`, employment).Scan(&person); err != nil {
		e.t.Fatal(err)
	}
	return person
}
