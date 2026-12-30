package http

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go/modules/redpanda"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/Biniszer/clockwise/libs/go/infra/events"
	"github.com/Biniszer/clockwise/services/organization/gen/api"
	"github.com/Biniszer/clockwise/services/organization/internal/store"
	"github.com/Biniszer/clockwise/services/organization/migrations"
)

var liveKeys = map[string]string{
	store.TopicPersons:         `SELECT count(*) FROM persons`,
	store.TopicEmployments:     `SELECT count(*) FROM employments`,
	store.TopicDepartments:     `SELECT count(*) FROM departments`,
	store.TopicRoles:           `SELECT count(*) FROM roles`,
	store.TopicRoleAssignments: `SELECT count(*) FROM role_assignments`,
	store.TopicHolidays:        `SELECT count(*) FROM holidays`,
	store.TopicIdentities:      `SELECT count(DISTINCT person_id) FROM identities`,
	store.TopicBadges:          `SELECT count(*) FROM badges`,
	store.TopicBadgeKeys:       `SELECT count(*) FROM badge_keys`,
	store.TopicDevices:         `SELECT count(*) FROM devices`,
}

var allTopics = append(slices.Clone(store.Topics), store.AccessTopics...)

func allSources() []events.Source { return append(store.Sources(), store.AccessSources()...) }

func (e env) republish(ctx context.Context, seed []string, args ...string) error {
	return errors.Join(
		events.RepublishCommand(ctx, e.pools[migrations.APIRole], events.Kafka{Brokers: seed}, args, store.Sources(), store.EnsureTopics(store.Topics)),
		events.RepublishCommand(ctx, e.pools[migrations.AccessRole], events.Kafka{Brokers: seed}, args, store.AccessSources(), store.EnsureTopics(store.AccessTopics)),
	)
}

func admin(t *testing.T, seed []string) (*kgo.Client, *kadm.Client) {
	t.Helper()
	client, err := kgo.NewClient(kgo.SeedBrokers(seed...))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client, kadm.NewClient(client)
}

func ends(t *testing.T, adm *kadm.Client) map[string]map[int32]int64 {
	t.Helper()
	listed, err := adm.ListEndOffsets(context.Background(), allTopics...)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]map[int32]int64{}
	listed.Each(func(o kadm.ListedOffset) {
		if o.Err != nil {
			return
		}
		if out[o.Topic] == nil {
			out[o.Topic] = map[int32]int64{}
		}
		out[o.Topic][o.Partition] = o.Offset
	})
	return out
}

func between(t *testing.T, seed []string, from, to map[string]map[int32]int64) map[string]map[string][]byte {
	t.Helper()
	start := map[string]map[int32]kgo.Offset{}
	want := 0
	for topic, parts := range to {
		start[topic] = map[int32]kgo.Offset{}
		for p, end := range parts {
			start[topic][p] = kgo.NewOffset().At(from[topic][p])
			want += int(end - from[topic][p])
		}
	}
	reader, err := kgo.NewClient(kgo.SeedBrokers(seed...), kgo.ConsumePartitions(start))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	got, n := map[string]map[string][]byte{}, 0
	for n < want {
		fetches := reader.PollFetches(ctx)
		if ctx.Err() != nil {
			t.Fatalf("read %d of %d records", n, want)
		}
		fetches.EachRecord(func(r *kgo.Record) {
			if r.Offset >= to[r.Topic][r.Partition] {
				return
			}
			if got[r.Topic] == nil {
				got[r.Topic] = map[string][]byte{}
			}
			got[r.Topic][string(r.Key)] = r.Value
			n++
		})
	}
	return got
}

func (e env) lastPublished() map[string]map[string][]byte {
	e.t.Helper()
	out := map[string]map[string][]byte{}
	for _, topic := range allTopics {
		out[topic] = map[string][]byte{}
		for _, p := range e.outbox(topic) {
			out[topic][p.key] = p.payload
		}
	}
	return out
}

