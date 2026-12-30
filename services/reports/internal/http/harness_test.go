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
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"
	"google.golang.org/protobuf/proto"

	"github.com/Biniszer/clockwise/libs/go/infra/auth"
	"github.com/Biniszer/clockwise/libs/go/infra/events"
	"github.com/Biniszer/clockwise/libs/go/infra/health"
	"github.com/Biniszer/clockwise/libs/go/infra/push"
	commonv1 "github.com/Biniszer/clockwise/services/reports/gen/proto/clockwise/common/v1"
	orgv1 "github.com/Biniszer/clockwise/services/reports/gen/proto/clockwise/organization/v1"
	"github.com/Biniszer/clockwise/services/reports/internal/files"
	"github.com/Biniszer/clockwise/services/reports/internal/store"
	"github.com/Biniszer/clockwise/services/reports/migrations"
)

const (
	testIssuer   = "http://idp.test"
	testAudience = "clockwise"
	s3Key        = "clockwise"
	s3Secret     = "clockwise-secret"
)

var (
	pgURL    string
	s3URL    string
	dbSeq    atomic.Int64
	signing  *rsa.PrivateKey
	jwks     *httptest.Server
	today    = time.Date(2026, time.June, 1, 10, 0, 0, 0, time.UTC)
	stderr   = os.Stderr
	failWith = func(err error) int { _, _ = fmt.Fprintln(stderr, err); return 1 }
)

func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	ctx := context.Background()
	pg, err := postgres.Run(ctx, "postgres:18.6", postgres.BasicWaitStrategies())
	if err != nil {
		return failWith(err)
	}
	defer func() { _ = pg.Terminate(ctx) }()
	if pgURL, err = pg.ConnectionString(ctx, "sslmode=disable"); err != nil {
		return failWith(err)
	}
	rustfs, err := testcontainers.Run(ctx, "rustfs/rustfs:1.1.0",
		testcontainers.WithExposedPorts("9000/tcp"),
		testcontainers.WithEnv(map[string]string{"RUSTFS_ACCESS_KEY": s3Key, "RUSTFS_SECRET_KEY": s3Secret}),
		testcontainers.WithWaitStrategy(wait.ForListeningPort("9000/tcp")))
	if err != nil {
		return failWith(err)
	}
	defer func() { _ = rustfs.Terminate(ctx) }()
	endpoint, err := rustfs.PortEndpoint(ctx, "9000/tcp", "http")
	if err != nil {
		return failWith(err)
	}
	s3URL = endpoint
	if signing, err = rsa.GenerateKey(rand.Reader, 2048); err != nil {
		return failWith(err)
	}
	jwks = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{
			{Key: &signing.PublicKey, KeyID: "test", Algorithm: string(jose.RS256), Use: "sig"},
		}})
	}))
	defer jwks.Close()
	admin, err := pgx.Connect(ctx, pgURL)
	if err != nil {
		return failWith(err)
	}
	if _, err := admin.Exec(ctx, "CREATE DATABASE migrated"); err != nil {
		return failWith(err)
	}
	_ = admin.Close(ctx)
	p, err := pool(ctx, "migrated")
	if err != nil {
		return failWith(err)
	}
	err = migrations.Up(ctx, p)
	p.Close()
	if err != nil {
		return failWith(err)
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

func token(subject string) string {
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: signing}, (&jose.SignerOptions{}).WithHeader("kid", "test"))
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

type env struct {
	t     *testing.T
	pool  *pgxpool.Pool
	files *files.Store
	store *store.Store
	url   string
	clock *atomic.Int64
	root  uuid.UUID
}

