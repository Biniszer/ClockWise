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
	"sync"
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
	"github.com/Biniszer/clockwise/services/schedules/gen/api"
	commonv1 "github.com/Biniszer/clockwise/services/schedules/gen/proto/clockwise/common/v1"
	orgv1 "github.com/Biniszer/clockwise/services/schedules/gen/proto/clockwise/organization/v1"
	schv1 "github.com/Biniszer/clockwise/services/schedules/gen/proto/clockwise/schedules/v1"
	"github.com/Biniszer/clockwise/services/schedules/internal/store"
	"github.com/Biniszer/clockwise/services/schedules/migrations"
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
	today   = time.Date(2026, time.May, 20, 10, 0, 0, 0, time.UTC)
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
	e := env{t: t, pool: p, url: srv.URL, clock: clock, root: uuid.New(), a: uuid.New(), b: uuid.New()}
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
		EndDate: end, Department: []*orgv1.DepartmentEntry{{From: pdate(2025, 1, 1), DepartmentId: department.String()}}, Version: 1})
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
	e.grant(e.employment(p, e.root, nil), sc, append([]string{store.PermissionEdit, store.PermissionPublish}, extra...)...)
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

type shift struct {
	Start        string `json:"start"`
	End          string `json:"end"`
	BreakMinutes *int   `json:"breakMinutes,omitempty"`
}

func draft(employment uuid.UUID, date string, shifts ...shift) map[string]any {
	day := map[string]any{"dayType": "work", "shifts": shifts}
	if len(shifts) == 0 {
		day = map[string]any{"dayType": "day_off", "shifts": []shift{}}
	}
	return map[string]any{"employmentId": employment, "date": date, "day": day}
}

func (e env) save(bearer string, days ...map[string]any) []api.Warning {
	e.t.Helper()
	return into[api.Warnings](e.t, e.call("PUT", "/v1/drafts", bearer, map[string]any{"days": days}).expect(e.t, http.StatusOK)).Warnings
}

func (e env) publish(bearer string, department uuid.UUID, from, to string, accept bool) response {
	e.t.Helper()
	return e.call("POST", "/v1/departments/"+department.String()+"/publications", bearer,
		map[string]any{"from": from, "to": to, "acceptWarnings": accept})
}

func kinds(ws []api.Warning) map[api.WarningKind]int {
	out := map[api.WarningKind]int{}
	for _, w := range ws {
		out[w.Kind]++
	}
	return out
}

func (e env) outbox() []*schv1.PlanMonth {
	e.t.Helper()
	rows, err := e.pool.Query(context.Background(), `SELECT payload FROM outbox WHERE topic = $1 ORDER BY id`, store.TopicPlans)
	if err != nil {
		e.t.Fatal(err)
	}
	payloads, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		e.t.Fatal(err)
	}
	var out []*schv1.PlanMonth
	for _, p := range payloads {
		var m schv1.PlanMonth
		if err := proto.Unmarshal(p, &m); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, &m)
	}
	return out
}

