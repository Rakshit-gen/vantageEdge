// Package router implements the gateway's request pipeline.
//
// The previous implementation only extracted the tenant from the
// subdomain, looked up a route via a broken SQL query (see match.go's doc
// comment), and handed the request to a bare
// httputil.NewSingleHostReverseProxy — auth, rate limiting, and caching
// were all implemented elsewhere in the codebase but never called from
// here, and there was no panic recovery, so a single bad request (e.g. a
// nil origin, a malformed header) would crash the entire process for every
// tenant. This version wires the full pipeline together: tenant resolution
// -> route match -> auth -> rate limit -> cache -> proxy -> log/metrics,
// with panic recovery around every request.
package router

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/vantageedge/backend/internal/auth"
	"github.com/vantageedge/backend/internal/gateway/ingress"
	"github.com/vantageedge/backend/internal/gateway/middleware"
	"github.com/vantageedge/backend/internal/gateway/proxy"
	"github.com/vantageedge/backend/internal/loadbalancer"
	"github.com/vantageedge/backend/internal/models"
	"github.com/vantageedge/backend/internal/observability"
	"github.com/vantageedge/backend/internal/ratelimit"
	"github.com/vantageedge/backend/internal/ratelimit/tokenbucket"
	"github.com/vantageedge/backend/internal/repository"
	"github.com/vantageedge/backend/pkg/config"
	"github.com/vantageedge/backend/pkg/logger"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

type Gateway struct {
	config *config.Config
	// repos is retained only for the request-log write path (an
	// analytics write, not part of serving a request) — everything the
	// gateway needs to *serve* a request (tenant/route/origin config)
	// comes from configCache/the control plane's gRPC ConfigService now,
	// not direct Postgres reads.
	repos  *repository.Repository
	logger *logger.Logger

	ingressPolicy   *ingress.Policy
	shutdownContext context.Context
	configCache     *ConfigCache
	authenticator   *middleware.Authenticator
	limiter         ratelimit.Limiter
	quotaFallback   *tokenbucket.TokenBucket
	cache           *middleware.ResponseCache
	proxy           *proxy.ReverseProxy
	metrics         *observability.Metrics
	healthChecker   *loadbalancer.HealthChecker

	logMu           sync.Mutex
	logQueue        []models.RequestLog
	logScheduled    bool
	logDrainContext context.Context
	logDrained      chan struct{}
	handler         http.Handler
	logsDropped     atomic.Int64
}

// Deps bundles everything the gateway needs beyond config/repos/logger, so
// New's signature stays manageable as the pipeline grows.
type Deps struct {
	ShutdownContext context.Context
	Ingress         *ingress.Policy
	ConfigCache     *ConfigCache
	Authenticator   *middleware.Authenticator
	Limiter         ratelimit.Limiter
	Cache           *middleware.ResponseCache
	Proxy           *proxy.ReverseProxy
	Metrics         *observability.Metrics
	HealthChecker   *loadbalancer.HealthChecker
}

func New(cfg *config.Config, repos *repository.Repository, deps Deps, log *logger.Logger) *Gateway {
	g := &Gateway{
		config:          cfg,
		repos:           repos,
		logger:          log,
		ingressPolicy:   deps.Ingress,
		shutdownContext: deps.ShutdownContext,
		configCache:     deps.ConfigCache,
		authenticator:   deps.Authenticator,
		limiter:         deps.Limiter,
		cache:           deps.Cache,
		proxy:           deps.Proxy,
		metrics:         deps.Metrics,
		healthChecker:   deps.HealthChecker,
	}

	if g.metrics != nil {
		g.metrics.RegisterRequestLogDrops(g.logsDropped.Load)
	}

	if cfg.RateLimit.FailureMode == "local" {
		g.quotaFallback = tokenbucket.NewTokenBucket(float64(cfg.RateLimit.FallbackBurst), float64(cfg.RateLimit.FallbackRPS))
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("OK"))
	})
	mux.HandleFunc("/", g.handleRequest)

	var handler http.Handler = mux
	if deps.Ingress != nil {
		handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !ingress.ValidatePath(r) {
				http.Error(w, "Invalid request path", http.StatusBadRequest)
				return
			}
			mux.ServeHTTP(w, r)
		})
	}
	g.handler = recoverMiddleware(log)(handler)
	return g
}

