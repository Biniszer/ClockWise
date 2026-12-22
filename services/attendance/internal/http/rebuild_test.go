package http

import (
	"context"
	"crypto/ed25519"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/testcontainers/testcontainers-go/modules/redpanda"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Biniszer/clockwise/libs/go/infra/events"
	"github.com/Biniszer/clockwise/libs/go/infra/health"
	attv1 "github.com/Biniszer/clockwise/services/attendance/gen/proto/clockwise/attendance/v1"
	orgv1 "github.com/Biniszer/clockwise/services/attendance/gen/proto/clockwise/organization/v1"
	"github.com/Biniszer/clockwise/services/attendance/internal/store"
)

func emptyRedpanda(t *testing.T) []string {
	t.Helper()
	ctx := context.Background()
	rp, err := redpanda.Run(ctx, "redpandadata/redpanda:v26.2.6")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rp.Terminate(ctx) })
	broker, err := rp.KafkaSeedBroker(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return []string{broker}
}

func records(t *testing.T, seed []string, topic string) map[string][]byte {
	t.Helper()
	client, err := kgo.NewClient(kgo.SeedBrokers(seed...))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ends, err := kadm.NewClient(client).ListEndOffsets(ctx, topic)
	if err != nil {
		t.Fatal(err)
	}
	want := int64(0)
	ends.Each(func(o kadm.ListedOffset) { want += o.Offset })
	reader, err := kgo.NewClient(kgo.SeedBrokers(seed...), kgo.ConsumeTopics(topic), kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	got := map[string][]byte{}
	for n := int64(0); n < want; {
		fetches := reader.PollFetches(ctx)
		if ctx.Err() != nil {
			t.Fatalf("read %d of %d records", n, want)
		}
		fetches.EachRecord(func(r *kgo.Record) {
			got[string(r.Key)] = r.Value
			n++
		})
	}
	return got
}

func TestR07RepublishSendsEventsWithFlagsAndVersions(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	seed := emptyRedpanda(t)
	kiosk := e.device(orgv1.DeviceStatus_DEVICE_STATUS_ACTIVE, nil)
	person := uuid.Must(uuid.NewV7())
	revoked := at(6, 0)
	flagged, plain := e.scan(person, e.badge(person, 2, &revoked), at(8, 0)), e.scan(person, e.badge(person, 1, nil), at(8, 1))
	e.submit(kiosk, flagged, plain)
	if _, err := e.pool.Exec(context.Background(), `UPDATE attendance_events SET version = 3 WHERE id = $1`, plain.id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(context.Background(), `DELETE FROM outbox`); err != nil {
		t.Fatal(err)
	}

	if err := events.RepublishCommand(context.Background(), e.pool, events.Kafka{Brokers: seed}, nil, store.Sources(), store.EnsureTopics); err != nil {
		t.Fatal(err)
	}

	got := records(t, seed, store.TopicEvents)
	if len(got) != 2 {
		t.Fatalf("%d events republished", len(got))
	}
	for id, want := range map[uuid.UUID]struct {
		version int64
		flags   []attv1.AttendanceFlag
	}{
		flagged.id: {1, []attv1.AttendanceFlag{attv1.AttendanceFlag_ATTENDANCE_FLAG_BADGE_REVOKED}},
		plain.id:   {3, nil},
	} {
		var ev attv1.AttendanceEvent
		if err := proto.Unmarshal(got[id.String()], &ev); err != nil {
			t.Fatal(err)
		}
		if ev.Version != want.version || !slices.Equal(ev.Flags, want.flags) || ev.GetDeviceId() != kiosk.String() {
			t.Fatalf("event %s = %v", id, &ev)
		}
	}
}

func produce(t *testing.T, client *kgo.Client, topic string, key uuid.UUID, msg proto.Message) {
	t.Helper()
	payload, err := proto.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.ProduceSync(context.Background(), &kgo.Record{Topic: topic, Key: []byte(key.String()), Value: payload}).FirstErr(); err != nil {
		t.Fatal(err)
	}
}

func TestR11ResetRebuildsCopiesAndRemovesOrphans(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var consumers []*events.Consumer
	e := newEnv(t, map[string]health.Check{"copies": func(ctx context.Context) error {
		for _, c := range consumers {
			if err := c.Check(ctx); err != nil {
				return err
			}
		}
		return nil
	}})
	kiosk := e.device(orgv1.DeviceStatus_DEVICE_STATUS_ACTIVE, nil)
	anna, ghost := uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7())
	annaBadge, ghostBadge := e.badge(anna, 1, nil), e.badge(ghost, 1, nil)
	e.badge(anna, 1, nil)
	for p, subject := range map[uuid.UUID]string{anna: "anna", ghost: "ghost"} {
		e.feed(store.TopicIdentities, p, &orgv1.Identities{PersonId: p.String(), Subjects: []string{subject}, Version: 1})
	}
	annaIn, ghostIn := e.scan(anna, annaBadge, at(8, 0)), e.scan(ghost, ghostBadge, at(8, 0))
	e.submit(kiosk, annaIn, ghostIn)
	if _, err := e.pool.Exec(ctx, `DELETE FROM outbox`); err != nil {
		t.Fatal(err)
	}
	for topic := range store.Handlers() {
		if _, err := e.pool.Exec(ctx, `INSERT INTO consumer_offsets VALUES ($1, 0, 5000000)`, topic); err != nil {
			t.Fatal(err)
		}
	}

	seed := emptyRedpanda(t)
	client, err := kgo.NewClient(kgo.SeedBrokers(seed...), kgo.AllowAutoTopicCreation())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if _, err := kadm.NewClient(client).CreateTopics(ctx, 1, 1, nil, store.TopicPersons, store.TopicIdentities,
		store.TopicBadges, store.TopicBadgeKeys, store.TopicDevices, store.TopicDepartments, store.TopicEmployments, store.TopicRoles,
		store.TopicRoleAssignment); err != nil {
		t.Fatal(err)
	}
	produce(t, client, store.TopicPersons, anna, &orgv1.Person{Id: anna.String(), FirstName: "Anna", Version: 1})
	produce(t, client, store.TopicIdentities, anna, &orgv1.Identities{PersonId: anna.String(), Subjects: []string{"anna"}, Version: 1})
	produce(t, client, store.TopicBadges, annaBadge, &orgv1.Badge{Id: annaBadge.String(), PersonId: anna.String(),
		Carrier: orgv1.BadgeCarrier_BADGE_CARRIER_PLASTIC, KeyId: e.key.String(), IssuedAt: timestamppb.New(today.Add(-30 * 24 * time.Hour)), Version: 1})
	produce(t, client, store.TopicBadgeKeys, e.key, &orgv1.BadgeKey{Id: e.key.String(), PublicKey: badgeSeed.Public().(ed25519.PublicKey),
		Status: orgv1.BadgeKeyStatus_BADGE_KEY_STATUS_ACTIVE, Version: 1})
	produce(t, client, store.TopicDevices, kiosk, &orgv1.Device{Id: kiosk.String(), Name: "Kiosk", Status: orgv1.DeviceStatus_DEVICE_STATUS_ACTIVE, Version: 1})

	var consumed []string
	for topic := range store.Handlers() {
		consumed = append(consumed, topic)
	}
	if err := events.ResetCommand(ctx, e.pool, events.Kafka{Brokers: seed}, []string{"schedules.plans"}, consumed); !errors.Is(err, events.ErrUnknownTopic) {
		t.Fatalf("reset of a topic not consumed here: %v", err)
	}
	if err := events.ResetCommand(ctx, e.pool, events.Kafka{Brokers: seed}, consumed, consumed); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	run, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	for topic, handle := range store.Handlers() {
		gated := handle
		if topic == store.TopicBadges {
			gated = func(ctx context.Context, tx pgx.Tx, batch []events.Received) error {
				select {
				case <-release:
				case <-ctx.Done():
					return ctx.Err()
				}
				return handle(ctx, tx, batch)
			}
		}
		consumers = append(consumers, &events.Consumer{Pool: e.pool, Kafka: events.Kafka{Brokers: seed}, Topic: topic, Handle: gated, CopyKeys: store.CopyKeys[topic]})
	}
	for _, c := range consumers {
		go func() { _ = c.Run(run) }()
	}

	deadline := time.Now().Add(30 * time.Second)
	for e.call("GET", "/readyz", "", nil).status != http.StatusOK {
		if time.Now().After(deadline) {
			t.Fatal("not ready during the rebuild")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if n := e.count(`SELECT count(*) FROM consumer_rebuilds WHERE topic = $1`, store.TopicBadges); n == 0 {
		t.Fatal("badges rebuilt before release")
	}
	close(release)
	for e.count(`SELECT count(*) FROM consumer_rebuilds`) > 0 {
		if time.Now().After(deadline) {
			t.Fatal("rebuild not finished")
		}
		time.Sleep(50 * time.Millisecond)
	}

	for query, want := range map[string]int{
		`SELECT count(*) FROM attendance_events WHERE person_id = '` + anna.String() + `'`:  1,
		`SELECT count(*) FROM attendance_events WHERE person_id = '` + ghost.String() + `'`: 0,
		`SELECT count(*) FROM identities_copy`:                                              1,
		`SELECT count(*) FROM badges_copy WHERE id = '` + annaBadge.String() + `'`:          1,
		`SELECT count(*) FROM badges_copy`:                                                  1,
		`SELECT count(*) FROM rebuild_keys`:                                                 0,
		`SELECT count(*) FROM consumer_offsets WHERE next_offset = 5000000`:                 0,
	} {
		if got := e.count(query); got != want {
			t.Errorf("%s = %d, want %d", query, got, want)
		}
	}
	if evs := e.published(ghostIn.id); len(evs) != 1 || evs[0] != nil {
		t.Fatalf("orphan person's event not tombstoned: %v", evs)
	}
	if evs := e.published(annaIn.id); len(evs) != 0 {
		t.Fatalf("live person's event touched: %v", evs)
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
