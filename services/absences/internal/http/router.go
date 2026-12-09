package http

import (
	"net/http"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"github.com/Biniszer/clockwise/libs/go/infra/auth"
	"github.com/Biniszer/clockwise/libs/go/infra/health"
	"github.com/Biniszer/clockwise/libs/go/infra/push"
	"github.com/Biniszer/clockwise/libs/go/infra/server"
	"github.com/Biniszer/clockwise/services/absences/gen/api"
	"github.com/Biniszer/clockwise/services/absences/internal/store"
)

func NewRouter(s *store.Store, checks map[string]health.Check, person *auth.Authenticator, hub *push.Hub) http.Handler {
	mux := http.NewServeMux()
	health.Register(mux, checks)
	api.HandlerWithOptions(API{store: s, hub: hub}, api.StdHTTPServerOptions{
		BaseRouter:       mux,
		Middlewares:      []api.MiddlewareFunc{person.Middleware},
		ErrorHandlerFunc: badRequest,
	})
	return otelhttp.NewHandler(server.Recover(mux), "absences",
		otelhttp.WithSpanNameFormatter(func(_ string, r *http.Request) string {
			if r.Pattern != "" {
				return r.Pattern
			}
			return r.Method
		}))
}
