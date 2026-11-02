package http

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"github.com/Biniszer/clockwise/libs/go/infra/auth"
	"github.com/Biniszer/clockwise/libs/go/infra/health"
	"github.com/Biniszer/clockwise/libs/go/infra/server"
	"github.com/Biniszer/clockwise/services/organization/gen/api"
	"github.com/Biniszer/clockwise/services/organization/internal/store"
)

func NewRouter(pool *pgxpool.Pool, s *store.Store, authenticator *auth.Authenticator, pairing Pairing) http.Handler {
	mux := http.NewServeMux()
	health.Register(mux, map[string]health.Check{
		"database": func(ctx context.Context) error {
			_, err := pool.Exec(ctx, "SELECT 1")
			return err
		},
	})
	api.HandlerWithOptions(API{store: s, pairing: pairing, limiter: &limiter{}}, api.StdHTTPServerOptions{
		BaseRouter:       mux,
		Middlewares:      []api.MiddlewareFunc{authenticated(authenticator)},
		ErrorHandlerFunc: badRequest,
	})
	return otelhttp.NewHandler(server.Recover(mux), "organization",
		otelhttp.WithSpanNameFormatter(func(_ string, r *http.Request) string {
			if r.Pattern != "" {
				return r.Pattern
			}
			return r.Method
		}))
}

func authenticated(authenticator *auth.Authenticator) api.MiddlewareFunc {
	return func(next http.Handler) http.Handler {
		guarded := authenticator.Middleware(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Path == "/v1/pairings" {
				next.ServeHTTP(w, r)
				return
			}
			guarded.ServeHTTP(w, r)
		})
	}
}
