package loadbalancer

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/vantageedge/backend/internal/egress"
	"github.com/vantageedge/backend/internal/models"
	"github.com/vantageedge/backend/pkg/logger"
)

const maxMonitoredOrigins = 4096

type HealthChecker struct {
	mu             sync.RWMutex
	logger         *logger.Logger
	client         *http.Client
	checkInterval  time.Duration
	checkTimeout   time.Duration
	healthStatuses map[string]bool           // origin_id -> is_healthy
	monitored      map[string]bool           // origin_id -> a monitoring goroutine already exists for it
	latest         map[string]*models.Origin // origin_id -> newest config seen by EnsureMonitored
	lastSeen       map[string]time.Time      // origin_id -> last EnsureMonitored call that included it
	idleAfter      time.Duration             // stop monitoring an origin no request has used for this long
	ctx            context.Context
	stop           context.CancelFunc
}

func NewHealthChecker(log *logger.Logger, interval time.Duration) *HealthChecker {
	return NewHealthCheckerWithPolicy(log, interval, nil)
}

func NewHealthCheckerWithPolicy(log *logger.Logger, interval time.Duration, policy *egress.Policy) *HealthChecker {
	client := &http.Client{Timeout: 5 * time.Second}
	if policy != nil {
		transport := &http.Transport{
			ForceAttemptHTTP2: true, MaxIdleConns: 100, MaxIdleConnsPerHost: 2,
			IdleConnTimeout: 90 * time.Second, TLSHandshakeTimeout: 5 * time.Second,
		}
		client.Transport = policy.Transport(transport)
		client.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
	}

	ctx, stop := context.WithCancel(context.Background())
	return &HealthChecker{
		logger:         log,
		checkInterval:  interval,
		checkTimeout:   5 * time.Second,
		healthStatuses: make(map[string]bool),
		monitored:      make(map[string]bool),
		latest:         make(map[string]*models.Origin),
		lastSeen:       make(map[string]time.Time),
		idleAfter:      30 * time.Minute,
		ctx:            ctx,
		stop:           stop,
		client:         client,
	}
}

// Start begins periodic health checks for a fixed, known-in-advance set of
// origins. Kept for callers that already have the full origin set
// up front; the gateway (which only learns about origins lazily, as
// tenants send traffic) uses EnsureMonitored instead.
func (hc *HealthChecker) Start(origins []*models.Origin) {
	go hc.runHealthChecks(origins)
}

// EnsureMonitored idempotently starts a background monitoring goroutine
// for each origin in origins that isn't already being checked. Safe to
// call repeatedly (e.g. once per gateway request that touches a route's
// origin pool) with overlapping origin sets — an origin shared by multiple
// routes gets exactly one monitoring goroutine, not one per route.
func (hc *HealthChecker) EnsureMonitored(origins []*models.Origin) {
	hc.mu.Lock()
	if hc.ctx.Err() != nil {
		hc.mu.Unlock()
		return
	}
	var toStart []*models.Origin
	for _, origin := range origins {
		id := origin.ID.String()
		if !hc.monitored[id] && (origin.HealthCheckPath == "" || len(hc.monitored) >= maxMonitoredOrigins) {
			continue
		}
		if previous := hc.latest[id]; previous != nil && !sameProbe(previous, origin) {
			delete(hc.healthStatuses, id)
		}
		hc.latest[id] = origin
		hc.lastSeen[id] = time.Now()
		if !hc.monitored[id] {
			hc.monitored[id] = true
			toStart = append(toStart, origin)
		}
	}
	hc.mu.Unlock()

	for _, origin := range toStart {
		go hc.monitorOrigin(origin.ID.String())
	}
}

