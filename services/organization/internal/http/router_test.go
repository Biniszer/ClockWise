package http

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

func TestReadinessFollowsDatabase(t *testing.T) {
	ctx := context.Background()
	pg, err := postgres.Run(ctx, "postgres:18.6", postgres.BasicWaitStrategies())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.Terminate(context.Background()) })
	dsn, err := pg.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	srv := httptest.NewServer(NewRouter(pool))
	defer srv.Close()

	status := func(path string) int {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}

	if got := status("/readyz"); got != http.StatusOK {
		t.Fatalf("readyz with database up = %d", got)
	}
	if err := pg.Stop(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if got := status("/readyz"); got != http.StatusServiceUnavailable {
		t.Fatalf("readyz with database down = %d", got)
	}
	if got := status("/livez"); got != http.StatusOK {
		t.Fatalf("livez with database down = %d", got)
	}
	if got := status("/v1/x"); got != http.StatusNotFound {
		t.Fatalf("unknown API path = %d", got)
	}
}