func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.handler.ServeHTTP(w, r)
}

// DrainRequestLogs stops accepting telemetry and waits for the current writer.
func (g *Gateway) DrainRequestLogs(ctx context.Context) error {
	g.logMu.Lock()
	if g.logDrained == nil {
		g.logDrainContext = ctx
		g.logDrained = make(chan struct{})
		if !g.logScheduled {
			close(g.logDrained)
		}
	}
	done := g.logDrained
	g.logMu.Unlock()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// recoverMiddleware ensures a panic in any single request (nil pointer,
// bad type assertion, etc.) returns a 500 to that one caller instead of
// crashing the process and dropping every in-flight request across every
// tenant.
func recoverMiddleware(log *logger.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				if err := recover(); err != nil {
					if err == http.ErrAbortHandler {
						panic(err)
					}
					log.Error().
						Interface("panic", err).
						Str("path", r.URL.Path).
						Str("method", r.Method).
						Msg("Recovered from panic in gateway request handler")
					http.Error(w, "Internal server error", http.StatusInternalServerError)
				}
			}()
			next.ServeHTTP(w, r)
		})
	}
}

func (g *Gateway) handleRequest(w http.ResponseWriter, r *http.Request) {
	start := time.Now()

	// The span's context replaces the request's context for the rest of
	// this handler (including the call into ProxyRequest), so the trace
	// context propagates into the headers sent to the origin — Jaeger was
	// previously receiving nothing at all from this process.
	ctx, span := observability.Tracer("vantageedge/gateway").Start(r.Context(), "gateway.request",
		trace.WithAttributes(attribute.String("http.method", r.Method), attribute.String("http.path", r.URL.Path)))
	defer span.End()
	r = r.WithContext(ctx)

	var subdomain string
	var err error
	if g.ingressPolicy != nil {
		subdomain, err = g.ingressPolicy.Tenant(r)
		r = g.ingressPolicy.WithIdentity(r)
	} else {
		subdomain, err = resolveSubdomain(r)
	}
	if err != nil {
		g.logger.Warn().Err(err).Str("host", r.Host).Msg("Failed to resolve tenant")
		http.Error(w, "Unknown tenant", http.StatusNotFound)
		span.SetStatus(codes.Error, "unknown tenant")
		return
	}

	route, pool, tenantID, err := g.configCache.Match(ctx, subdomain, r.URL.Path, r.Method)
	if err != nil {
		span.SetAttributes(attribute.String("tenant.id", tenantID.String()))
		status, msg := matchErrorStatus(err)
		if status == http.StatusServiceUnavailable {
			g.logger.Error().Err(err).Msg("Failed to fetch tenant config from control plane")
		}
		http.Error(w, msg, status)
		g.logRequest(tenantID, nil, r, status, time.Since(start), false, false, "")
		span.SetStatus(codes.Error, err.Error())
		return
	}
	span.SetAttributes(attribute.String("tenant.id", tenantID.String()),
		attribute.String("route.id", route.ID.String()), attribute.String("route.name", route.Name))

	identity, err := g.authenticator.Authenticate(ctx, r, route, tenantID)
	if err != nil {
		g.logger.Debug().Err(err).Str("route_id", route.ID.String()).Msg("Authentication failed")
		status := http.StatusUnauthorized
		switch {
		case errors.Is(err, auth.ErrUnavailable):
			status = http.StatusServiceUnavailable
		case errors.Is(err, middleware.ErrScopeDenied):
			status = http.StatusForbidden
		default:
			w.Header().Set("WWW-Authenticate", "Bearer")
		}
		http.Error(w, http.StatusText(status), status)
		g.observe(tenantID, route, r, status, time.Since(start))
		g.logRequest(tenantID, &route.ID, r, status, time.Since(start), false, false, "")
		return
	}

	if route.RateLimitEnabled {
		quotaStatus, retryAfter := g.checkRateLimit(ctx, r, route, tenantID, *identity)
		if quotaStatus == http.StatusServiceUnavailable {
			http.Error(w, "Quota service unavailable", quotaStatus)
			g.observe(tenantID, route, r, quotaStatus, time.Since(start))
			g.logRequest(tenantID, &route.ID, r, quotaStatus, time.Since(start), false, false, identity.Method)
			return
		}
		if quotaStatus == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", fmt.Sprintf("%d", int(retryAfter.Seconds())+1))
			http.Error(w, "Rate limit exceeded", http.StatusTooManyRequests)
			g.metrics.RateLimited.WithLabelValues(tenantID.String(), route.ID.String()).Inc()
			g.observe(tenantID, route, r, http.StatusTooManyRequests, time.Since(start))
			g.logRequest(tenantID, &route.ID, r, http.StatusTooManyRequests, time.Since(start), false, true, identity.Method)
			return
		}
	}

	cacheable := route.CacheEnabled && g.cache != nil && !proxy.IsWebSocket(r) && !proxy.RequestsEventStream(r) && cacheableRequest(r, identity.Method)
	var cacheKey string
	if cacheable {
		cacheKey = middleware.BuildCacheKey(tenantID.String(), route.ID.String(), fmt.Sprintf("%d:%s", route.ConfigRevision, r.Host),
			"path+query", r.URL.EscapedPath(), r.URL.RawQuery)
		cached, hit := g.cache.Get(ctx, cacheKey)
		if !hit {
			finish, ready := g.cache.BeginFill(cacheKey)
			if finish != nil {
				defer finish()
				// A preceding fill may have finished between lookup and admission.
				cached, hit = g.cache.Get(ctx, cacheKey)
			}
			if ready != nil {
				select {
				case <-ready:
					cached, hit = g.cache.Get(ctx, cacheKey)
				case <-ctx.Done():
					return
				}
			}
		}
		if hit {
			g.writeCachedResponse(w, r.Method, cached)
			g.metrics.CacheResults.WithLabelValues(tenantID.String(), route.ID.String(), "hit").Inc()
			g.observe(tenantID, route, r, cached.StatusCode, time.Since(start))
			g.logRequest(tenantID, &route.ID, r, cached.StatusCode, time.Since(start), true, false, identity.Method)
			return
		}
		g.metrics.CacheResults.WithLabelValues(tenantID.String(), route.ID.String(), "miss").Inc()
	}

	if len(pool) == 0 {
		g.logger.Error().Str("route_id", route.ID.String()).Msg("No origins configured for route")
		http.Error(w, "Service unavailable", http.StatusServiceUnavailable)
		g.observe(tenantID, route, r, http.StatusServiceUnavailable, time.Since(start))
		g.logRequest(tenantID, &route.ID, r, http.StatusServiceUnavailable, time.Since(start), false, false, identity.Method)
		return
	}
	// Start (idempotently) monitoring every origin in this pool, and
	// restrict selection to currently-healthy ones — GetHealthyOrigins
	// falls back to the full pool if none are known-healthy yet (e.g.
	// right after the first request touches a new origin), so this never
	// blocks traffic on the very first health check completing.
	g.healthChecker.EnsureMonitored(pool)
	healthyPool := g.healthChecker.GetHealthyOrigins(pool)

	statusCode := g.proxyToOrigin(w, r, route, healthyPool, cacheable, cacheKey, tenantID)

	duration := time.Since(start)
	g.observe(tenantID, route, r, statusCode, duration)
	g.logRequest(tenantID, &route.ID, r, statusCode, duration, false, false, identity.Method)

	span.SetAttributes(attribute.Int("http.status_code", statusCode))
	if statusCode >= 500 {
		span.SetStatus(codes.Error, fmt.Sprintf("origin returned %d", statusCode))
	}
}