func TestR01RepublishPublishesTheLiveState(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := context.Background()
	seed := emptyRedpanda(t)
	_, adm := admin(t, seed)

	e.activeKey()
	_, _, production := e.tree()
	anna := e.person("Anna", nil)
	emp := e.employment(anna.Id, production.Id, "2026-01-01", nil, full())
	if err := e.access.AddIdentity(ctx, anna.Id, "anna-subject"); err != nil {
		t.Fatal(err)
	}
	e.issue(anna.Id, "plastic")
	e.device("Kiosk R")
	e.call("GET", "/v1/holidays/2026", nil).expect(t, http.StatusOK)
	role := into[api.Role](t, e.call("POST", "/v1/roles", map[string]any{"name": "Tymczasowa", "permissions": []string{"report.run"}}).
		expect(t, http.StatusCreated))
	ra := into[api.RoleAssignment](t, e.call("POST", "/v1/role-assignments", map[string]any{
		"employmentId": emp.Id, "roleId": role.Id, "scope": map[string]any{"kind": "self"},
	}).expect(t, http.StatusCreated))
	e.call("DELETE", "/v1/role-assignments/"+ra.Id.String(), nil, etag(1)).expect(t, http.StatusNoContent)
	e.call("DELETE", "/v1/roles/"+role.Id.String(), nil, etag(1)).expect(t, http.StatusNoContent)
	gone := e.person("Usunięty", nil)
	e.clock.Add(int64(11 * 366 * 24 * time.Hour))
	if err := e.store.DeletePerson(ctx, gone.Id, gone.Version); err != nil {
		t.Fatal(err)
	}
	e.finishDeletions()
	expected := e.lastPublished()
	if _, err := e.pool.Exec(ctx, `DELETE FROM public.outbox; DELETE FROM access.outbox`); err != nil {
		t.Fatal(err)
	}

	if err := e.republish(ctx, seed); err != nil {
		t.Fatal(err)
	}

	got := between(t, seed, nil, ends(t, adm))
	for topic, query := range liveKeys {
		var live int
		if err := e.pool.QueryRow(ctx, query).Scan(&live); err != nil {
			t.Fatal(err)
		}
		if len(got[topic]) != live {
			t.Errorf("%s: %d keys republished, %d live", topic, len(got[topic]), live)
		}
		for key, payload := range expected[topic] {
			republished, ok := got[topic][key]
			switch {
			case payload == nil && ok:
				t.Errorf("%s: deleted key %s republished", topic, key)
			case payload != nil && !bytes.Equal(republished, payload):
				t.Errorf("%s: key %s republished differently", topic, key)
			}
		}
	}
	configs, err := adm.DescribeTopicConfigs(ctx, store.TopicDevices)
	if err != nil {
		t.Fatal(err)
	}
	if policy, err := configs.On(store.TopicDevices, nil); err != nil || !compacted(policy) {
		t.Fatalf("recreated %s not compacted: %v %v", store.TopicDevices, policy, err)
	}
}

func compacted(c kadm.ResourceConfig) bool {
	for _, v := range c.Configs {
		if v.Key == "cleanup.policy" {
			return v.MaybeValue() == "compact"
		}
	}
	return false
}

func TestR05RepublishOfChosenTopics(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	client, adm := admin(t, brokers)
	if err := store.EnsureTopics(allTopics)(ctx, client); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(ctx, `DELETE FROM public.outbox; DELETE FROM access.outbox`); err != nil {
		t.Fatal(err)
	}

	err := events.RepublishCommand(ctx, e.pools[migrations.APIRole], events.Kafka{Brokers: brokers}, []string{"--topic", store.TopicRoles}, store.Sources(), store.EnsureTopics(store.Topics))
	if !errors.Is(err, events.ErrUnknownTopic) {
		t.Fatalf("unknown topic: %v", err)
	}
	before := ends(t, adm)
	if err := events.RepublishCommand(ctx, e.pools[migrations.AccessRole], events.Kafka{Brokers: brokers}, []string{"--topic", store.TopicRoles}, store.AccessSources(), store.EnsureTopics(store.AccessTopics)); err != nil {
		t.Fatal(err)
	}

	got := between(t, brokers, before, ends(t, adm))
	for topic, keys := range got {
		if topic != store.TopicRoles && len(keys) > 0 {
			t.Errorf("%s republished %d keys", topic, len(keys))
		}
	}
	if len(got[store.TopicRoles]) != 4 {
		t.Fatalf("%d roles republished", len(got[store.TopicRoles]))
	}
}

func emptyRedpanda(t *testing.T) []string {
	t.Helper()
	ctx := context.Background()
	rp, err := redpanda.Run(ctx, "redpandadata/redpanda:v26.2.8")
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
