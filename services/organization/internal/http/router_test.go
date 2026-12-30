package http

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/modules/redpanda"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"

	"github.com/Biniszer/clockwise/libs/go/infra/events"
	"github.com/Biniszer/clockwise/services/organization/gen/api"
	"github.com/Biniszer/clockwise/services/organization/gen/permissions"
	orgv1 "github.com/Biniszer/clockwise/services/organization/gen/proto/clockwise/organization/v1"
	"github.com/Biniszer/clockwise/services/organization/internal/store"
	"github.com/Biniszer/clockwise/services/organization/migrations"
)

var (
	pgURL   string
	brokers []string
	dbSeq   atomic.Int64
	today   = time.Date(2026, time.October, 31, 12, 0, 0, 0, time.UTC)
	idp     *issuer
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
	rp, err := redpanda.Run(ctx, "redpandadata/redpanda:v26.2.8")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() { _ = rp.Terminate(ctx) }()
	broker, err := rp.KafkaSeedBroker(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	brokers = []string{broker}
	idp = newIssuer()
	defer idp.server.Close()
	if err := template(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return m.Run()
}

func template(ctx context.Context) error {
	admin, err := pgx.Connect(ctx, pgURL)
	if err != nil {
		return err
	}
	defer func() { _ = admin.Close(ctx) }()
	if _, err := admin.Exec(ctx, "CREATE ROLE "+migrations.APIRole+" LOGIN PASSWORD 'test'; CREATE ROLE "+migrations.AccessRole+" LOGIN PASSWORD 'test'"); err != nil {
		return err
	}
	if _, err := admin.Exec(ctx, "CREATE DATABASE migrated"); err != nil {
		return err
	}
	pool, err := pool(ctx, "migrated", "")
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := migrations.Up(ctx, pool); err != nil {
		return err
	}
	_, err = pool.Exec(ctx, `DELETE FROM outbox; DELETE FROM access.outbox;
		INSERT INTO persons (id, first_name, last_name, version) VALUES ('019a3a00-0000-7000-8000-0000000000aa', 'Test', 'Admin', 1);
		INSERT INTO accounts (person_id, email) VALUES ('019a3a00-0000-7000-8000-0000000000aa', 'admin@example.com');
		INSERT INTO identities (subject, person_id) VALUES ('tester', '019a3a00-0000-7000-8000-0000000000aa');
		INSERT INTO employments (id, person_id, start_date, axes, version) VALUES ('019a3a00-0000-7000-8000-0000000000ab', '019a3a00-0000-7000-8000-0000000000aa', '2000-01-01',
			'{"department":[{"from":"2000-01-01","value":"019a3a00-0000-7000-8000-0000000000ac"}],"fte":[{"from":"2000-01-01","value":{"fraction":{"numerator":1,"denominator":1}}}],"fullTimeNorm":[{"from":"2000-01-01","value":{"dailyMinutes":480,"weeklyMinutes":2400}}],"additionalHoursThreshold":[{"from":"2000-01-01","value":null}]}', 1);
		INSERT INTO role_assignments (id, employment_id, person_id, role_id, scope, version) VALUES ('019a3a00-0000-7000-8000-0000000000ad', '019a3a00-0000-7000-8000-0000000000ab', '019a3a00-0000-7000-8000-0000000000aa', '019a3a00-0000-7000-8000-000000000004', '{"kind":"organization"}', 1);`)
	return err
}

func pool(ctx context.Context, name, role string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(pgURL)
	if err != nil {
		return nil, err
	}
	cfg.ConnConfig.Database = name
	if role != "" {
		cfg.ConnConfig.User, cfg.ConnConfig.Password = role, "test"
	}
	if role == migrations.AccessRole {
		cfg.ConnConfig.RuntimeParams["search_path"] = "access,public"
	}
	return pgxpool.NewWithConfig(ctx, cfg)
}

type env struct {
	t       *testing.T
	pool    *pgxpool.Pool
	pools   map[string]*pgxpool.Pool
	url     string
	store   *store.Store
	access  *store.Store
	token   string
	clock   *atomic.Int64
	devices *fakeProvider
}

func newEnv(t *testing.T) env {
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
	pools := map[string]*pgxpool.Pool{}
	for _, role := range []string{"", migrations.APIRole, migrations.AccessRole} {
		p, err := pool(ctx, name, role)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.Close)
		pools[role] = p
	}
	clock := &atomic.Int64{}
	clock.Store(today.UnixNano())
	now := func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	s, access := store.New(pools[migrations.APIRole], permissions.All, now), store.New(pools[migrations.AccessRole], permissions.All, now).WithMail(true, "test")
	devices := &fakeProvider{}
	router := NewRouter(pools[migrations.APIRole], s, idp.authenticator(s))
	accessRouter := NewAccessRouter(pools[migrations.AccessRole], access, idp.authenticator(access), Pairing{Provider: devices, Issuer: testIssuer, Project: testAudience, PublicURL: testPublicURL, InstanceCA: testInstanceCA, Now: now, Logins: idp.logins()})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if AccessPath(r.URL.Path) {
			accessRouter.ServeHTTP(w, r)
			return
		}
		router.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return env{t: t, pool: pools[""], pools: pools, url: srv.URL, store: s, access: access, token: idp.token("tester"), clock: clock, devices: devices}
}

type response struct {
	header  http.Header
	status  int
	etag    string
	body    []byte
	problem api.Problem
}

func (e env) call(method, path string, body any, ifMatch ...string) response {
	e.t.Helper()
	r := e.send(method, path, body, ifMatch...)
	if r.status != http.StatusAccepted {
		return r
	}
	c := into[api.AccessChallenge](e.t, r)
	return e.confirm(c, e.freshLogin(c))
}

func (e env) send(method, path string, body any, ifMatch ...string) response {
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
	if len(ifMatch) > 0 {
		req.Header.Set("If-Match", ifMatch[0])
	}
	if e.token != "" {
		req.Header.Set("Authorization", "Bearer "+e.token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out bytes.Buffer
	if _, err := out.ReadFrom(resp.Body); err != nil {
		e.t.Fatal(err)
	}
	r := response{header: resp.Header, status: resp.StatusCode, etag: resp.Header.Get("ETag"), body: out.Bytes()}
	if resp.StatusCode >= 400 {
		_ = json.Unmarshal(r.body, &r.problem)
	}
	return r
}

func (r response) expect(t *testing.T, status int) response {
	t.Helper()
	if r.status != status {
		t.Fatalf("status %d, want %d: %s", r.status, status, r.body)
	}
	return r
}

func (r response) expectProblem(t *testing.T, status int, code string) {
	t.Helper()
	if r.status != status || r.problem.Code != code {
		t.Fatalf("got %d %q, want %d %q: %s", r.status, r.problem.Code, status, code, r.body)
	}
}

func into[T any](t *testing.T, r response) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(r.body, &v); err != nil {
		t.Fatalf("decode %s: %v", r.body, err)
	}
	return v
}

type published struct {
	key     string
	ceType  string
	payload []byte
}

func (e env) outbox(topic string) []published {
	e.t.Helper()
	rows, err := e.pool.Query(context.Background(), `SELECT key, ce_type, payload FROM (SELECT * FROM public.outbox UNION ALL SELECT * FROM access.outbox) o WHERE topic = $1 ORDER BY id`, topic)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []published
	for rows.Next() {
		var p published
		var key []byte
		if err := rows.Scan(&key, &p.ceType, &p.payload); err != nil {
			e.t.Fatal(err)
		}
		p.key = string(key)
		out = append(out, p)
	}
	return out
}

func last[M proto.Message](t *testing.T, ps []published, m M) M {
	t.Helper()
	if len(ps) == 0 {
		t.Fatal("no event published")
	}
	if err := proto.Unmarshal(ps[len(ps)-1].payload, m); err != nil {
		t.Fatal(err)
	}
	return m
}

func (e env) department(name, start string, parent *uuid.UUID, tz *string) api.Department {
	e.t.Helper()
	return into[api.Department](e.t, e.call("POST", "/v1/departments", map[string]any{
		"name": name, "startDate": start, "parentId": parent, "timeZone": tz,
	}).expect(e.t, http.StatusCreated))
}

func (e env) tree() (company, plant, production api.Department) {
	warsaw := "Europe/Warsaw"
	company = e.department("Firma", "2025-01-01", nil, &warsaw)
	plant = e.department("Zakład", "2025-01-01", &company.Id, nil)
	production = e.department("Produkcja", "2025-01-01", &plant.Id, nil)
	return company, plant, production
}

func (e env) person(last string, number *string) api.Person {
	e.t.Helper()
	return into[api.Person](e.t, e.call("POST", "/v1/persons", map[string]any{
		"firstName": "Anna", "lastName": last, "employeeNumber": number,
	}).expect(e.t, http.StatusCreated))
}

func (e env) employment(person, department uuid.UUID, start string, end *string, fte map[string]any) employmentWritten {
	e.t.Helper()
	return into[employmentWritten](e.t, e.call("POST", "/v1/employments", map[string]any{
		"personId": person, "departmentId": department, "startDate": start, "endDate": end, "fte": fte,
	}).expect(e.t, http.StatusCreated))
}

func full() map[string]any {
	return map[string]any{"fraction": map[string]int{"numerator": 1, "denominator": 1}}
}

func etag(v int64) string { return strconv.Quote(strconv.FormatInt(v, 10)) }

func TestReadinessFollowsDatabase(t *testing.T) {
	ctx := context.Background()
	pg, err := postgres.Run(ctx, "postgres:18.6", postgres.BasicWaitStrategies())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.Terminate(context.Background()) })
	dsn, err := pg.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	p, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	s := store.New(p, permissions.All, time.Now)
	srv := httptest.NewServer(NewRouter(p, s, idp.authenticator(s)))
	defer srv.Close()

	status := func(path string) int {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}

	if got := status("/readyz"); got != http.StatusOK {
		t.Fatalf("readyz with database up = %d", got)
	}
	if err := pg.Stop(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if got := status("/readyz"); got != http.StatusServiceUnavailable {
		t.Fatalf("readyz with database down = %d", got)
	}
	if got := status("/livez"); got != http.StatusOK {
		t.Fatalf("livez with database down = %d", got)
	}
	if got := status("/v1/x"); got != http.StatusNotFound {
		t.Fatalf("unknown API path = %d", got)
	}
}

func TestO01CreatedPersonIsPublished(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	number := "K-1"
	r := e.call("POST", "/v1/persons", map[string]any{"firstName": "Anna", "lastName": "Nowak", "employeeNumber": number}).
		expect(t, http.StatusCreated)
	if r.etag != `"1"` {
		t.Fatalf("ETag = %s", r.etag)
	}
	p := into[api.Person](t, r)
	got := last(t, e.outbox(store.TopicPersons), &orgv1.Person{})
	if got.GetId() != p.Id.String() || got.GetVersion() != 1 || got.GetEmployeeNumber() != number || got.GetLastName() != "Nowak" {
		t.Fatalf("event = %v", got)
	}
	if ps := e.outbox(store.TopicPersons); ps[0].key != p.Id.String() || ps[0].ceType != "clockwise.organization.person.v1" {
		t.Fatalf("published = %+v", ps[0])
	}
	e.call("POST", "/v1/persons", map[string]any{"firstName": "Jan", "lastName": "Kowal", "employeeNumber": number}).
		expectProblem(t, http.StatusConflict, "employee_number_taken")
	if n := len(e.outbox(store.TopicPersons)); n != 1 {
		t.Fatalf("%d person events", n)
	}
}

func TestO01EventReachesTheTopic(t *testing.T) {
	e := newEnv(t)
	client, err := kgo.NewClient(kgo.SeedBrokers(brokers...), kgo.ConsumeTopics(store.TopicPersons),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	if err := store.EnsureTopics(store.Topics)(context.Background(), client); err != nil {
		t.Fatal(err)
	}
	go func() { _ = (&events.Relay{Pool: e.pool, Client: client}).Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	p := e.person("Topik", nil)
	wait, stop := context.WithTimeout(context.Background(), 30*time.Second)
	defer stop()
	for {
		fetches := client.PollFetches(wait)
		if wait.Err() != nil {
			t.Fatal("person event not on the topic")
		}
		for _, r := range fetches.Records() {
			var got orgv1.Person
			if string(r.Key) == p.Id.String() && proto.Unmarshal(r.Value, &got) == nil && got.GetVersion() == 1 {
				return
			}
		}
	}
}

func TestO02IfMatchGuardsUpdates(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.person("Nowak", nil)
	path := "/v1/persons/" + p.Id.String()
	body := map[string]any{"firstName": "Anna", "lastName": "Nowak-Kowalska"}
	e.call("PUT", path, body).expectProblem(t, http.StatusPreconditionRequired, "precondition_required")
	r := e.call("PUT", path, body, `"1"`).expect(t, http.StatusOK)
	if r.etag != `"2"` {
		t.Fatalf("ETag = %s", r.etag)
	}
	e.call("PUT", path, body, `"1"`).expectProblem(t, http.StatusPreconditionFailed, "version_conflict")
	if got := last(t, e.outbox(store.TopicPersons), &orgv1.Person{}); got.GetVersion() != 2 || got.GetLastName() != "Nowak-Kowalska" {
		t.Fatalf("event = %v", got)
	}
}

func TestO03RejectedWriteLeavesNoEvent(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, _, production := e.tree()
	p := e.person("Nowak", nil)
	before := len(e.outbox(store.TopicEmployments))
	e.call("POST", "/v1/employments", map[string]any{
		"personId": p.Id, "departmentId": production.Id, "startDate": "2024-01-01", "fte": full(),
	}).expectProblem(t, http.StatusUnprocessableEntity, "department_not_started")
	if n := len(e.outbox(store.TopicEmployments)); n != before {
		t.Fatalf("outbox grew to %d", n)
	}
}

func TestO04DepartmentMoveFromDate(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	company, _, production := e.tree()
	warehouse := e.department("Magazyn", "2025-01-01", &company.Id, nil)
	p := e.person("Nowak", nil)
	emp := e.employment(p.Id, production.Id, "2026-01-01", nil, full())
	path := "/v1/employments/" + emp.Id.String() + "/department"

	moved := into[employmentWritten](t, e.call("PUT", path, map[string]any{"from": "2026-02-15", "departmentId": warehouse.Id}, etag(emp.Version)).
		expect(t, http.StatusOK))
	if len(moved.Department) != 2 || moved.Department[1].DepartmentId != warehouse.Id || moved.Department[1].From.String() != "2026-02-15" {
		t.Fatalf("department axis = %+v", moved.Department)
	}
	back := into[employmentWritten](t, e.call("PUT", path, map[string]any{"from": "2026-02-01", "departmentId": production.Id}, etag(moved.Version)).
		expect(t, http.StatusOK))
	if len(back.Department) != 1 || back.Department[0].DepartmentId != production.Id {
		t.Fatalf("department axis = %+v", back.Department)
	}
	got := last(t, e.outbox(store.TopicEmployments), &orgv1.Employment{})
	if len(got.GetDepartment()) != 1 || got.GetVersion() != 3 {
		t.Fatalf("event = %v", got)
	}
}

func TestO05DatesOutsideLifetime(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	company, _, production := e.tree()
	late := e.department("Nowy", "2026-03-01", &company.Id, nil)
	p := e.person("Nowak", nil)
	emp := e.employment(p.Id, production.Id, "2026-01-01", nil, full())
	path := "/v1/employments/" + emp.Id.String() + "/department"
	e.call("PUT", path, map[string]any{"from": "2025-12-31", "departmentId": production.Id}, etag(1)).
		expectProblem(t, http.StatusUnprocessableEntity, "date_outside_lifetime")
	e.call("PUT", path, map[string]any{"from": "2026-02-01", "departmentId": late.Id}, etag(1)).
		expectProblem(t, http.StatusUnprocessableEntity, "department_not_started")
}

func TestO06FteSumWarning(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, _, production := e.tree()
	p := e.person("Nowak", nil)
	threeQuarters := map[string]any{"fraction": map[string]int{"numerator": 3, "denominator": 4}}
	half := map[string]any{"fraction": map[string]int{"numerator": 1, "denominator": 2}}
	first := e.employment(p.Id, production.Id, "2026-01-01", nil, threeQuarters)
	if len(first.Warnings) != 0 {
		t.Fatalf("warnings = %+v", first.Warnings)
	}
	second := e.employment(p.Id, production.Id, "2026-04-01", nil, half)
	if len(second.Warnings) != 1 || second.Warnings[0].Code != api.FteSumExceedsOne || second.Warnings[0].Date.String() != "2026-04-01" {
		t.Fatalf("warnings = %+v", second.Warnings)
	}

	other := e.person("Kowal", nil)
	end := "2026-03-31"
	e.employment(other.Id, production.Id, "2026-01-01", &end, threeQuarters)
	if w := e.employment(other.Id, production.Id, "2026-04-01", nil, half).Warnings; len(w) != 0 {
		t.Fatalf("warnings without overlap = %+v", w)
	}
}

func TestO07WeeklyMinutesBecomeFractionsInTheEvent(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, _, production := e.tree()
	p := e.person("Nowak", nil)
	emp := e.employment(p.Id, production.Id, "2026-01-01", nil, map[string]any{"weeklyMinutes": 1800})
	changed := into[employmentWritten](t, e.call("PUT", "/v1/employments/"+emp.Id.String()+"/full-time-norm",
		map[string]any{"from": "2026-06-01", "dailyMinutes": 420, "weeklyMinutes": 2100}, etag(1)).expect(t, http.StatusOK))
	if len(changed.Fte) != 1 || changed.Fte[0].Fte.WeeklyMinutes == nil || *changed.Fte[0].Fte.WeeklyMinutes != 1800 {
		t.Fatalf("fte in API = %+v", changed.Fte)
	}
	got := last(t, e.outbox(store.TopicEmployments), &orgv1.Employment{}).GetFte()
	type frac struct{ n, d int32 }
	var fractions []frac
	for _, f := range got {
		fractions = append(fractions, frac{f.GetFte().GetNumerator(), f.GetFte().GetDenominator()})
	}
	if !slices.Equal(fractions, []frac{{3, 4}, {6, 7}}) || got[1].GetFrom().GetMonth() != 6 {
		t.Fatalf("fte in event = %v", got)
	}
}

func TestO08DepartmentChangeAsksToReviewRoleAssignments(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	company, _, production := e.tree()
	warehouse := e.department("Magazyn", "2025-01-01", &company.Id, nil)
	p := e.person("Nowak", nil)
	emp := e.employment(p.Id, production.Id, "2026-01-01", nil, full())
	ra := into[api.RoleAssignment](t, e.call("POST", "/v1/role-assignments", map[string]any{
		"employmentId": emp.Id, "roleId": "019a3a00-0000-7000-8000-000000000002",
	}).expect(t, http.StatusCreated))
	moved := into[employmentWritten](t, e.call("PUT", "/v1/employments/"+emp.Id.String()+"/department",
		map[string]any{"from": "2026-11-01", "departmentId": warehouse.Id}, etag(1)).expect(t, http.StatusOK))
	if len(moved.Warnings) != 1 || moved.Warnings[0].Code != api.RoleAssignmentsToReview ||
		moved.Warnings[0].RoleAssignmentIds == nil || !slices.Equal(*moved.Warnings[0].RoleAssignmentIds, []uuid.UUID{ra.Id}) {
		t.Fatalf("warnings = %+v", moved.Warnings)
	}
	after := into[api.RoleAssignment](t, e.call("GET", "/v1/role-assignments/"+ra.Id.String(), nil).expect(t, http.StatusOK))
	if (*after.Scope.Departments)[0].DepartmentId != production.Id {
		t.Fatalf("scope changed: %+v", after.Scope)
	}
}

func TestO09TreeRulesAreEnforced(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	company, _, production := e.tree()
	e.call("PUT", "/v1/departments/"+company.Id.String()+"/parent", map[string]any{"from": "2026-01-01", "parentId": production.Id}, etag(1)).
		expectProblem(t, http.StatusUnprocessableEntity, "department_cycle")
	e.call("POST", "/v1/departments", map[string]any{"name": "Druga", "startDate": "2025-01-01", "timeZone": "Europe/Warsaw"}).
		expectProblem(t, http.StatusUnprocessableEntity, "multiple_roots")
	e.call("PUT", "/v1/departments/"+company.Id.String()+"/time-zone", map[string]any{"from": "2026-01-01", "timeZone": nil}, etag(1)).
		expectProblem(t, http.StatusUnprocessableEntity, "root_time_zone_missing")
	e.call("PUT", "/v1/departments/"+company.Id.String()+"/time-zone", map[string]any{"from": "2026-01-01", "timeZone": "Mars/Olympus"}, etag(1)).
		expectProblem(t, http.StatusBadRequest, "validation")
}

func TestO10ReorganisationWithDate(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	company, plant, production := e.tree()
	moved := into[api.Department](t, e.call("PUT", "/v1/departments/"+production.Id.String()+"/parent",
		map[string]any{"from": "2026-07-01", "parentId": company.Id}, etag(1)).expect(t, http.StatusOK))
	if len(moved.Parent) != 2 || *moved.Parent[0].ParentId != plant.Id || *moved.Parent[1].ParentId != company.Id {
		t.Fatalf("parent axis = %+v", moved.Parent)
	}
	got := last(t, e.outbox(store.TopicDepartments), &orgv1.Department{})
	if len(got.GetParent()) != 2 || got.GetParent()[1].GetParentId() != company.Id.String() {
		t.Fatalf("event = %v", got)
	}
	e.call("PUT", "/v1/departments/"+plant.Id.String()+"/parent", map[string]any{"from": "2026-08-01", "parentId": production.Id}, etag(1)).
		expect(t, http.StatusOK)
	e.call("PUT", "/v1/departments/"+company.Id.String()+"/parent", map[string]any{"from": "2026-09-01", "parentId": plant.Id}, etag(1)).
		expectProblem(t, http.StatusUnprocessableEntity, "department_cycle")
}

func TestO11RolesAndTombstones(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.call("POST", "/v1/roles", map[string]any{"name": "Zła", "permissions": []string{"foo.bar"}}).
		expectProblem(t, http.StatusUnprocessableEntity, "unknown_permission")
	role := into[api.Role](t, e.call("POST", "/v1/roles", map[string]any{"name": "Brygadzista", "permissions": []string{"report.run"}}).
		expect(t, http.StatusCreated))
	_, _, production := e.tree()
	p := e.person("Nowak", nil)
	emp := e.employment(p.Id, production.Id, "2026-01-01", nil, full())
	ra := into[api.RoleAssignment](t, e.call("POST", "/v1/role-assignments", map[string]any{
		"employmentId": emp.Id, "roleId": role.Id, "scope": map[string]any{"kind": "self"},
	}).expect(t, http.StatusCreated))
	e.call("DELETE", "/v1/roles/"+role.Id.String(), nil, etag(1)).expectProblem(t, http.StatusConflict, "role_in_use")
	e.call("DELETE", "/v1/role-assignments/"+ra.Id.String(), nil, etag(1)).expect(t, http.StatusNoContent)
	e.call("DELETE", "/v1/roles/"+role.Id.String(), nil, etag(1)).expect(t, http.StatusNoContent)
	for topic, key := range map[string]string{store.TopicRoles: role.Id.String(), store.TopicRoleAssignments: ra.Id.String()} {
		ps := e.outbox(topic)
		if l := ps[len(ps)-1]; l.key != key || l.payload != nil {
			t.Fatalf("%s tombstone = %+v", topic, l)
		}
	}
}

func TestO12DefaultScopeIsTheEmploymentDepartmentWithSubtree(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, _, production := e.tree()
	p := e.person("Nowak", nil)
	emp := e.employment(p.Id, production.Id, "2026-01-01", nil, full())
	ra := into[api.RoleAssignment](t, e.call("POST", "/v1/role-assignments", map[string]any{
		"employmentId": emp.Id, "roleId": "019a3a00-0000-7000-8000-000000000002",
	}).expect(t, http.StatusCreated))
	if ra.Scope.Kind != api.ScopeKindDepartments || ra.Scope.Departments == nil ||
		!slices.Equal(*ra.Scope.Departments, []api.DepartmentScope{{DepartmentId: production.Id, IncludeSubtree: true}}) {
		t.Fatalf("scope = %+v", ra.Scope)
	}
	got := last(t, e.outbox(store.TopicRoleAssignments), &orgv1.RoleAssignment{})
	if entries := got.GetScope().GetDepartments().GetEntries(); len(entries) != 1 || !entries[0].GetIncludeSubtree() {
		t.Fatalf("event = %v", got)
	}
}

func TestO13HolidaysAreComputedOnceAndEditable(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	h := into[api.Holidays](t, e.call("GET", "/v1/holidays/2026", nil).expect(t, http.StatusOK))
	var dates []string
	for _, d := range h.Days {
		dates = append(dates, d.Date.String())
	}
	if len(dates) != 14 {
		t.Fatalf("2026 = %v", dates)
	}
	for _, want := range []string{"2026-04-05", "2026-04-06", "2026-05-24", "2026-06-04", "2026-12-24"} {
		if !slices.Contains(dates, want) {
			t.Errorf("missing %s", want)
		}
	}
	if old := into[api.Holidays](t, e.call("GET", "/v1/holidays/2024", nil).expect(t, http.StatusOK)); len(old.Days) != 13 {
		t.Fatalf("2024 has %d days", len(old.Days))
	}
	e.call("GET", "/v1/holidays/2026", nil).expect(t, http.StatusOK)
	if n := len(e.outbox(store.TopicHolidays)); n != 2 {
		t.Fatalf("%d holiday events", n)
	}
	edited := into[api.Holidays](t, e.call("PUT", "/v1/holidays/2026", map[string]any{
		"days": []map[string]string{{"date": "2026-01-01", "name": "Nowy Rok"}},
	}, etag(1)).expect(t, http.StatusOK))
	if edited.Version != 2 || len(edited.Days) != 1 {
		t.Fatalf("edited = %+v", edited)
	}
	e.call("PUT", "/v1/holidays/2026", map[string]any{"days": []map[string]string{{"date": "2027-01-01", "name": "X"}}}, etag(2)).
		expectProblem(t, http.StatusBadRequest, "validation")
	e.call("GET", "/v1/holidays/2201", nil).expectProblem(t, http.StatusBadRequest, "validation")
}

func TestO14PersonsArePagedWithACursor(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for range 5 {
		e.person("Kowalski", nil)
	}
	e.person("Nowak", nil)
	number := "100_%"
	e.person("Zieliński", &number)
	var seen []uuid.UUID
	cursor := ""
	for pages := 0; ; pages++ {
		path := "/v1/persons?q=kow&limit=2"
		if cursor != "" {
			path += "&cursor=" + cursor
		}
		page := into[api.PersonPage](t, e.call("GET", path, nil).expect(t, http.StatusOK))
		for _, p := range page.Items {
			seen = append(seen, p.Id)
		}
		if page.NextCursor == nil {
			if pages != 2 || len(page.Items) != 1 {
				t.Fatalf("last page %d with %d items", pages, len(page.Items))
			}
			break
		}
		cursor = *page.NextCursor
	}
	slices.SortFunc(seen, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
	if len(slices.Compact(seen)) != 5 {
		t.Fatalf("seen %d distinct persons", len(seen))
	}
	byNumber := into[api.PersonPage](t, e.call("GET", "/v1/persons?q=100_%25", nil).expect(t, http.StatusOK))
	if len(byNumber.Items) != 1 || byNumber.Items[0].LastName != "Zieliński" {
		t.Fatalf("by number = %+v", byNumber.Items)
	}
	e.call("GET", "/v1/persons?limit=501", nil).expectProblem(t, http.StatusBadRequest, "validation")
}

func TestStarterRolesMatchTheCatalog(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	roles := into[api.RolePage](t, e.call("GET", "/v1/roles", nil).expect(t, http.StatusOK))
	if len(roles.Items) != len(migrations.StarterRoles) {
		t.Fatalf("roles = %+v", roles.Items)
	}
	admin := into[api.Role](t, e.call("GET", "/v1/roles/019a3a00-0000-7000-8000-000000000004", nil).expect(t, http.StatusOK))
	catalog := slices.Sorted(slices.Values(permissions.All))
	if !slices.Equal(admin.Permissions, catalog) {
		t.Fatalf("administrator = %v, catalog = %v", admin.Permissions, catalog)
	}
}

func TestPersonsByIDsSkipThoseOutOfScope(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a, b := e.person("Kowalski", nil), e.person("Nowak", nil)
	missing := uuid.New()
	page := into[api.PersonPage](t, e.call("GET", "/v1/persons?id="+a.Id.String()+"&id="+b.Id.String()+"&id="+missing.String(), nil).
		expect(t, http.StatusOK))
	if len(page.Items) != 2 || page.NextCursor != nil {
		t.Fatalf("page = %+v", page)
	}
	e.call("GET", "/v1/persons?id="+a.Id.String()+"&q=kow", nil).expectProblem(t, http.StatusBadRequest, "validation")
}

func TestO24UpcomingHolidaysAreGeneratedAhead(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.tree()
	e.advance(45 * 24 * time.Hour)
	for range 2 {
		if err := e.store.EnsureUpcomingHolidays(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	var keys []string
	for _, p := range e.outbox(store.TopicHolidays) {
		keys = append(keys, p.key)
	}
	if slices.Sort(keys); !slices.Equal(keys, []string{"2026", "2027"}) {
		t.Fatalf("holiday events = %v", keys)
	}
	next := last(t, e.outbox(store.TopicHolidays), &orgv1.Holidays{})
	if next.Year != 2027 || len(next.Days) == 0 {
		t.Fatalf("last event = %+v", next)
	}
	for _, d := range next.Days {
		if d.Source != orgv1.HolidaySource_HOLIDAY_SOURCE_GENERATED {
			t.Fatalf("day %s has source %v", d.Name, d.Source)
		}
	}
}

func TestO25PastHolidaysNeedEditPast(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, _, production := e.tree()
	client := func(last string, permissions ...string) env {
		role := into[api.Role](t, e.call("POST", "/v1/roles", map[string]any{"name": last, "permissions": permissions}).
			expect(t, http.StatusCreated))
		p := e.person(last, nil)
		e.grant(e.employment(p.Id, production.Id, "2026-01-01", nil, full()).Id, role.Id.String(), map[string]any{"kind": "organization"})
		return e.login(p.Id)
	}
	ola := client("Ola", "holidays.configure")
	ewa := client("Ewa", "holidays.configure", "holiday.edit_past")
	h := into[api.Holidays](t, e.call("GET", "/v1/holidays/2026", nil).expect(t, http.StatusOK))
	days := make([]map[string]string, 0, len(h.Days)+2)
	for _, d := range h.Days {
		if *d.Source != api.Generated {
			t.Fatalf("%s source = %s", d.Date, *d.Source)
		}
		days = append(days, map[string]string{"date": d.Date.String(), "name": d.Name})
	}
	put := func(c env, version int64, days []map[string]string) response {
		return c.call("PUT", "/v1/holidays/2026", map[string]any{"days": days}, etag(version))
	}
	sources := func(h api.Holidays) map[string]api.HolidaySource {
		out := map[string]api.HolidaySource{}
		for _, d := range h.Days {
			out[d.Date.String()] = *d.Source
		}
		return out
	}

	future := append(slices.Clone(days), map[string]string{"date": "2026-11-12", "name": "Dzień wolny"})
	got := sources(into[api.Holidays](t, put(ola, 1, future).expect(t, http.StatusOK)))
	for date, s := range got {
		if want := map[bool]api.HolidaySource{true: api.Manual, false: api.Generated}[date == "2026-11-12"]; s != want {
			t.Errorf("%s source = %s, want %s", date, s, want)
		}
	}
	event := last(t, e.outbox(store.TopicHolidays), &orgv1.Holidays{})
	if i := slices.IndexFunc(event.Days, func(d *orgv1.Holiday) bool { return d.Name == "Dzień wolny" }); i < 0 ||
		event.Days[i].Source != orgv1.HolidaySource_HOLIDAY_SOURCE_MANUAL {
		t.Fatalf("event days = %+v", event.Days)
	}

	past := append(slices.Clone(future), map[string]string{"date": "2026-10-30", "name": "Wolne wstecz"})
	put(ola, 2, past).expectProblem(t, http.StatusForbidden, "edit_past_forbidden")
	renamed := slices.Clone(future)
	for i, d := range renamed {
		if d["date"] == "2026-08-15" {
			renamed[i] = map[string]string{"date": d["date"], "name": "Inna nazwa"}
		}
	}
	put(ola, 2, renamed).expectProblem(t, http.StatusForbidden, "edit_past_forbidden")
	if s := sources(into[api.Holidays](t, put(ewa, 2, past).expect(t, http.StatusOK)))["2026-10-30"]; s != api.Manual {
		t.Fatalf("2026-10-30 source = %s", s)
	}
}