// observe records a finished request in the requests_total and duration
// metrics. Every path that answers a matched route goes through here, so
// cache hits, 401s and 429s are counted along with proxied requests.
func (g *Gateway) observe(tenantID uuid.UUID, route *models.Route, r *http.Request, status int, d time.Duration) {
	g.metrics.RequestsTotal.WithLabelValues(tenantID.String(), route.ID.String(), r.Method, strconv.Itoa(status)).Inc()
	g.metrics.RequestDuration.WithLabelValues(tenantID.String(), route.ID.String()).Observe(d.Seconds())
}

// matchErrorStatus maps a ConfigCache.Match error to the response sent to
// the caller. The request log records the same status, so suspended tenants
// and control-plane outages don't show up in analytics as 404s.
func matchErrorStatus(err error) (int, string) {
	switch {
	case errors.Is(err, ErrTenantNotFound):
		return http.StatusNotFound, "Unknown tenant"
	case errors.Is(err, ErrTenantSuspended):
		return http.StatusForbidden, "Tenant suspended"
	case errors.Is(err, ErrNoMatchingRoute):
		return http.StatusNotFound, "Route not found"
	default:
		return http.StatusServiceUnavailable, "Service unavailable"
	}
}

func canRetryOrigin(r *http.Request) bool {
	return (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
		(r.Body == nil || r.Body == http.NoBody)
}

// proxyToOrigin load-balances across pool according to route.LoadBalancing
// ("weighted" default, "round_robin", "least_conn", "ip_hash"). Each retry
// attempt re-selects from the pool rather than hammering the same origin
// again, so a transient failure on one origin fails over to another
// healthy pool member when one exists.
func (g *Gateway) proxyToOrigin(w http.ResponseWriter, r *http.Request, route *models.Route, pool []*models.Origin, cacheable bool, cacheKey string, tenantID uuid.UUID) int {
	attempts := min(max(route.RetryAttempts, 0), 3) + 1
	// Only GET/HEAD are safe to retry: retrying a non-idempotent request
	// (POST/PUT/DELETE) after a network error risks double-applying it at
	// the origin.
	if !canRetryOrigin(r) {
		attempts = 1
	}

	ctx, cancelBudget := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancelBudget()

	var rewrite *proxy.PathRewrite
	if route.CompiledPathRewrite != nil {
		rewrite = &proxy.PathRewrite{Pattern: route.CompiledPathRewrite, Target: *route.PathRewriteTarget}
	}

	if proxy.IsWebSocket(r) || proxy.RequestsEventStream(r) {
		origin, err := loadbalancer.Select(route.LoadBalancing, route.ID, clientIP(r), pool)
		if err != nil {
			http.Error(w, "No origin available", http.StatusBadGateway)
			return http.StatusBadGateway
		}
		streamCtx, cancel := context.WithTimeout(r.Context(), time.Hour)
		defer cancel()
		if g.shutdownContext != nil {
			stop := context.AfterFunc(g.shutdownContext, cancel)
			defer stop()
		}
		if !proxy.IsWebSocket(r) {
			controller := http.NewResponseController(w)
			deadline, _ := streamCtx.Deadline()
			if controller.SetWriteDeadline(deadline) == nil {
				done := make(chan struct{})
				stop := context.AfterFunc(streamCtx, func() {
					defer close(done)
					_ = controller.SetWriteDeadline(time.Now())
				})
				defer func() {
					if !stop() {
						<-done
					}
					_ = controller.SetWriteDeadline(time.Time{})
				}()
			}
		}
		loadbalancer.AddConn(origin.ID)
		defer loadbalancer.DoneConn(origin.ID)
		return g.proxy.ServeStream(w, r.WithContext(streamCtx), origin, rewrite)
	}

	var lastErr error
	var lastOrigin *models.Origin
	tried := make(map[uuid.UUID]bool, len(pool))
	for attempt := 0; attempt < attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			lastErr = err
			break
		}
		// Retry on a different origin than the ones already tried, so a
		// failover actually moves off the bad origin. Fall back to the
		// full pool once every member has failed (better to retry than
		// give up while attempts remain).
		candidates := pool
		if len(tried) > 0 {
			candidates = candidates[:0:0]
			for _, o := range pool {
				if !tried[o.ID] {
					candidates = append(candidates, o)
				}
			}
			if len(candidates) == 0 {
				candidates = pool
			}
		}

		origin, err := loadbalancer.Select(route.LoadBalancing, route.ID, clientIP(r), candidates)
		if err != nil {
			lastErr = err
			break
		}
		lastOrigin = origin
		tried[origin.ID] = true

		timeout := time.Duration(route.TimeoutSeconds) * time.Second
		if timeout <= 0 {
			timeout = time.Duration(origin.TimeoutSeconds) * time.Second
		}

		loadbalancer.AddConn(origin.ID)
		requested := time.Now()
		resp, cancel, err := g.proxy.ProxyRequest(ctx, r, origin, rewrite, timeout)
		if err != nil {
			loadbalancer.DoneConn(origin.ID)
			lastErr = err
			continue
		}

		received := time.Now()
		if cacheable && shouldStore(r.Method, resp) {
			err = g.writeAndCacheResponse(w, resp, route, cacheKey, requested, received)
		} else {
			err = g.proxy.WriteResponse(w, resp)
		}
		cancel()
		loadbalancer.DoneConn(origin.ID)
		if err != nil {
			g.metrics.OriginErrors.WithLabelValues(tenantID.String(), origin.ID.String()).Inc()
			g.logger.Warn().Err(err).Str("origin_id", origin.ID.String()).Msg("Origin response copy failed")
			panic(http.ErrAbortHandler)
		}
		return resp.StatusCode
	}

	logEvent := g.logger.Error().Err(lastErr)
	if lastOrigin != nil {
		logEvent = logEvent.Str("origin_id", lastOrigin.ID.String())
		g.metrics.OriginErrors.WithLabelValues(tenantID.String(), lastOrigin.ID.String()).Inc()
	}
	logEvent.Msg("Failed to reach origin")
	http.Error(w, "Bad gateway", http.StatusBadGateway)
	return http.StatusBadGateway
}

