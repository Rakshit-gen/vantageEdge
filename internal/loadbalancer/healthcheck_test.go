package loadbalancer

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/vantageedge/backend/internal/models"
	"github.com/vantageedge/backend/pkg/logger"
)

func TestHealthCheckURL(t *testing.T) {
	for _, tt := range []struct{ url, path, want string }{
		{"https://api.example.com", "/health", "https://api.example.com/health"},
		{"https://api.example.com/", "/health", "https://api.example.com/health"},
		{"https://api.example.com/", "health", "https://api.example.com/health"},
	} {
		if got := healthCheckURL(&models.Origin{URL: tt.url, HealthCheckPath: tt.path}); got != tt.want {
			t.Errorf("healthCheckURL(%q, %q) = %q, want %q", tt.url, tt.path, got, tt.want)
		}
	}
}

func TestMonitorFollowsUpdatedOriginConfig(t *testing.T) {
	var badHits, goodHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/new-health" {
			goodHits.Add(1)
			return
		}
		badHits.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	hc := NewHealthChecker(logger.New("error", "json"), 10*time.Millisecond)
	defer hc.Stop()
	id := uuid.New()
	hc.EnsureMonitored([]*models.Origin{{ID: id, URL: srv.URL, HealthCheckPath: "/old-health"}})
	hc.EnsureMonitored([]*models.Origin{{ID: id, URL: srv.URL, HealthCheckPath: "/new-health"}})

	deadline := time.Now().Add(2 * time.Second)
	for !hc.IsHealthy(id.String()) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !hc.IsHealthy(id.String()) || goodHits.Load() == 0 {
		t.Fatalf("probe never moved to the updated health path (good=%d bad=%d)", goodHits.Load(), badHits.Load())
	}
}

func TestIntervalFor(t *testing.T) {
	hc := NewHealthChecker(logger.New("error", "json"), time.Minute)
	defer hc.Stop()
	if got := hc.intervalFor(&models.Origin{HealthCheckInterval: 5}); got != 5*time.Second {
		t.Errorf("origin interval 5 -> %v, want 5s", got)
	}
	if got := hc.intervalFor(&models.Origin{}); got != time.Minute {
		t.Errorf("unset interval -> %v, want the 1m default", got)
	}
}

func TestMonitorStopsForUnusedOrigin(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()

	hc := NewHealthChecker(logger.New("error", "json"), 5*time.Millisecond)
	defer hc.Stop()
	hc.idleAfter = 20 * time.Millisecond
	id := uuid.New()
	hc.EnsureMonitored([]*models.Origin{{ID: id, URL: srv.URL, HealthCheckPath: "/h"}})

	time.Sleep(100 * time.Millisecond)
	hc.mu.RLock()
	still := hc.monitored[id.String()]
	hc.mu.RUnlock()
	if still {
		t.Fatal("origin is still monitored after going unused past idleAfter")
	}
	settled := hits.Load()
	time.Sleep(50 * time.Millisecond)
	if hits.Load() != settled {
		t.Fatal("probes continued after the monitor should have exited")
	}
}
