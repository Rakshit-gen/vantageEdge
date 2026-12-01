package observability

import (
	"context"
	"net/http"
	"sync/atomic"
	"time"
)

// ReadinessCheck reports state changes without logging dependency credentials or returning details to callers.
func ReadinessCheck(name string, check func(context.Context) error, report func(string, bool)) func(context.Context) error {
	var failed atomic.Bool
	return func(ctx context.Context) error {
		err := check(ctx)
		if ctx.Err() == context.Canceled {
			return err
		}
		unavailable := err != nil
		if failed.Swap(unavailable) != unavailable {
			report(name, unavailable)
		}
		return err
	}
}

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
