package config

import (
	"math"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestDBConnections(t *testing.T) {
	t.Parallel()
	const key = "ORGANIZATION_DB_CONNECTIONS_MAX"

	tests := []struct {
		name    string
		env     map[string]string
		want    int
		wantOK  bool
		wantErr []string
	}{
		{"missing", map[string]string{}, 0, false, nil},
		{"empty", map[string]string{key: ""}, 0, false, nil},
		{"blank", map[string]string{key: "  "}, 0, false, nil},
		{"padded", map[string]string{key: " 12 "}, 12, true, nil},
		{"zero", map[string]string{key: "0"}, 0, false, []string{key}},
		{"negative", map[string]string{key: "-1"}, 0, false, []string{key}},
		{"not integer", map[string]string{key: "x"}, 0, false, []string{key}},
		{"float", map[string]string{key: "1.5"}, 0, false, []string{key}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			budget, ok, err := DBConnections("organization", env(tt.env))
			if ok != tt.wantOK {
				t.Errorf("ok = %v, want %v", ok, tt.wantOK)
			}
			if budget != tt.want {
				t.Errorf("budget = %d, want %d", budget, tt.want)
			}
			if tt.wantErr == nil {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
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

func TestPoolConfig(t *testing.T) {
	t.Parallel()
	const url = "postgres://u@localhost:5432/dev_organization"

	t.Run("ok=false keeps pgxpool default", func(t *testing.T) {
		t.Parallel()
		want, err := pgxpool.ParseConfig(url)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		cfg, err := PoolConfig(url, "organization", 0, false, 4)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.MaxConns != want.MaxConns {
			t.Errorf("MaxConns = %d, want %d", cfg.MaxConns, want.MaxConns)
		}
	})

	tests := []struct {
		name    string
		url     string
		budget  int
		fixed   int
		want    int32
		wantErr []string
	}{
		{"budget 12 fixed 4", url, 12, 4, 8, nil},
		{"budget 6 fixed 4", url, 6, 4, 2, nil},
		{"budget 5 fixed 4", url, 5, 4, 0, []string{"ORGANIZATION_DB_CONNECTIONS_MAX", "below 6"}},
		{"budget above math.MaxInt32", url, math.MaxInt32 + 10, 4, 0, []string{"ORGANIZATION_DB_CONNECTIONS_MAX", "above 2147483647"}},
		{"url pool_max_conns overridden", url + "?pool_max_conns=3", 12, 4, 8, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg, err := PoolConfig(tt.url, "organization", tt.budget, true, tt.fixed)
			if tt.wantErr == nil {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if cfg.MaxConns != tt.want {
					t.Errorf("MaxConns = %d, want %d", cfg.MaxConns, tt.want)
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

	t.Run("parse error wrapped", func(t *testing.T) {
		t.Parallel()
		_, err := PoolConfig("://bad url", "organization", 12, true, 4)
		if err == nil {
			t.Fatal("expected error")
		}
		if !strings.Contains(err.Error(), "database url: ") {
			t.Errorf("error %q does not contain %q", err, "database url: ")
		}
	})
}
