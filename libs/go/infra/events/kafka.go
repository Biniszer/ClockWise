package events

import (
	"errors"
	"strings"

	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/sasl/scram"
)

type Kafka struct {
	Brokers  []string
	Username string
	Password string
}

func KafkaFromEnv(lookup func(string) (string, bool)) (Kafka, error) {
	var problems []string
	value := func(name string) string {
		v, _ := lookup(name)
		v = strings.TrimSpace(v)
		if v == "" {
			problems = append(problems, name+": required")
		}
		return v
	}
	k := Kafka{
		Brokers:  strings.Split(value("KAFKA_BROKERS"), ","),
		Username: value("KAFKA_USERNAME"),
		Password: value("KAFKA_PASSWORD"),
	}
	if len(problems) > 0 {
		return Kafka{}, errors.New("invalid configuration:\n" + strings.Join(problems, "\n"))
	}
	return k, nil
}

func (k Kafka) Options(more ...kgo.Opt) []kgo.Opt {
	opts := append([]kgo.Opt{kgo.SeedBrokers(k.Brokers...)}, more...)
	if k.Username != "" {
		opts = append(opts, kgo.SASL(scram.Auth{User: k.Username, Pass: k.Password}.AsSha256Mechanism()))
	}
	return opts
}

func (k Kafka) Client(more ...kgo.Opt) (*kgo.Client, error) {
	return kgo.NewClient(k.Options(more...)...)
}
