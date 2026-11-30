package router

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/vantageedge/backend/internal/gateway/middleware"
	"github.com/vantageedge/backend/internal/models"
	"github.com/vantageedge/backend/internal/observability"
	"github.com/vantageedge/backend/internal/ratelimit"
	"github.com/vantageedge/backend/internal/ratelimit/tokenbucket"
	"github.com/vantageedge/backend/pkg/config"
)

type unavailableQuota struct{}

func (unavailableQuota) Allow(ctx context.Context, _ string, _ float64, _ int) (ratelimit.Result, error) {
	return ratelimit.Result{}, errors.New("redis unavailable")
}

func TestRateLimitDependencyFailure(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	tenant := uuid.New()
	for _, tc := range []struct {
		name, env, mode, identity string
		want                      []int
	}{
		{"production default", "production", "", "public", []int{503}},
		{"development default", "development", "", "public", []int{0}},
		{"explicit fail open", "production", "open", "public", []int{0}},
		{"protected route always closed", "production", "open", "jwt", []int{503}},
		{"local pool independent of caller key", "production", "local", "public", []int{0, 503}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := &Gateway{
				config:        &config.Config{App: config.AppConfig{Env: tc.env}, RateLimit: config.RateLimitConfig{FailureMode: tc.mode}},
				metrics:       observability.NewMetrics("test_quota"),
				quotaFallback: tokenbucket.NewTokenBucket(1, 0.01),
				limiter:       unavailableQuota{},
			}
			for _, want := range tc.want {
				route := &models.Route{ID: uuid.New(), RateLimitRequestsPerSecond: 20, RateLimitBurst: 20}
				got, _ := g.checkRateLimit(request.Context(), request, route, tenant, middleware.Identity{Method: tc.identity})
				if got != want {
					t.Fatalf("quota result = %d, want %d", got, want)
				}
			}
		})
	}
}
