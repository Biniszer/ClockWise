package http

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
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

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Biniszer/clockwise/libs/go/infra/auth"
	"github.com/Biniszer/clockwise/libs/go/infra/events"
	"github.com/Biniszer/clockwise/libs/go/infra/health"
	"github.com/Biniszer/clockwise/libs/go/infra/partitions"
	"github.com/Biniszer/clockwise/services/attendance/gen/api"
	attv1 "github.com/Biniszer/clockwise/services/attendance/gen/proto/clockwise/attendance/v1"
	orgv1 "github.com/Biniszer/clockwise/services/attendance/gen/proto/clockwise/organization/v1"
	"github.com/Biniszer/clockwise/services/attendance/internal/store"
	"github.com/Biniszer/clockwise/services/attendance/migrations"
)

const (
	testIssuer   = "http://idp.test"
	testAudience = "clockwise"
)

var (
	pgURL     string
	dbSeq     atomic.Int64
	signing   *rsa.PrivateKey
	jwks      *httptest.Server
	today     = time.Date(2026, time.November, 2, 12, 0, 0, 0, time.UTC)
	badgeSeed = ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, ed25519.SeedSize))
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
	url   string
	clock *atomic.Int64
	key   uuid.UUID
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
	s := store.New(p, now, store.DefaultDrift, store.DefaultMultiDevice)
	if checks == nil {
		checks = map[string]health.Check{}
	}
	keys := &auth.KeySet{URL: jwks.URL}
	srv := httptest.NewServer(NewRouter(s, checks,
		auth.New(testIssuer, testAudience, keys, DeviceSubject), auth.New(testIssuer, testAudience, keys, s.PersonBySubject), now))
	t.Cleanup(srv.Close)
	e := env{t: t, pool: p, url: srv.URL, clock: clock, key: uuid.Must(uuid.NewV7())}
	e.feed(store.TopicBadgeKeys, e.key, &orgv1.BadgeKey{
		Id: e.key.String(), PublicKey: badgeSeed.Public().(ed25519.PublicKey), Status: orgv1.BadgeKeyStatus_BADGE_KEY_STATUS_ACTIVE, Version: 1,
	})
	return e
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
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := store.Handlers()[topic](ctx, tx, []events.Received{{Topic: topic, Key: []byte(key.String()), Payload: payload}}); err != nil {
		e.t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		e.t.Fatal(err)
	}
}

func (e env) device(status orgv1.DeviceStatus, retiringFrom *time.Time) uuid.UUID {
	e.t.Helper()
	id := uuid.Must(uuid.NewV7())
	d := &orgv1.Device{Id: id.String(), Name: "Kiosk", Status: status, Version: 1}
	if retiringFrom != nil {
		d.RetiringFrom = timestamppb.New(*retiringFrom)
	}
	e.feed(store.TopicDevices, id, d)
	return id
}

func (e env) badge(person uuid.UUID, version int64, revokedFrom *time.Time) uuid.UUID {
	e.t.Helper()
	id := uuid.Must(uuid.NewV7())
	e.reissue(id, person, version, revokedFrom)
	return id
}

func (e env) reissue(id, person uuid.UUID, version int64, revokedFrom *time.Time) {
	e.t.Helper()
	b := &orgv1.Badge{Id: id.String(), PersonId: person.String(), Carrier: orgv1.BadgeCarrier_BADGE_CARRIER_PLASTIC,
		KeyId: e.key.String(), IssuedAt: timestamppb.New(today.Add(-30 * 24 * time.Hour)), Version: version}
	if revokedFrom != nil {
		b.RevokedFrom = timestamppb.New(*revokedFrom)
	}
	e.feed(store.TopicBadges, id, b)
}

func qr(person, badge, key uuid.UUID, signer ed25519.PrivateKey) string {
	payload := append(append(append([]byte{1}, person[:]...), badge[:]...), key[:]...)
	return base64.RawURLEncoding.EncodeToString(append(payload, ed25519.Sign(signer, payload)...))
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
		t.Fatalf("decode %s: %v", r.body, err)
	}
	return v
}

type scan struct {
	id     uuid.UUID
	qr     string
	kind   string
	at     time.Time
	device *time.Time
	unsure bool
}

