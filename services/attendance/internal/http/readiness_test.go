package http

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/testcontainers/testcontainers-go/modules/redpanda"
	"github.com/twmb/franz-go/pkg/kgo"
	"google.golang.org/protobuf/proto"

	"github.com/Biniszer/clockwise/libs/go/infra/events"
	"github.com/Biniszer/clockwise/libs/go/infra/health"
	orgv1 "github.com/Biniszer/clockwise/services/attendance/gen/proto/clockwise/organization/v1"
	"github.com/Biniszer/clockwise/services/attendance/internal/store"
)

func TestAT09ReadinessWaitsForCopiesAndIntakeSurvivesBrokerLoss(t *testing.T) {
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
	person := uuid.Must(uuid.NewV7())
	payload, err := proto.Marshal(&orgv1.Identities{PersonId: person.String(), Subjects: []string{"anna"}, Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	for topic := range store.Handlers() {
		record := &kgo.Record{Topic: topic, Key: []byte(uuid.Must(uuid.NewV7()).String())}
		if topic == store.TopicIdentities {
			record.Key, record.Value = []byte(person.String()), payload
		}
		if err := producer.ProduceSync(ctx, record).FirstErr(); err != nil {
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
		consumers = append(consumers, &events.Consumer{Pool: e.pool, Kafka: events.Kafka{Brokers: []string{broker}}, Topic: topic, Handle: handle})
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

	if err := rp.Stop(ctx, nil); err != nil {
		t.Fatal(err)
	}
	e.call("POST", "/v1/me/attendance-events", token("anna"), map[string]any{"kind": "in", "source": "web", "remote": false}).
		expect(t, http.StatusCreated)
	e.call("GET", "/readyz", "", nil).expect(t, http.StatusOK)
}