func (g *Gateway) writeAndCacheResponse(w http.ResponseWriter, resp *http.Response, route *models.Route, cacheKey string, requested, received time.Time) error {
	freshness, initialAge := cacheFreshness(resp.Header, time.Duration(route.CacheTTLSeconds)*time.Second, requested, received)
	if freshness <= 0 || resp.ContentLength > maxCacheableBodyBytes {
		return g.proxy.WriteResponse(w, resp)
	}

	// Read at most one byte past the cache cap. A body larger than that (or
	// an unbounded one that slipped past cacheableResponse) is not cached
	// and is streamed through in full — buffered prefix plus the rest of
	// the wire — so it can never be pulled entirely into memory.
	prefix, err := io.ReadAll(io.LimitReader(resp.Body, maxCacheableBodyBytes+1))
	if err != nil {
		resp.Body.Close()
		return err
	}
	if len(prefix) > maxCacheableBodyBytes {
		resp.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(prefix), resp.Body), resp.Body}
		return g.proxy.WriteResponse(w, resp)
	}
	resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(prefix))

	if ttl := freshness - time.Since(received); ttl > 0 && len(resp.Trailer) == 0 {
		header := proxy.SanitizedResponseHeaders(resp.Header)
		if header.Get("Date") == "" {
			header.Set("Date", received.UTC().Format(http.TimeFormat))
		}
		g.cache.Set(context.Background(), cacheKey, &middleware.CachedResponse{
			StatusCode: resp.StatusCode,
			Header:     header,
			Body:       prefix,
			ReceivedAt: received,
			ExpiresAt:  received.Add(freshness),
			InitialAge: initialAge,
		}, ttl)
	}

	return g.proxy.WriteResponse(w, resp)
}

