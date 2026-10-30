package http

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"github.com/Biniszer/clockwise/libs/go/infra/health"
	"github.com/Biniszer/clockwise/libs/go/infra/server"
	"github.com/Biniszer/clockwise/services/organization/gen/api"
)

type API struct{}

var _ api.ServerInterface = API{}

func NewRouter(pool *pgxpool.Pool) http.Handler {
	mux := http.NewServeMux()
	health.Register(mux, map[string]health.Check{
		"database": func(ctx context.Context) error {
			_, err := pool.Exec(ctx, "SELECT 1")
			return err
		},
	})
	api.HandlerFromMux(API{}, mux)
	return otelhttp.NewHandler(server.Recover(mux), "organization",
		otelhttp.WithSpanNameFormatter(func(_ string, r *http.Request) string {
			if r.Pattern != "" {
				return r.Pattern
			}
			return r.Method
		}))
}