func (e env) submit(device uuid.UUID, scans ...scan) []api.KioskEventResult {
	e.t.Helper()
	events := make([]map[string]any, 0, len(scans))
	for _, s := range scans {
		events = append(events, map[string]any{"id": s.id, "qr": s.qr, "kind": s.kind, "at": s.at, "deviceTime": s.device, "uncertainTime": s.unsure})
	}
	return into[api.KioskBatchResult](e.t, e.call("POST", "/v1/kiosk/attendance-events", token(device.String()),
		map[string]any{"events": events}).expect(e.t, http.StatusOK)).Results
}

func (e env) scan(person, badge uuid.UUID, at time.Time) scan {
	return scan{id: uuid.Must(uuid.NewV7()), qr: qr(person, badge, e.key, badgeSeed), kind: "in", at: at}
}

func (e env) flags(id uuid.UUID) ([]string, int64) {
	e.t.Helper()
	var flags []string
	var version int64
	if err := e.pool.QueryRow(context.Background(), `SELECT flags, version FROM attendance_events WHERE id = $1`, id).Scan(&flags, &version); err != nil {
		e.t.Fatal(err)
	}
	return flags, version
}

func (e env) published(key uuid.UUID) []*attv1.AttendanceEvent {
	e.t.Helper()
	rows, err := e.pool.Query(context.Background(), `SELECT payload FROM outbox WHERE topic = $1 AND key = $2 ORDER BY id`, store.TopicEvents, []byte(key.String()))
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []*attv1.AttendanceEvent
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			e.t.Fatal(err)
		}
		if payload == nil {
			out = append(out, nil)
			continue
		}
		m := &attv1.AttendanceEvent{}
		if err := proto.Unmarshal(payload, m); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, m)
	}
	return out
}

func at(hour, minute int) time.Time {
	return time.Date(2026, time.November, 2, hour, minute, 0, 0, time.UTC)
}

func statuses(results []api.KioskEventResult) []string {
	var out []string
	for _, r := range results {
		s := string(r.Status)
		if r.Reason != nil {
			s += ":" + string(*r.Reason)
		}
		out = append(out, s)
	}
	return out
}

func TestT16RetiringDeviceAcceptsOnlyEventsFromBeforeRetirement(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	from := at(15, 0)
	kiosk := e.device(orgv1.DeviceStatus_DEVICE_STATUS_RETIRING, &from)
	person := uuid.Must(uuid.NewV7())
	badge := e.badge(person, 1, nil)
	got := statuses(e.submit(kiosk, e.scan(person, badge, at(14, 50)), e.scan(person, badge, at(15, 10))))
	if !slices.Equal(got, []string{"accepted", "rejected:device_retired"}) {
		t.Fatalf("results = %v", got)
	}
}

func TestT17RevokedBadgeIsAcceptedWithAFlag(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	kiosk := e.device(orgv1.DeviceStatus_DEVICE_STATUS_ACTIVE, nil)
	person := uuid.Must(uuid.NewV7())
	revoked := at(6, 0)
	p1, p2 := e.badge(person, 2, &revoked), e.badge(person, 1, nil)
	first, second := e.scan(person, p1, at(8, 0)), e.scan(person, p2, at(8, 1))
	got := statuses(e.submit(kiosk, first, second))
	if !slices.Equal(got, []string{"accepted", "accepted"}) {
		t.Fatalf("results = %v", got)
	}
	if f, _ := e.flags(first.id); !slices.Equal(f, []string{"badge_revoked"}) {
		t.Fatalf("P1 flags = %v", f)
	}
	if f, _ := e.flags(second.id); len(f) != 0 {
		t.Fatalf("P2 flags = %v", f)
	}
	ev := e.published(first.id)[0]
	if ev.PersonId != person.String() || ev.Source != attv1.AttendanceSource_ATTENDANCE_SOURCE_KIOSK || ev.GetDeviceId() != kiosk.String() ||
		ev.Kind != attv1.AttendanceEventKind_ATTENDANCE_EVENT_KIND_IN || !ev.At.AsTime().Equal(at(8, 0)) ||
		!slices.Equal(ev.Flags, []attv1.AttendanceFlag{attv1.AttendanceFlag_ATTENDANCE_FLAG_BADGE_REVOKED}) {
		t.Fatalf("event = %v", ev)
	}
}

