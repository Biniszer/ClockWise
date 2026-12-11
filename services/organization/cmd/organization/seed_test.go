package main

import (
	"strings"
	"testing"
	"time"
)

func TestSeedE2ERefusesOtherInstances(t *testing.T) {
	t.Setenv("CLOCKWISE_INSTANCE", "dev")
	t.Setenv("DATABASE_URL", "postgres://organization@127.0.0.1:1/dev_organization")
	for _, flag := range []string{"", "false", "1"} {
		t.Setenv("CLOCKWISE_TEST_DATA", flag)
		err := seedE2E()
		if err == nil || !strings.Contains(err.Error(), `only on instance "e2e" or with CLOCKWISE_TEST_DATA=true`) {
			t.Fatalf("CLOCKWISE_TEST_DATA=%q: err = %v, want refusal outside instance e2e", flag, err)
		}
	}
}

func TestSeedE2EAllowedWithTestDataFlag(t *testing.T) {
	t.Setenv("CLOCKWISE_INSTANCE", "vm")
	t.Setenv("DATABASE_URL", "postgres://organization@127.0.0.1:1/vm_organization")
	t.Setenv("CLOCKWISE_TEST_DATA", "true")
	t.Setenv("ZITADEL_URL", "")
	err := seedE2E()
	if err == nil || strings.Contains(err.Error(), "only on instance") {
		t.Fatalf("err = %v, want the instance guard passed (and a later configuration error)", err)
	}
}

func TestTOTP(t *testing.T) {
	// RFC 6238 appendix B, SHA-1, T = 59 s (8 digits 94287082 → 6 digits).
	if got := totp("GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ", time.Unix(59, 0)); got != "287082" {
		t.Fatalf("totp = %q, want 287082", got)
	}
}
