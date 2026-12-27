package http

import (
	"context"
	"net/http"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"github.com/Biniszer/clockwise/libs/go/infra/auth"
	"github.com/Biniszer/clockwise/libs/go/infra/health"
	"github.com/Biniszer/clockwise/libs/go/infra/server"
	"github.com/Biniszer/clockwise/services/organization/gen/api"
	"github.com/Biniszer/clockwise/services/organization/internal/store"
)

var accessPath = regexp.MustCompile(`^/v1/((roles|role-assignments|assignment-audit|access-requests|devices|pairings|accounts)(/|$)|persons/[^/]+/(account|activation-code)(/|$))`)

func AccessPath(path string) bool { return accessPath.MatchString(path) }

type part struct {
	*http.ServeMux
	access bool
}

func (p part) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	if _, path, _ := strings.Cut(pattern, " "); AccessPath(path) == p.access {
		p.ServeMux.HandleFunc(pattern, handler)
	}
}

func NewRouter(pool *pgxpool.Pool, s *store.Store, authenticator *auth.Authenticator) http.Handler {
	return router("organization", pool, API{store: s}, authenticator, false)
}

func NewAccessRouter(pool *pgxpool.Pool, s *store.Store, authenticator *auth.Authenticator, pairing Pairing) http.Handler {
	return router("organization-access", pool, API{store: s, pairing: pairing, limiter: &limiter{}}, authenticator, true)
}

func router(name string, pool *pgxpool.Pool, a API, authenticator *auth.Authenticator, access bool) http.Handler {
	mux := http.NewServeMux()
	a.replay = mux
	health.Register(mux, map[string]health.Check{
		"database": func(ctx context.Context) error {
			_, err := pool.Exec(ctx, "SELECT 1")
			return err
		},
	})
	middlewares := []api.MiddlewareFunc{authenticated(authenticator)}
	if access {
		middlewares = append([]api.MiddlewareFunc{recorded}, middlewares...)
	}
	api.HandlerWithOptions(a, api.StdHTTPServerOptions{
		BaseRouter:       part{mux, access},
		Middlewares:      middlewares,
		ErrorHandlerFunc: badRequest,
	})
	return otelhttp.NewHandler(server.Recover(mux), name,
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
			if replayed(r) || r.Method == http.MethodPost && r.URL.Path == "/v1/pairings" {
				next.ServeHTTP(w, r)
				return
			}
			guarded.ServeHTTP(w, r)
		})
	}
}
