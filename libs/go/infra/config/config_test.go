package config

import (
	"strings"
	"testing"
)

func env(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

func TestLoad(t *testing.T) {
	t.Parallel()
	const okURL = "postgres://organization@localhost:5432/dev_organization"

	tests := []struct {
		name    string
		env     map[string]string
		wantErr []string
	}{
		{"valid", map[string]string{"CLOCKWISE_INSTANCE": "dev", "DATABASE_URL": okURL}, nil},
		{"missing instance", map[string]string{"DATABASE_URL": okURL}, []string{"CLOCKWISE_INSTANCE: required"}},
		{"instance pattern", map[string]string{"CLOCKWISE_INSTANCE": "Dev-1", "DATABASE_URL": okURL}, []string{"CLOCKWISE_INSTANCE: \"Dev-1\" does not match"}},
		{
			"database name mismatch",
			map[string]string{"CLOCKWISE_INSTANCE": "dev", "DATABASE_URL": "postgres://organization@localhost/test_organization"},
			[]string{`DATABASE_URL: database "test_organization", expected "dev_organization"`},
		},
		{"two missing", map[string]string{}, []string{"CLOCKWISE_INSTANCE: required", "DATABASE_URL: required"}},
		{"bad timeout", map[string]string{"CLOCKWISE_INSTANCE": "dev", "DATABASE_URL": okURL, "SHUTDOWN_TIMEOUT": "soon"}, []string{"SHUTDOWN_TIMEOUT"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg, err := Load("organization", ":8101", env(tt.env))
			if tt.wantErr == nil {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if cfg.HTTPAddr != ":8101" || cfg.ShutdownTimeout.Seconds() != 25 {
					t.Fatalf("defaults not applied: %+v", cfg)
				}
				return
			}
			if err == nil {
				t.Fatal("expected error")
			}
			for _, want := range tt.wantErr {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err, want)
				}
			}
		})
	}
}
