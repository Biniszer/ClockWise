package http

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/testcontainers/testcontainers-go/modules/redpanda"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"

	"github.com/Biniszer/clockwise/libs/go/infra/events"
	"github.com/Biniszer/clockwise/libs/go/infra/health"
	"github.com/Biniszer/clockwise/services/absences/gen/api"
	absv1 "github.com/Biniszer/clockwise/services/absences/gen/proto/clockwise/absences/v1"
	"github.com/Biniszer/clockwise/services/absences/internal/store"
)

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

func TestAB13ReadinessOutboxAndRepublish(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rp, err := redpanda.Run(ctx, "redpandadata/redpanda:v26.2.6", redpanda.WithAutoCreateTopics())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rp.Terminate(ctx) })
	broker, err := rp.KafkaSeedBroker(ctx)
	if err != nil {
		t.Fatal(err)
	}
	producer, err := kgo.NewClient(kgo.SeedBrokers(broker), kgo.AllowAutoTopicCreation())
	if err != nil {
		t.Fatal(err)
	}
	defer producer.Close()
	for topic := range store.Handlers() {
		key := uuid.Must(uuid.NewV7()).String()
		switch topic {
		case store.TopicPlans:
			key += ":2026-06"
		case store.TopicHolidays:
			key = "2026"
		}
		if err := producer.ProduceSync(ctx, &kgo.Record{Topic: topic, Key: []byte(key)}).FirstErr(); err != nil {
			t.Fatal(err)
		}
	}

	var consumers []*events.Consumer
	checks := map[string]health.Check{"copies": func(ctx context.Context) error {
		for _, c := range consumers {
			if err := c.Check(ctx); err != nil {
				return err
			}
		}
		return nil
	}}
	e := newEnv(t, checks)
	for topic, handle := range store.Handlers() {
		consumers = append(consumers, &events.Consumer{Pool: e.pool, Kafka: events.Kafka{Brokers: []string{broker}}, Topic: topic, Handle: handle, CopyKeys: store.CopyKeys[topic]})
	}
	e.call("GET", "/readyz", "", nil).expect(t, http.StatusServiceUnavailable)
	run, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	for _, c := range consumers {
		go func() { _ = c.Run(run) }()
	}
	deadline := time.Now().Add(time.Minute)
	for e.call("GET", "/readyz", "", nil).status != http.StatusOK {
		if time.Now().After(deadline) {
			t.Fatal("not ready after a minute")
		}
		time.Sleep(200 * time.Millisecond)
	}

	a := e.employment(e.person("anna"), e.a, nil)
	if err := rp.Stop(ctx, nil); err != nil {
		t.Fatal(err)
	}
	created := into[api.AbsenceResult](t, e.request(token("anna"), ask(a, annualLeave, "2026-06-03", "2026-06-03")).expect(t, http.StatusCreated)).Absence
	e.call("GET", "/readyz", "", nil).expect(t, http.StatusOK)
	if len(e.outbox()) != 1 {
		t.Fatal("absence did not reach the outbox")
	}

	seed := emptyRedpanda(t)
	if err := events.RepublishCommand(ctx, e.pool, events.Kafka{Brokers: seed}, nil, store.Sources(), store.EnsureTopics); err != nil {
		t.Fatal(err)
	}
	got := records(t, seed, store.TopicAbsences)
	payload, ok := got[created.Id.String()]
	if len(got) != 1 || !ok {
		t.Fatalf("republished keys = %v", got)
	}
	var absence absv1.Absence
	if err := proto.Unmarshal(payload, &absence); err != nil {
		t.Fatal(err)
	}
	if absence.Version != 1 || absence.GetDays() == nil {
		t.Fatalf("republished absence = %+v", &absence)
	}
}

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