func (e env) count(sql string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func TestT18CollisionWarnsInDraftAndBlocksPublication(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	m := e.manager("piotr", organizationScope())
	anna := e.person("anna")
	a, b := e.employment(anna, e.a, nil), e.employment(anna, e.b, nil)
	if ws := e.save(m, draft(a, "2026-06-03", shift{"06:00", "14:00", nil})); len(ws) != 0 {
		t.Fatalf("first draft warned: %+v", ws)
	}
	e.publish(m, e.a, "2026-06-01", "2026-06-30", false).expect(t, http.StatusOK)
	ws := e.save(m, draft(b, "2026-06-03", shift{"12:00", "16:00", nil}))
	if len(ws) != 1 || ws[0].Kind != api.Collision || ws[0].Detail.OtherEmploymentId == nil || *ws[0].Detail.OtherEmploymentId != a {
		t.Fatalf("draft warnings = %+v, want collision with %s", ws, a)
	}
	p := into[api.PublicationProblem](t, e.publish(m, e.b, "2026-06-01", "2026-06-30", true).expect(t, http.StatusConflict, "collision"))
	if len(p.Warnings) != 1 || p.Warnings[0].EmploymentId != b {
		t.Fatalf("collision problem = %+v", p)
	}
	if n := e.count(`SELECT count(*) FROM plan_months WHERE employment_id = $1 AND version > 0`, b); n != 0 {
		t.Fatalf("B published %d months", n)
	}
}

func TestT19FirstPublicationWins(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	m := e.manager("piotr", organizationScope())
	anna := e.person("anna")
	a, b := e.employment(anna, e.a, nil), e.employment(anna, e.b, nil)
	e.save(m, draft(a, "2026-06-03", shift{"06:00", "14:00", nil}))
	if ws := e.save(m, draft(b, "2026-06-03", shift{"12:00", "16:00", nil})); kinds(ws)[api.Collision] != 1 {
		t.Fatalf("second draft warnings = %+v", ws)
	}
	grid := into[api.DepartmentSchedule](t, e.call("GET", "/v1/departments/"+e.a.String()+"/schedule?from=2026-06-01&to=2026-06-07", m, nil).expect(t, http.StatusOK))
	if len(grid.Employments) != 1 || kinds(grid.Employments[0].Days[2].Warnings)[api.Collision] != 1 {
		t.Fatalf("grid of A = %+v, want collision on 3.06", grid)
	}
	e.publish(m, e.a, "2026-06-01", "2026-06-30", false).expect(t, http.StatusOK)
	e.publish(m, e.b, "2026-06-01", "2026-06-30", false).expect(t, http.StatusConflict, "collision")
}

func TestT20DailyRestWarning(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	m := e.manager("piotr", organizationScope())
	a := e.employment(e.person("anna"), e.a, nil)
	ws := e.save(m, draft(a, "2026-06-08", shift{"14:00", "22:00", nil}), draft(a, "2026-06-09", shift{"06:00", "14:00", nil}))
	if len(ws) != 1 || ws[0].Kind != api.RestDaily || *ws[0].Detail.RestMinutes != 480 {
		t.Fatalf("warnings = %+v, want rest_daily 480", ws)
	}
}

func TestSC02PublishedInstantsFollowInheritedZone(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	m := e.manager("piotr", organizationScope())
	a := e.employment(e.person("anna"), e.a, nil)
	e.save(m, draft(a, "2026-06-03", shift{"22:00", "06:00", nil}))
	e.publish(m, e.a, "2026-06-01", "2026-06-30", false).expect(t, http.StatusOK)
	got := e.outbox()
	if len(got) != 1 || len(got[0].Days) != 1 {
		t.Fatalf("outbox = %+v", got)
	}
	s := got[0].Days[0].Shifts[0]
	if !s.Start.AsTime().Equal(time.Date(2026, 6, 3, 20, 0, 0, 0, time.UTC)) || !s.End.AsTime().Equal(time.Date(2026, 6, 4, 4, 0, 0, 0, time.UTC)) {
		t.Fatalf("shift = %s..%s, want 20:00Z..04:00Z next day", s.Start.AsTime(), s.End.AsTime())
	}
	if got[0].Month.Month != 6 || got[0].Version != 1 || got[0].Days[0].DayType != schv1.DayType_DAY_TYPE_WORK {
		t.Fatalf("plan month = %+v", got[0])
	}
}

func TestSC04OutsideEmployment(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	m := e.manager("piotr", organizationScope())
	a := e.employment(e.person("anna"), e.a, pdate(2026, 6, 10))
	if ws := e.save(m, draft(a, "2026-06-11", shift{"06:00", "14:00", nil})); kinds(ws)[api.OutsideEmployment] != 1 {
		t.Fatalf("warnings = %+v", ws)
	}
}

func TestSC05WarningsNeedConscientiousAcceptance(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	m := e.manager("piotr", organizationScope())
	a := e.employment(e.person("anna"), e.a, nil)
	e.save(m, draft(a, "2026-06-08", shift{"14:00", "22:00", nil}), draft(a, "2026-06-09", shift{"06:00", "14:00", nil}))
	p := into[api.PublicationProblem](t, e.publish(m, e.a, "2026-06-01", "2026-06-30", false).expect(t, http.StatusUnprocessableEntity, "warnings_not_accepted"))
	if kinds(p.Warnings)[api.RestDaily] != 1 || len(e.outbox()) != 0 {
		t.Fatalf("problem = %+v, outbox %d", p, len(e.outbox()))
	}
	pub := into[api.Publication](t, e.publish(m, e.a, "2026-06-01", "2026-06-30", true).expect(t, http.StatusOK))
	if len(pub.Published) != 1 || pub.Published[0].Version != 1 {
		t.Fatalf("publication = %+v", pub)
	}
	if n := e.count(`SELECT count(*) FROM plan_audit WHERE kind = 'publish' AND warnings @> '[{"kind":"rest_daily"}]'`); n != 1 {
		t.Fatalf("audit rows with accepted warning = %d", n)
	}
	if got := e.outbox(); len(got) != 1 || len(got[0].Days) != 2 {
		t.Fatalf("outbox = %+v", got)
	}
}

func TestSC06RepublishedDayIsMarkedChanged(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	m := e.manager("piotr", organizationScope())
	anna := e.person("anna")
	a := e.employment(anna, e.a, nil)
	e.save(m, draft(a, "2026-06-03", shift{"06:00", "14:00", nil}))
	e.publish(m, e.a, "2026-06-01", "2026-06-30", false).expect(t, http.StatusOK)
	e.save(m, draft(a, "2026-06-03", shift{"07:00", "15:00", nil}))
	pub := into[api.Publication](t, e.publish(m, e.a, "2026-06-01", "2026-06-30", false).expect(t, http.StatusOK))
	if pub.Published[0].Version != 2 {
		t.Fatalf("version = %d", pub.Published[0].Version)
	}
	own := into[api.PersonSchedule](t, e.call("GET", "/v1/persons/"+anna.String()+"/schedule?from=2026-06-01&to=2026-06-07", token("anna"), nil).expect(t, http.StatusOK))
	d := own.Employments[0].Days[0]
	if !d.Changed || d.Shifts[0].Start != "07:00" {
		t.Fatalf("own day = %+v", d)
	}
	if n := e.count(`SELECT count(*) FROM plan_audit WHERE before->'shifts'->0->>'start' = '06:00'`); n != 1 {
		t.Fatalf("audit with previous day = %d", n)
	}
}

func TestSC07OneEventPerTouchedMonth(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	m := e.manager("piotr", organizationScope())
	a := e.employment(e.person("anna"), e.a, nil)
	e.save(m, draft(a, "2026-06-30", shift{"06:00", "14:00", nil}), draft(a, "2026-07-01", shift{"06:00", "14:00", nil}))
	pub := into[api.Publication](t, e.publish(m, e.a, "2026-06-01", "2026-07-31", false).expect(t, http.StatusOK))
	if len(pub.Published) != 2 || len(e.outbox()) != 2 {
		t.Fatalf("publication = %+v", pub)
	}
	e.save(m, draft(a, "2026-07-02", shift{"06:00", "14:00", nil}))
	pub = into[api.Publication](t, e.publish(m, e.a, "2026-06-01", "2026-07-31", false).expect(t, http.StatusOK))
	if len(pub.Published) != 1 || pub.Published[0].Month.Month() != time.July || len(e.outbox()) != 3 {
		t.Fatalf("second publication = %+v", pub)
	}
}

func TestSC08PastDayNeedsEditPast(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	m := e.manager("piotr", organizationScope())
	past := e.manager("ola", organizationScope(), store.PermissionEditPast)
	a := e.employment(e.person("anna"), e.a, nil)
	e.call("PUT", "/v1/drafts", m, map[string]any{"days": []any{draft(a, "2026-05-15", shift{"06:00", "14:00", nil})}}).expect(t, http.StatusForbidden, "past_day")
	e.save(past, draft(a, "2026-05-15", shift{"06:00", "14:00", nil}))
	e.publish(m, e.a, "2026-05-01", "2026-05-31", false).expect(t, http.StatusForbidden, "past_day")
	e.publish(past, e.a, "2026-05-01", "2026-05-31", false).expect(t, http.StatusOK)
	if n := e.count(`SELECT count(*) FROM plan_audit WHERE kind = 'publish_past'`); n != 1 {
		t.Fatalf("publish_past audit rows = %d", n)
	}
}

func TestSC09Scope(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	m := e.manager("piotr", departmentScope(e.a))
	anna := e.person("anna")
	a, b := e.employment(anna, e.a, nil), e.employment(anna, e.b, nil)
	other := e.employment(e.person("ewa"), e.b, nil)
	e.call("GET", "/v1/departments/"+e.b.String()+"/schedule?from=2026-06-01&to=2026-06-07", m, nil).expect(t, http.StatusForbidden, "forbidden")
	e.call("PUT", "/v1/drafts", m, map[string]any{"days": []any{draft(other, "2026-06-03", shift{"06:00", "14:00", nil})}}).expect(t, http.StatusForbidden, "forbidden")
	boss := e.manager("ola", organizationScope())
	e.save(boss, draft(b, "2026-06-03", shift{"06:00", "14:00", nil}))
	ws := e.save(m, draft(a, "2026-06-03", shift{"12:00", "16:00", nil}))
	if len(ws) != 1 || ws[0].Kind != api.Collision || ws[0].Detail.OtherEmploymentId != nil || ws[0].Detail.From == nil {
		t.Fatalf("warnings = %+v, want collision without the other employment", ws)
	}
	grid := into[api.DepartmentSchedule](t, e.call("GET", "/v1/departments/"+e.a.String()+"/schedule?from=2026-06-01&to=2026-06-07", m, nil).expect(t, http.StatusOK))
	if len(grid.Employments) != 1 || grid.Employments[0].EmploymentId != a || grid.Employments[0].LastName != "anna" {
		t.Fatalf("grid = %+v", grid)
	}
	e.call("GET", "/v1/persons/"+anna.String()+"/schedule?from=2026-06-01&to=2026-06-07", token("anna"), nil).expect(t, http.StatusOK)
	e.call("GET", "/v1/persons/"+anna.String()+"/schedule?from=2026-06-01&to=2026-06-07", token("ewa"), nil).expect(t, http.StatusForbidden, "forbidden")
	e.call("GET", "/v1/persons/"+anna.String()+"/schedule?from=2026-06-01&to=2026-12-31", token("anna"), nil).expect(t, http.StatusBadRequest, "invalid_range")
}

func TestSC10ConcurrentPublicationsOfOnePerson(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	m := e.manager("piotr", organizationScope())
	anna := e.person("anna")
	a, b := e.employment(anna, e.a, nil), e.employment(anna, e.b, nil)
	e.save(m, draft(a, "2026-06-03", shift{"06:00", "14:00", nil}), draft(b, "2026-06-03", shift{"12:00", "16:00", nil}))
	var wg sync.WaitGroup
	statuses := make([]int, 2)
	for i, d := range []uuid.UUID{e.a, e.b} {
		wg.Go(func() { statuses[i] = e.publish(m, d, "2026-06-01", "2026-06-30", false).status })
	}
	wg.Wait()
	ok := 0
	for _, s := range statuses {
		if s == http.StatusOK {
			ok++
		} else if s != http.StatusConflict {
			t.Fatalf("status %d", s)
		}
	}
	if ok != 1 {
		t.Fatalf("statuses = %v, want exactly one 200", statuses)
	}
}

func TestSC11PersonTombstoneRemovesPlans(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	m := e.manager("piotr", organizationScope())
	anna := e.person("anna")
	a := e.employment(anna, e.a, nil)
	e.save(m, draft(a, "2026-06-03", shift{"06:00", "14:00", nil}), draft(a, "2026-07-03", shift{"06:00", "14:00", nil}))
	e.publish(m, e.a, "2026-06-01", "2026-07-31", false).expect(t, http.StatusOK)
	e.feed(store.TopicPersons, anna, nil)
	if n := e.count(`SELECT count(*) FROM plan_months WHERE person_id = $1`, anna); n != 0 {
		t.Fatalf("plans left: %d", n)
	}
	if n := e.count(`SELECT count(*) FROM outbox WHERE topic = $1 AND payload IS NULL`, store.TopicPlans); n != 2 {
		t.Fatalf("tombstones = %d, want 2", n)
	}
}

func TestDiscardDraftKeepsPublished(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	m := e.manager("piotr", organizationScope())
	a := e.employment(e.person("anna"), e.a, nil)
	e.save(m, draft(a, "2026-06-03", shift{"06:00", "14:00", nil}))
	e.publish(m, e.a, "2026-06-01", "2026-06-30", false).expect(t, http.StatusOK)
	e.save(m, draft(a, "2026-06-03"))
	e.call("POST", "/v1/drafts/discard", m, map[string]any{"days": []any{map[string]any{"employmentId": a, "date": "2026-06-03"}}}).expect(t, http.StatusNoContent)
	grid := into[api.DepartmentSchedule](t, e.call("GET", "/v1/departments/"+e.a.String()+"/schedule?from=2026-06-03&to=2026-06-03", m, nil).expect(t, http.StatusOK))
	d := grid.Employments[0].Days[0]
	if d.Draft != nil || d.Published == nil || d.Published.Shifts[0].Start != "06:00" || grid.Months[0].State != api.Published {
		t.Fatalf("day after discard = %+v, months %+v", d, grid.Months)
	}
	e.call("PUT", "/v1/drafts", m, map[string]any{"days": []any{map[string]any{"employmentId": a, "date": "2026-06-04", "day": map[string]any{"dayType": "work", "shifts": []any{}}}}}).
		expect(t, http.StatusBadRequest, "work_day_without_shifts")
}

func TestCopiesAcceptEmptyLists(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	role, person := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	e.feed(store.TopicRoles, role, &orgv1.Role{Id: role.String(), Name: "empty", Version: 1})
	e.feed(store.TopicIdentities, person, &orgv1.Identities{PersonId: person.String(), Version: 1})
	if n := e.count(`SELECT count(*) FROM roles_copy WHERE permissions = '{}'`); n != 1 {
		t.Fatalf("roles with no permissions = %d", n)
	}
}

func (e env) feedKey(topic, key string, msg proto.Message) {
	e.t.Helper()
	ctx := context.Background()
	payload, err := proto.Marshal(msg)
	if err != nil {
		e.t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, e.pool, func(tx pgx.Tx) error {
		return store.Handlers()[topic](ctx, tx, []events.Received{{Topic: topic, Key: []byte(key), Payload: payload}})
	}); err != nil {
		e.t.Fatal(err)
	}
}

func (e env) personOf(subject string) uuid.UUID {
	e.t.Helper()
	var id uuid.UUID
	if err := e.pool.QueryRow(context.Background(), `SELECT person_id FROM identities_copy WHERE $1 = ANY(subjects)`, subject).Scan(&id); err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e env) holder(employment uuid.UUID) uuid.UUID {
	e.t.Helper()
	var person uuid.UUID
	if err := e.pool.QueryRow(context.Background(), `SELECT person_id FROM employments_copy WHERE id = $1`, employment).Scan(&person); err != nil {
		e.t.Fatal(err)
	}
	return person
}