func TestAT01ResubmittedBatchCreatesNoDuplicates(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	kiosk := e.device(orgv1.DeviceStatus_DEVICE_STATUS_ACTIVE, nil)
	person := uuid.Must(uuid.NewV7())
	badge := e.badge(person, 1, nil)
	scans := []scan{e.scan(person, badge, at(8, 0)), e.scan(person, badge, at(16, 0))}
	e.submit(kiosk, scans...)
	if got := statuses(e.submit(kiosk, scans...)); !slices.Equal(got, []string{"duplicate", "duplicate"}) {
		t.Fatalf("second submit = %v", got)
	}
	for _, s := range scans {
		if n := len(e.published(s.id)); n != 1 {
			t.Fatalf("%d events for %s", n, s.id)
		}
	}
}

func TestAT02FlagsAtIntake(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	kiosk := e.device(orgv1.DeviceStatus_DEVICE_STATUS_ACTIVE, nil)
	person := uuid.Must(uuid.NewV7())
	badge := e.badge(person, 1, nil)
	drifted := e.scan(person, badge, at(8, 0))
	clock := at(7, 57)
	drifted.device = &clock
	unsure := e.scan(person, badge, at(9, 0))
	unsure.unsure = true
	stranger := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{9}, ed25519.SeedSize))
	forged := scan{id: uuid.Must(uuid.NewV7()), qr: qr(person, badge, e.key, stranger), kind: "out", at: at(10, 0)}
	unknownKey := scan{id: uuid.Must(uuid.NewV7()), qr: qr(person, badge, uuid.Must(uuid.NewV7()), badgeSeed), kind: "out", at: at(11, 0)}
	broken := scan{id: uuid.Must(uuid.NewV7()), qr: "not-a-badge", kind: "out", at: at(12, 0)}
	got := statuses(e.submit(kiosk, drifted, unsure, forged, unknownKey, broken))
	if !slices.Equal(got, []string{"accepted", "accepted", "accepted", "accepted", "rejected:invalid_badge"}) {
		t.Fatalf("results = %v", got)
	}
	for s, want := range map[uuid.UUID][]string{
		drifted.id: {"drift"}, unsure.id: {"uncertain_time"}, forged.id: {"unknown_badge"}, unknownKey.id: {"unknown_badge"},
	} {
		if f, _ := e.flags(s); !slices.Equal(f, want) {
			t.Errorf("%s flags = %v, want %v", s, f, want)
		}
	}
}

func TestAT03RevocationArrivingLaterFlagsLaterEvents(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	kiosk := e.device(orgv1.DeviceStatus_DEVICE_STATUS_ACTIVE, nil)
	person := uuid.Must(uuid.NewV7())
	badge := e.badge(person, 1, nil)
	morning, afternoon := e.scan(person, badge, at(8, 0)), e.scan(person, badge, at(16, 0))
	e.submit(kiosk, morning, afternoon)
	noon := at(12, 0)
	e.reissue(badge, person, 2, &noon)

	if f, v := e.flags(afternoon.id); !slices.Equal(f, []string{"badge_revoked"}) || v != 2 {
		t.Fatalf("afternoon flags %v version %d", f, v)
	}
	if f, v := e.flags(morning.id); len(f) != 0 || v != 1 {
		t.Fatalf("morning flags %v version %d", f, v)
	}
	if evs := e.published(afternoon.id); len(evs) != 2 || evs[1].Version != 2 {
		t.Fatalf("afternoon events = %v", evs)
	}
	e.reissue(badge, person, 3, &noon)
	if evs := e.published(afternoon.id); len(evs) != 2 {
		t.Fatalf("flag republished again: %d events", len(evs))
	}
}

func TestAT04MultiDeviceFlagsBothKioskEvents(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	a, b := e.device(orgv1.DeviceStatus_DEVICE_STATUS_ACTIVE, nil), e.device(orgv1.DeviceStatus_DEVICE_STATUS_ACTIVE, nil)
	person := uuid.Must(uuid.NewV7())
	badge := e.badge(person, 1, nil)
	e.call("POST", "/v1/me/attendance-events", "", nil).expect(t, http.StatusUnauthorized)
	e.feed(store.TopicIdentities, person, &orgv1.Identities{PersonId: person.String(), Subjects: []string{"anna"}, Version: 1})
	e.clock.Store(at(8, 3).UnixNano())
	web := into[api.AttendanceEvent](t, e.call("POST", "/v1/me/attendance-events", token("anna"),
		map[string]any{"kind": "in", "source": "web", "remote": false}).expect(t, http.StatusCreated))

	first := e.scan(person, badge, at(8, 0))
	e.submit(a, first)
	second, later := e.scan(person, badge, at(8, 5)), e.scan(person, badge, at(8, 20))
	e.submit(b, second, later)
	for id, want := range map[uuid.UUID][]string{first.id: {"multi_device"}, second.id: {"multi_device"}, later.id: {}, web.Id: {}} {
		if f, _ := e.flags(id); !slices.Equal(f, want) {
			t.Errorf("%s flags = %v, want %v", id, f, want)
		}
	}
	if evs := e.published(first.id); len(evs) != 2 || evs[1].Version != 2 {
		t.Fatalf("first kiosk events = %v", evs)
	}
}