// shouldStore decides whether an origin response goes into the cache. Only
// GET responses are stored: HEAD shares GET's cache key, and a stored HEAD
// response has an empty body, so the next GET would be served that empty
// body as a HIT. A HEAD can still be answered from a stored GET response.
func shouldStore(method string, resp *http.Response) bool {
	return method == http.MethodGet && resp.StatusCode == http.StatusOK && resp.ContentLength >= 0 && cacheableResponse(resp)
}

// Let the origin handle requests that require variant selection, validation,
// partial responses or identity-specific handling.
func cacheableRequest(r *http.Request, authMethod string) bool {
	if authMethod != "public" || (r.Method != http.MethodGet && r.Method != http.MethodHead) ||
		r.ContentLength != 0 || r.URL.ForceQuery {
		return false
	}
	for _, header := range []string{
		"Authorization", "Proxy-Authorization", "X-API-Key", "Cookie",
		"Range", "If-Range", "If-Match", "If-None-Match",
		"If-Modified-Since", "If-Unmodified-Since", "Cache-Control", "Pragma",
	} {
		if len(r.Header.Values(header)) != 0 {
			return false
		}
	}
	return true
}

// cacheableResponse rejects responses that must not be stored or replayed
// to another caller: anything the origin marked no-store/no-cache/private,
// anything carrying a Set-Cookie, and event streams (which never end).
func cacheableResponse(resp *http.Response) bool {
	if len(resp.Trailer) != 0 || len(resp.Header.Values("Set-Cookie")) != 0 || len(resp.Header.Values("Vary")) != 0 ||
		len(resp.Header.Values("Content-Encoding")) != 0 || resp.Uncompressed {
		return false
	}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		return false
	}
	cc := strings.ToLower(strings.Join(resp.Header.Values("Cache-Control"), ","))
	return !strings.Contains(cc, "no-store") &&
		!strings.Contains(cc, "no-cache") &&
		!strings.Contains(cc, "private")
}

