package main

import (
	"strings"
	"testing"
)

func TestSeedE2ERefusesOtherInstances(t *testing.T) {
	t.Setenv("CLOCKWISE_INSTANCE", "dev")
	t.Setenv("DATABASE_URL", "postgres://organization@127.0.0.1:1/dev_organization")
	err := seedE2E()
	if err == nil || !strings.Contains(err.Error(), `only on instance "e2e"`) {
		t.Fatalf("err = %v, want refusal outside instance e2e", err)
	}
}