func TestAT05OnlyKnownUnblockedKiosks(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	blocked := e.device(orgv1.DeviceStatus_DEVICE_STATUS_BLOCKED, nil)
	active := e.device(orgv1.DeviceStatus_DEVICE_STATUS_ACTIVE, nil)
	person := uuid.Must(uuid.NewV7())
	e.feed(store.TopicIdentities, person, &orgv1.Identities{PersonId: person.String(), Subjects: []string{"anna"}, Version: 1})
	e.call("GET", "/v1/kiosk/anchor", token(blocked.String()), nil).expect(t, http.StatusForbidden, "device_blocked")
	e.call("GET", "/v1/kiosk/anchor", token(uuid.Must(uuid.NewV7()).String()), nil).expect(t, http.StatusForbidden, "unknown_device")
	e.call("GET", "/v1/kiosk/anchor", token("anna"), nil).expect(t, http.StatusForbidden)
	e.call("POST", "/v1/me/attendance-events", token(active.String()), map[string]any{"kind": "in", "source": "web", "remote": false}).
		expect(t, http.StatusForbidden, "unknown_identity")
	anchor := into[api.Anchor](t, e.call("GET", "/v1/kiosk/anchor", token(active.String()), nil).expect(t, http.StatusOK))
	if !anchor.ServerTime.Equal(today) {
		t.Fatalf("anchor = %v", anchor.ServerTime)
	}
}

func TestAT06OwnEventUsesServerTimeAndTheTokenPerson(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	person := uuid.Must(uuid.NewV7())
	e.feed(store.TopicIdentities, person, &orgv1.Identities{PersonId: person.String(), Subjects: []string{"anna"}, Version: 1})
	ev := into[api.AttendanceEvent](t, e.call("POST", "/v1/me/attendance-events", token("anna"),
		map[string]any{"kind": "out", "source": "mobile", "remote": true}).expect(t, http.StatusCreated))
	if ev.PersonId != person || !ev.At.Equal(today) || !ev.ReceivedAt.Equal(today) || !ev.Remote || ev.Source != "mobile" || ev.Kind != "out" {
		t.Fatalf("event = %+v", ev)
	}
	e.call("POST", "/v1/me/attendance-events", token("anna"), map[string]any{"kind": "out", "source": "kiosk", "remote": false}).
		expect(t, http.StatusBadRequest)
	if _, err := e.pool.Exec(context.Background(),
		`INSERT INTO attendance_events (id, person_id, kind, at, received_at, source, remote, device_id, version) VALUES ($1, $2, 'in', now(), now(), 'kiosk', true, $1, 1)`,
		uuid.Must(uuid.NewV7()), person); err == nil {
		t.Fatal("remote kiosk event accepted by the schema")
	}
}

