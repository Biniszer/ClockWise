// Package health serves /livez and /readyz (D-033, D-035). Neither is exposed by the gateway.
package health

import (
	"context"
	"encoding/json"
	"net/http"
	"time"
)

// Check reports why a dependency is not ready; nil means ready.
type Check func(ctx context.Context) error

const checkTimeout = time.Second

// Register adds /livez and /readyz to mux. Every check gets its own one-second budget.
func Register(mux *http.ServeMux, checks map[string]Check) {
	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		failed := map[string]string{}
		for name, check := range checks {
			ctx, cancel := context.WithTimeout(r.Context(), checkTimeout)
			if err := check(ctx); err != nil {
				failed[name] = err.Error()
			}
			cancel()
		}
		if len(failed) > 0 {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "unavailable", "checks": failed})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
	})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body) // client gone; nothing left to do
}