func (g *Gateway) writeCachedResponse(w http.ResponseWriter, method string, cached *middleware.CachedResponse) {
	for k, values := range cached.Header {
		for _, v := range values {
			w.Header().Add(k, v)
		}
	}
	age := cached.InitialAge + max(time.Since(cached.ReceivedAt), 0)
	w.Header().Set("Age", strconv.FormatInt(min(int64(age/time.Second), 1<<31), 10))
	w.Header().Set("X-Cache", "HIT")
	w.WriteHeader(cached.StatusCode)
	if method != http.MethodHead {
		w.Write(cached.Body)
	}
}

func (g *Gateway) checkRateLimit(ctx context.Context, r *http.Request, route *models.Route, tenantID uuid.UUID, identity middleware.Identity) (status int, retryAfter time.Duration) {
	key := g.rateLimitKey(r, route, tenantID, identity)
	rps := float64(route.RateLimitRequestsPerSecond)
	if rps <= 0 {
		rps = float64(g.config.RateLimit.DefaultRPS)
	}
	burst := route.RateLimitBurst
	if burst <= 0 {
		burst = g.config.RateLimit.DefaultBurst
	}

	limitCtx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	result, err := g.limiter.Allow(limitCtx, key, rps, burst)
	if err == nil {
		if !result.Allowed {
			return http.StatusTooManyRequests, result.RetryAfter
		}
		return 0, 0
	}

	mode := g.config.RateLimit.FailureMode
	if mode == "" {
		mode = "open"
		if g.config.App.Env == "production" {
			mode = "closed"
		}
	}
	if g.config.App.Env == "production" && identity.Method != "public" {
		mode = "closed"
	}
	if mode == "open" || (mode == "local" && g.quotaFallback.Allow(1)) {
		g.metrics.QuotaDegraded.WithLabelValues(mode, "admitted").Inc()
		return 0, 0
	}
	g.metrics.QuotaDegraded.WithLabelValues(mode, "rejected").Inc()
	return http.StatusServiceUnavailable, 0
}

func (g *Gateway) rateLimitKey(r *http.Request, route *models.Route, tenantID uuid.UUID, identity middleware.Identity) string {
	switch route.RateLimitKeyStrategy {
	case "tenant":
		return fmt.Sprintf("%s:%s", tenantID, route.ID)
	case "ip":
		return fmt.Sprintf("%s:%s:%s", tenantID, route.ID, clientIP(r))
	default: // "tenant_user" and any unset/unrecognized strategy
		who := identity.CacheIdentityKey()
		if who == "public" {
			who = clientIP(r)
		}
		return fmt.Sprintf("%s:%s:%s", tenantID, route.ID, who)
	}
}