func TestAT07PersonTombstoneRemovesTheirEvents(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	kiosk := e.device(orgv1.DeviceStatus_DEVICE_STATUS_ACTIVE, nil)
	person, other := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	badge, kept := e.badge(person, 1, nil), e.badge(other, 1, nil)
	gone, stays := e.scan(person, badge, at(8, 0)), e.scan(other, kept, at(8, 0))
	e.submit(kiosk, gone, stays)
	e.feed(store.TopicPersons, person, nil)
	var n int
	if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM attendance_events WHERE person_id = $1`, person).Scan(&n); err != nil || n != 0 {
		t.Fatalf("events left %d, %v", n, err)
	}
	if evs := e.published(gone.id); len(evs) != 2 || evs[1] != nil {
		t.Fatalf("no tombstone: %v", evs)
	}
	if evs := e.published(stays.id); len(evs) != 1 {
		t.Fatalf("other person touched: %v", evs)
	}
	e.feed(store.TopicPersons, other, &orgv1.Person{Id: other.String(), FirstName: "Ignored", Version: 2})
	if evs := e.published(stays.id); len(evs) != 1 {
		t.Fatalf("person content handled: %v", evs)
	}
}

func TestAT08KioskConfigListsDeviceNameUsableKeysAndRevokedBadges(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	kiosk := e.device(orgv1.DeviceStatus_DEVICE_STATUS_ACTIVE, nil)
	revokedKey := uuid.Must(uuid.NewV7())
	e.feed(store.TopicBadgeKeys, revokedKey, &orgv1.BadgeKey{Id: revokedKey.String(), PublicKey: make([]byte, 32), Status: orgv1.BadgeKeyStatus_BADGE_KEY_STATUS_REVOKED, Version: 3})
	from := at(6, 0)
	person := uuid.Must(uuid.NewV7())
	gone := e.badge(person, 2, &from)
	e.badge(person, 1, nil)
	cfg := into[api.KioskConfig](t, e.call("GET", "/v1/kiosk/config", token(kiosk.String()), nil).expect(t, http.StatusOK))
	if cfg.Name != "Kiosk" {
		t.Fatalf("name = %q", cfg.Name)
	}
	if len(cfg.Keys) != 1 || cfg.Keys[0].Id != e.key || !bytes.Equal(cfg.Keys[0].PublicKey, badgeSeed.Public().(ed25519.PublicKey)) {
		t.Fatalf("keys = %+v", cfg.Keys)
	}
	if len(cfg.RevokedBadges) != 1 || cfg.RevokedBadges[0].Id != gone || !cfg.RevokedBadges[0].RevokedFrom.Equal(from) {
		t.Fatalf("revoked = %+v", cfg.RevokedBadges)
	}
}

func TestPT03And04HotDataWindowAndReusedID(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	kiosk := e.device(orgv1.DeviceStatus_DEVICE_STATUS_ACTIVE, nil)
	person := uuid.Must(uuid.NewV7())
	badge := e.badge(person, 1, nil)
	first := e.scan(person, badge, at(8, 0))
	resent := first
	resent.at = at(9, 0)
	old := e.scan(person, badge, time.Date(2019, time.March, 1, 8, 0, 0, 0, time.UTC))
	future := e.scan(person, badge, time.Date(2031, time.March, 1, 8, 0, 0, 0, time.UTC))
	if got := statuses(e.submit(kiosk, first)); !slices.Equal(got, []string{"accepted"}) {
		t.Fatalf("first submit = %v", got)
	}
	got := statuses(e.submit(kiosk, resent, old, future))
	want := []string{"duplicate", "rejected:event_outside_hot_data_window", "rejected:event_outside_hot_data_window"}
	if !slices.Equal(got, want) {
		t.Fatalf("results = %v, want %v", got, want)
	}
	if n := len(e.published(first.id)); n != 1 {
		t.Fatalf("%d events for %s", n, first.id)
	}
	for _, s := range []scan{old, future} {
		if n := len(e.published(s.id)); n != 0 {
			t.Fatalf("%d events for rejected %s", n, s.id)
		}
	}
}

func TestPT01And02PartitionsFollowTheWindow(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	ctx := context.Background()
	count := func() int {
		var n int
		if err := e.pool.QueryRow(ctx, "SELECT count(*) FROM pg_inherits WHERE inhparent = 'attendance_events'::regclass").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	now := time.Now()
	from, to := partitions.Default.Range(now)
	months := (to.Year()-from.Year())*12 + int(to.Month()-from.Month())
	if n := count(); n != months {
		t.Fatalf("%d partitions after migrate, want %d", n, months)
	}
	errs := make(chan error, 2)
	for range 2 {
		go func() { errs <- partitions.Ensure(ctx, e.pool, partitions.Default, now, store.PartitionedTables...) }()
	}
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if n := count(); n != months {
		t.Fatalf("%d partitions after a repeated ensure, want %d", n, months)
	}
	if err := partitions.Ensure(ctx, e.pool, partitions.Default, time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, time.UTC), store.PartitionedTables...); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != months+1 {
		t.Fatalf("%d partitions a month later, want %d", n, months+1)
	}
}