// monitorOrigin checks one origin immediately, then again after each
// interval, until Stop is called. It re-reads the origin's config each time:
// an operator who fixes an origin's URL, health path or interval shouldn't
// have to restart the gateway before the probe follows.
func (hc *HealthChecker) monitorOrigin(id string) {
	for {
		// An origin that was deleted, or moved out of every route's pool,
		// stops showing up in EnsureMonitored. Without this its goroutine
		// kept probing it for the life of the process.
		hc.mu.Lock()
		origin := hc.latest[id]
		if time.Since(hc.lastSeen[id]) > hc.idleAfter {
			delete(hc.monitored, id)
			delete(hc.latest, id)
			delete(hc.lastSeen, id)
			delete(hc.healthStatuses, id)
			hc.mu.Unlock()
			return
		}
		hc.mu.Unlock()
		hc.checkOriginHealth(origin, true)

		timer := time.NewTimer(hc.intervalFor(origin))
		select {
		case <-hc.ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// intervalFor is the origin's own health_check_interval (seconds) when set,
// otherwise the gateway-wide default.
func (hc *HealthChecker) intervalFor(origin *models.Origin) time.Duration {
	if origin.HealthCheckInterval > 0 {
		return time.Duration(origin.HealthCheckInterval) * time.Second
	}
	return hc.checkInterval
}

// Stop stops the health checker
func (hc *HealthChecker) Stop() {
	hc.stop()
	hc.client.CloseIdleConnections()
}

// IsHealthy checks if an origin is currently healthy
func (hc *HealthChecker) IsHealthy(originID string) bool {
	hc.mu.RLock()
	defer hc.mu.RUnlock()
	status, exists := hc.healthStatuses[originID]
	return exists && status
}

// CheckHealth performs a single health check on an origin
func (hc *HealthChecker) CheckHealth(ctx context.Context, origin *models.Origin) bool {
	if origin.HealthCheckPath == "" {
		return true // No health check configured
	}

	url := healthCheckURL(origin)
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		hc.logger.Error().Err(err).Str("origin_id", origin.ID.String()).Msg("Failed to create health check request")
		return false
	}

	resp, err := hc.client.Do(req)
	if err != nil {
		hc.logger.Warn().Err(err).Str("origin_id", origin.ID.String()).Msg("Health check failed")
		return false
	}
	defer resp.Body.Close()
	// Drain (a bounded amount of) the body so the connection goes back to
	// the pool; closing it unread makes every probe open a new connection.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))

	isHealthy := resp.StatusCode >= 200 && resp.StatusCode < 300
	return isHealthy
}

// healthCheckURL joins the origin URL and health path with exactly one
// slash, the same way the proxy builds request URLs, so an origin saved as
// "https://api.example.com/" with path "/health" isn't probed at "//health".
func healthCheckURL(origin *models.Origin) string {
	return strings.TrimRight(origin.URL, "/") + "/" + strings.TrimLeft(origin.HealthCheckPath, "/")
}

// runHealthChecks periodically checks the health of origins
func (hc *HealthChecker) runHealthChecks(origins []*models.Origin) {
	ticker := time.NewTicker(hc.checkInterval)
	defer ticker.Stop()

	// Run initial checks
	for _, origin := range origins {
		hc.checkOriginHealth(origin, false)
	}

	for {
		select {
		case <-hc.ctx.Done():
			return
		case <-ticker.C:
			for _, origin := range origins {
				hc.checkOriginHealth(origin, false)
			}
		}
	}
}

// checkOriginHealth checks health of a single origin and updates status
func sameProbe(a, b *models.Origin) bool {
	return b != nil && a.URL == b.URL && a.HealthCheckPath == b.HealthCheckPath
}

func (hc *HealthChecker) checkOriginHealth(origin *models.Origin, monitored bool) {
	if hc.ctx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(hc.ctx, hc.checkTimeout)
	defer cancel()

	isHealthy := hc.CheckHealth(ctx, origin)

	hc.mu.Lock()
	defer hc.mu.Unlock()

	id := origin.ID.String()
	if hc.ctx.Err() != nil || (monitored && !sameProbe(origin, hc.latest[id])) {
		return
	}
	oldStatus := hc.healthStatuses[id]
	hc.healthStatuses[id] = isHealthy

	if oldStatus != isHealthy {
		if isHealthy {
			hc.logger.Info().Str("origin_id", origin.ID.String()).Msg("Origin became healthy")
		} else {
			hc.logger.Warn().Str("origin_id", origin.ID.String()).Msg("Origin became unhealthy")
		}
	}
}

// GetHealthyOrigins returns only healthy origins from the list
func (hc *HealthChecker) GetHealthyOrigins(origins []*models.Origin) []*models.Origin {
	hc.mu.RLock()
	defer hc.mu.RUnlock()

	var healthy []*models.Origin
	for _, origin := range origins {
		if hc.healthStatuses[origin.ID.String()] || origin.HealthCheckPath == "" {
			healthy = append(healthy, origin)
		}
	}

	if len(healthy) == 0 {
		return origins // Return all if none are healthy
	}

	return healthy
}
