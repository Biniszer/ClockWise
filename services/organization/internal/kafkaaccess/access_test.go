package kafkaaccess

import (
	"context"
	"errors"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/redpanda"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"

	"github.com/Biniszer/clockwise/libs/go/infra/events"
)

const adminUser = "admin"

func broker(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	rp, err := redpanda.Run(ctx, "redpandadata/redpanda:v26.2.6", redpanda.WithEnableSASL(), redpanda.WithEnableKafkaAuthorization(),
		redpanda.WithSuperusers(adminUser), redpanda.WithNewServiceAccount(adminUser, "admin-password"),
		redpanda.WithBootstrapConfig("auto_create_topics_enabled", false))
	testcontainers.CleanupContainer(t, rp)
	if err != nil {
		t.Fatal(err)
	}
	seed, err := rp.KafkaSeedBroker(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return seed
}

func connect(t *testing.T, seed, user, password string, more ...kgo.Opt) *kgo.Client {
	t.Helper()
	k := events.Kafka{Brokers: []string{seed}, Username: user, Password: password}
	c, err := k.Client(append(more, kgo.RecordDeliveryTimeout(5*time.Second), kgo.RetryTimeout(5*time.Second))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

func table(t *testing.T) Table {
	t.Helper()
	raw, err := os.ReadFile("../../../../contracts/kafka-access.json")
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

func TestEveryServiceReachesOnlyItsOwnTopics(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	seed, access := broker(t), table(t)
	admin := connect(t, seed, adminUser, "admin-password")
	passwords := map[string]string{}
	for user := range access {
		passwords[user] = "password-of-" + user
	}
	first, err := Apply(ctx, admin, access, passwords)
	if err != nil {
		t.Fatal(err)
	}
	if first.Created != len(access.grants()) || first.Deleted != 0 {
		t.Fatalf("first run %+v, want %d grants", first, len(access.grants()))
	}

	for _, c := range []*kgo.Client{connect(t, seed, "", ""), connect(t, seed, "schedules", "wrong")} {
		if err := c.Ping(ctx); err == nil {
			t.Fatal("connected without the right password")
		}
	}

	var owned []string
	clients := map[string]*kgo.Client{}
	for user, a := range access {
		clients[user] = connect(t, seed, user, passwords[user])
		results, err := kadm.NewClient(clients[user]).CreateTopics(ctx, -1, -1, nil, a.Write...)
		if err != nil || results.Error() != nil {
			t.Fatalf("%s creates its topics: %v %v", user, err, results.Error())
		}
		owned = append(owned, a.Write...)
	}
	write := func(user, topic string) error {
		return clients[user].ProduceSync(ctx, &kgo.Record{Topic: topic, Key: []byte("k"), Value: []byte("v")}).FirstErr()
	}
	var group sync.WaitGroup
	for user, a := range access {
		for _, topic := range owned {
			group.Go(func() {
				err := write(user, topic)
				if slices.Contains(a.Write, topic) && err != nil {
					t.Errorf("%s cannot write its own %s: %v", user, topic, err)
				}
				if !slices.Contains(a.Write, topic) && !errors.Is(err, kerr.TopicAuthorizationFailed) {
					t.Errorf("%s writes %s: %v", user, topic, err)
				}
			})
		}
	}
	group.Wait()
	for user, a := range access {
		for _, topic := range owned {
			reader := connect(t, seed, user, passwords[user], kgo.ConsumePartitions(map[string]map[int32]kgo.Offset{topic: {0: kgo.NewOffset().AtStart()}}))
			group.Go(func() {
				polled := reader.PollFetches(ctx)
				if !slices.Contains(a.Read, topic) {
					if !errors.Is(polled.Err(), kerr.TopicAuthorizationFailed) {
						t.Errorf("%s reads %s: %v", user, topic, polled.Err())
					}
					return
				}
				if polled.Err() != nil || polled.NumRecords() == 0 {
					t.Errorf("%s cannot read %s: %v", user, topic, polled.Err())
				}
				if err := write(user, topic+".dlq"); err != nil {
					t.Errorf("%s cannot write %s.dlq: %v", user, topic, err)
				}
			})
		}
	}
	group.Wait()

	manual := kadm.NewACLs().Topics("organization.").ResourcePatternType(kadm.ACLPatternPrefixed).
		Allow("User:schedules").AllowHosts("*").Operations(kadm.OpWrite)
	if _, err := kadm.NewClient(admin).CreateACLs(ctx, manual); err != nil {
		t.Fatal(err)
	}
	if second, err := Apply(ctx, admin, access, passwords); err != nil || second != (Change{Deleted: 1}) {
		t.Fatalf("run after a manual grant = %+v, %v", second, err)
	}
	if third, err := Apply(ctx, admin, access, passwords); err != nil || third != (Change{}) {
		t.Fatalf("repeated run = %+v, %v", third, err)
	}
	present, err := current(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	for acl := range present {
		if acl.Name == "*" || acl.Type == kmsg.ACLResourceTypeCluster || acl.Pattern != kadm.ACLPatternLiteral {
			t.Errorf("grant wider than one name: %+v", acl)
		}
	}
}

func TestMissingPasswordStopsTheRun(t *testing.T) {
	err := users(context.Background(), nil, Table{"schedules": {}}, nil)
	if err == nil || err.Error() != "no kafka password for schedules" {
		t.Fatal(err)
	}
}
