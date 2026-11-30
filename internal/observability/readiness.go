package observability

import (
	"context"
	"net/http"
	"time"
)

// Readiness reports dependencies under one deadline. It intentionally leaves
// the process liveness endpoint independent of downstream availability.
func Readiness(lifecycle context.Context, checks ...func(context.Context) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if lifecycle.Err() != nil {
			http.Error(w, "draining", http.StatusServiceUnavailable)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), time.Second)
		defer cancel()
		for _, check := range checks {
			if err := check(ctx); err != nil {
				http.Error(w, "dependency unavailable", http.StatusServiceUnavailable)
				return
			}
		}
		w.WriteHeader(http.StatusOK)
	}
}
