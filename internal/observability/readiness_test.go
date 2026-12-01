package observability

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestReadinessSeparatesDependencyFailuresAndDrain(t *testing.T) {
	lifecycle, cancel := context.WithCancel(context.Background())
	defer cancel()
	var depErr error
	calls := 0
	handler := Readiness(lifecycle, func(ctx context.Context) error {
		calls++
		if _, ok := ctx.Deadline(); !ok {
			t.Error("dependency check was not bounded")
		}
		return depErr
	})
	get := func() int {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ready", nil))
		return rec.Code
	}
	if status := get(); status != http.StatusOK {
		t.Fatalf("healthy readiness returned %d", status)
	}
	depErr = errors.New("unavailable")
	if status := get(); status != http.StatusServiceUnavailable {
		t.Fatalf("failed dependency readiness returned %d", status)
	}
	cancel()
	if status := get(); status != http.StatusServiceUnavailable || calls != 2 {
		t.Fatalf("readiness after drain: HTTP %d, %d dependency checks", status, calls)
	}
}

func TestReadinessCheckReportsOnlyDependencyTransitions(t *testing.T) {
	var depErr error
	var transitions []bool
	check := ReadinessCheck("quota_redis", func(context.Context) error {
		return depErr
	}, func(name string, failed bool) {
		if name != "quota_redis" {
			t.Fatalf("unexpected dependency %q", name)
		}
		transitions = append(transitions, failed)
	})
	ctx := context.Background()
	_ = check(ctx)
	depErr = errors.New("unavailable")
	_ = check(ctx)
	_ = check(ctx)
	depErr = nil
	_ = check(ctx)
	if len(transitions) != 2 || !transitions[0] || transitions[1] {
		t.Fatalf("unexpected transitions %v", transitions)
	}
}
