package events

import (
	"strings"
	"testing"
)

func TestKafkaNeedsBrokersUserAndPassword(t *testing.T) {
	env := map[string]string{"KAFKA_BROKERS": "a:1,b:2", "KAFKA_USERNAME": "reports", "KAFKA_PASSWORD": "secret"}
	lookup := func(name string) (string, bool) { v, ok := env[name]; return v, ok }
	k, err := KafkaFromEnv(lookup)
	if err != nil || len(k.Brokers) != 2 || k.Username != "reports" || k.Password != "secret" {
		t.Fatalf("%v, %v", k.Brokers, err)
	}
	for name := range env {
		saved := env[name]
		env[name] = " "
		if _, err := KafkaFromEnv(lookup); err == nil || !strings.Contains(err.Error(), name+": required") {
			t.Fatalf("%s empty: %v", name, err)
		}
		env[name] = saved
	}
}
