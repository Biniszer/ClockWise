package http

import (
	"net/http"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"github.com/Biniszer/clockwise/libs/go/infra/health"
	"github.com/Biniszer/clockwise/libs/go/infra/server"
)

func NewRouter(checks map[string]health.Check) http.Handler {
	mux := http.NewServeMux()
	health.Register(mux, checks)
	return otelhttp.NewHandler(server.Recover(mux), "reports",
		otelhttp.WithSpanNameFormatter(func(_ string, r *http.Request) string {
			if r.Pattern != "" {
				return r.Pattern
			}
			return r.Method
		}))
}