func newEnv(t *testing.T) env {
	t.Helper()
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, pgURL)
	if err != nil {
		t.Fatal(err)
	}
	name := "t" + strconv.FormatInt(dbSeq.Add(1), 10)
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name+" TEMPLATE migrated"); err != nil {
		t.Fatal(err)
	}
	_ = admin.Close(ctx)
	p, err := pool(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	objects := files.New(s3URL, "us-east-1", s3Key, s3Secret, "test-"+name)
	var created error
	for range 60 {
		if created = objects.EnsureBucket(ctx); created == nil {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if created != nil {
		t.Fatal(created)
	}
	clock := &atomic.Int64{}
	clock.Store(today.UnixNano())
	now := func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	s := store.New(p, now, objects)
	hub := push.NewHub(p.Config().ConnConfig, 3)
	srv := httptest.NewServer(NewRouter(s, map[string]health.Check{}, auth.New(testIssuer, testAudience, &auth.KeySet{URL: jwks.URL}, s.PersonBySubject), hub))
	t.Cleanup(srv.Close)
	e := env{t: t, pool: p, files: objects, store: s, url: srv.URL, clock: clock, root: uuid.New()}
	e.department(e.root, nil, "Firma")
	return e
}

func pdate(y, m, d int32) *commonv1.Date {
	return &commonv1.Date{Year: y, Month: m, Day: d}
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

func (e env) count(query string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e env) department(id uuid.UUID, parent *uuid.UUID, name string) {
	e.t.Helper()
	entry := &orgv1.ParentEntry{From: pdate(2000, 1, 1)}
	if parent != nil {
		s := parent.String()
		entry.ParentId = &s
	}
	e.feed(store.TopicDepartments, id, &orgv1.Department{Id: id.String(), Name: name, StartDate: pdate(2000, 1, 1), Version: 1,
		Parent: []*orgv1.ParentEntry{entry}})
}

func (e env) person(subject string) uuid.UUID {
	e.t.Helper()
	id := uuid.Must(uuid.NewV7())
	e.feed(store.TopicPersons, id, &orgv1.Person{Id: id.String(), FirstName: "Anna", LastName: subject, Version: 1})
	e.feed(store.TopicIdentities, id, &orgv1.Identities{PersonId: id.String(), Subjects: []string{subject}, Version: 1})
	return id
}

func (e env) employment(person uuid.UUID, departments ...*orgv1.DepartmentEntry) uuid.UUID {
	e.t.Helper()
	id := uuid.Must(uuid.NewV7())
	e.feed(store.TopicEmployments, id, &orgv1.Employment{Id: id.String(), PersonId: person.String(), StartDate: pdate(2025, 1, 1),
		Department: departments, Fte: []*orgv1.FteEntry{{From: pdate(2025, 1, 1), Fte: &commonv1.Fte{Numerator: 1, Denominator: 1}}},
		Version: 1})
	return id
}

func in(department uuid.UUID, y, m, d int32) *orgv1.DepartmentEntry {
	return &orgv1.DepartmentEntry{From: pdate(y, m, d), DepartmentId: department.String()}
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

func (e env) user(subject string, sc *orgv1.Scope, permissions ...string) string {
	e.t.Helper()
	e.grant(e.employment(e.person(subject), in(e.root, 2025, 1, 1)), sc, permissions...)
	return token(subject)
}

type response struct {
	status int
	body   []byte
	header http.Header
	code   string
}

func (e env) call(method, path, bearer string, body any, headers ...string) response {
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
	req.Header.Set("Authorization", "Bearer "+bearer)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out bytes.Buffer
	_, _ = out.ReadFrom(resp.Body)
	r := response{status: resp.StatusCode, body: out.Bytes(), header: resp.Header}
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

func selfScope() *orgv1.Scope {
	return &orgv1.Scope{Kind: &orgv1.Scope_Self{Self: &orgv1.SelfScope{}}}
}

func (e env) feedRaw(topic string, key uuid.UUID, payload []byte) {
	e.t.Helper()
	ctx := context.Background()
	err := pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		return store.Handlers()[topic](ctx, tx, []events.Received{{Topic: topic, Key: []byte(key.String()), Payload: payload}})
	})
	if err != nil {
		e.t.Fatal(err)
	}
}

func (e env) feedKey(topic, key string, payload []byte) {
	e.t.Helper()
	ctx := context.Background()
	err := pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		return store.Handlers()[topic](ctx, tx, []events.Received{{Topic: topic, Key: []byte(key), Payload: payload}})
	})
	if err != nil {
		e.t.Fatal(err)
	}
}

func (e env) holder(employment uuid.UUID) uuid.UUID {
	e.t.Helper()
	var person uuid.UUID
	if err := e.pool.QueryRow(context.Background(), `SELECT person_id FROM employments_copy WHERE id = $1`, employment).Scan(&person); err != nil {
		e.t.Fatal(err)
	}
	return person
}