// resolveSubdomain picks the tenant subdomain for a request. An explicit
// X-Tenant-Subdomain header wins — for callers that can't put the tenant
// in the Host, such as a managed platform that terminates every route on
// one hostname, or curl against the raw gateway URL. Otherwise it's the
// first label of the Host. The resolved tenant is still subject to
// per-route auth (middleware.Authenticate rejects a JWT or API key
// belonging to another tenant), so the header can't reach a tenant's
// protected routes.
func resolveSubdomain(r *http.Request) (string, error) {
	// Hostnames are case-insensitive and tenant subdomains are stored in
	// lowercase, so "Acme.example.com" must resolve to the same tenant.
	if s := strings.TrimSpace(r.Header.Get("X-Tenant-Subdomain")); s != "" {
		return strings.ToLower(s), nil
	}
	sub, err := subdomainFromHost(r.Host)
	return strings.ToLower(sub), err
}

func subdomainFromHost(host string) (string, error) {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	parts := strings.Split(host, ".")
	if len(parts) < 2 {
		return "", fmt.Errorf("invalid host format: %s", host)
	}
	return parts[0], nil
}

const (
	maxPendingRequestLogs   = 1024
	requestLogBatchSize     = 128
	requestLogFlushInterval = 100 * time.Millisecond
)

func (g *Gateway) logRequest(tenantID uuid.UUID, routeID *uuid.UUID, r *http.Request, statusCode int, duration time.Duration, cacheHit, rateLimited bool, authMethod string) {
	if tenantID == uuid.Nil {
		return
	}
	g.logMu.Lock()
	defer g.logMu.Unlock()
	if g.logDrained != nil || len(g.logQueue) >= maxPendingRequestLogs {
		g.logsDropped.Add(1)
		return
	}
	entry := models.RequestLog{
		TenantID: tenantID, RouteID: routeID, Method: boundedString(r.Method, 10),
		Path: boundedString(r.URL.Path, 500), StatusCode: statusCode,
		ResponseTimeMs: int(duration.Milliseconds()), CacheHit: cacheHit,
		RateLimited: rateLimited, CreatedAt: time.Now(),
	}
	if authMethod != "" {
		entry.AuthMethod = &authMethod
	}
	g.logQueue = append(g.logQueue, entry)
	if !g.logScheduled {
		g.logScheduled = true
		time.AfterFunc(requestLogFlushInterval, g.flushRequestLogs)
	}
}

func boundedString(value string, limit int) string {
	if len(value) > limit {
		value = value[:limit]
	}
	return strings.Clone(strings.ReplaceAll(strings.ToValidUTF8(value, ""), "\x00", ""))
}

func (g *Gateway) flushRequestLogs() {
	g.logMu.Lock()
	n := min(len(g.logQueue), requestLogBatchSize)
	batch := append([]models.RequestLog(nil), g.logQueue[:n]...)
	copy(g.logQueue, g.logQueue[n:])
	clear(g.logQueue[len(g.logQueue)-n:])
	g.logQueue = g.logQueue[:len(g.logQueue)-n]
	parent := g.logDrainContext
	g.logMu.Unlock()

	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	err := g.repos.Request.CreateBatch(ctx, batch)
	cancel()
	if err != nil {
		g.logsDropped.Add(int64(len(batch)))
		g.logger.Debug().Err(err).Msg("Failed to write request log batch")
	}

	g.logMu.Lock()
	defer g.logMu.Unlock()
	if g.logDrainContext != nil && g.logDrainContext.Err() != nil {
		g.logsDropped.Add(int64(len(g.logQueue)))
		g.logQueue = nil
	}
	if len(g.logQueue) == 0 {
		g.logScheduled = false
		if g.logDrained != nil {
			close(g.logDrained)
		}
		return
	}
	delay := requestLogFlushInterval
	if g.logDrained != nil || len(g.logQueue) >= requestLogBatchSize {
		delay = 0
	}
	time.AfterFunc(delay, g.flushRequestLogs)
}

// maxCacheableBodyBytes caps how large a response body this gateway will
// buffer into memory/Redis for caching. Larger responses are still read
// and forwarded to the client in full; they're just not stored in cache.
const maxCacheableBodyBytes = 2 << 20 // 2MB

func clientIP(r *http.Request) string {
	return ingress.FromRequest(r).IP
}
