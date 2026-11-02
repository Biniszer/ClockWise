package http

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"github.com/Biniszer/clockwise/libs/go/infra/auth"
	"github.com/Biniszer/clockwise/libs/go/infra/health"
	"github.com/Biniszer/clockwise/libs/go/infra/server"
	"github.com/Biniszer/clockwise/services/attendance/gen/api"
	"github.com/Biniszer/clockwise/services/attendance/internal/store"
)

func DeviceSubject(_ context.Context, subject string) (uuid.UUID, bool, error) {
	id, err := uuid.Parse(subject)
	return id, err == nil, nil
}

func NewRouter(s *store.Store, checks map[string]health.Check, kiosk, person *auth.Authenticator, now func() time.Time) http.Handler {
	mux := http.NewServeMux()
	health.Register(mux, checks)
	api.HandlerWithOptions(API{store: s, now: now}, api.StdHTTPServerOptions{
		BaseRouter:       mux,
		Middlewares:      []api.MiddlewareFunc{byCaller(kiosk, person)},
		ErrorHandlerFunc: badRequest,
	})
	return otelhttp.NewHandler(server.Recover(mux), "attendance",
		otelhttp.WithSpanNameFormatter(func(_ string, r *http.Request) string {
			if r.Pattern != "" {
				return r.Pattern
			}
			return r.Method
		}))
}

func byCaller(kiosk, person *auth.Authenticator) api.MiddlewareFunc {
	return func(next http.Handler) http.Handler {
		devices, people := kiosk.Middleware(next), person.Middleware(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/v1/kiosk/") {
				devices.ServeHTTP(w, r)
				return
			}
			people.ServeHTTP(w, r)
		})
	}
}
