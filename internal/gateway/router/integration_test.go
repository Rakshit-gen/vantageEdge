//go:build integration

// End-to-end test of the full gateway pipeline (tenant resolution -> route
// match -> auth -> rate limit -> cache -> proxy -> origin pool selection)
// against real Postgres and Redis, proving the pieces wired together in
// this pass actually work as a system rather than only in isolation.
//
// Run locally with:
//
//	docker compose up -d postgres redis
//	DB_HOST=localhost DB_PASSWORD=changeme_db_password make migrate-up
//	DB_HOST=localhost DB_PASSWORD=changeme_db_password REDIS_HOST=localhost \
//	  go test -tags=integration ./internal/gateway/router/...
package router

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/vantageedge/backend/internal/auth"
	"github.com/vantageedge/backend/internal/auth/apikey"
	authjwt "github.com/vantageedge/backend/internal/auth/jwt"
	redispkg "github.com/vantageedge/backend/internal/cache/redis"
	"github.com/vantageedge/backend/internal/controlplane/grpcserver"
	"github.com/vantageedge/backend/internal/eventbus"
	"github.com/vantageedge/backend/internal/gateway/configclient"
	"github.com/vantageedge/backend/internal/gateway/ingress"
	"github.com/vantageedge/backend/internal/gateway/middleware"
	"github.com/vantageedge/backend/internal/gateway/proxy"
	"github.com/vantageedge/backend/internal/loadbalancer"
	"github.com/vantageedge/backend/internal/models"
	"github.com/vantageedge/backend/internal/observability"
	"github.com/vantageedge/backend/internal/ratelimit"
	"github.com/vantageedge/backend/internal/repository"
	"github.com/vantageedge/backend/pkg/config"
	"github.com/vantageedge/backend/pkg/database"
	"github.com/vantageedge/backend/pkg/logger"
	"golang.org/x/net/websocket"
	"google.golang.org/grpc"

	"github.com/vantageedge/backend/api/proto/configpb"
)

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// testJWKSServer mirrors internal/auth/jwt's test helper; duplicated
// rather than shared across package boundaries to keep each test package
// self-contained. It's unused by the public-route tests below but wired in
// so the harness is realistic (a jwt_required route would exercise it).
func testJWKSServer(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("failed to generate RSA key: %v", err)
	}
	jwk := map[string]interface{}{
		"kty": "RSA", "use": "sig", "alg": "RS256", "kid": "test-key-1",
		"n": base64.RawURLEncoding.EncodeToString(key.PublicKey.N.Bytes()),
		"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.PublicKey.E)).Bytes()),
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]interface{}{"keys": []interface{}{jwk}})
	}))
	t.Cleanup(server.Close)
	return server.URL
}

type testHarness struct {
	drain        context.CancelFunc
	repos        *repository.Repository
	credentialDB *database.DB
	gateway      *Gateway
}

func newTestHarness(t *testing.T) *testHarness {
	t.Helper()
	return newTestHarnessWithIngress(t, nil)
}

func newTestHarnessWithIngress(t *testing.T, policy *ingress.Policy) *testHarness {
	t.Helper()

	dbPort, _ := strconv.Atoi(envOr("DB_PORT", "5432"))
	dbCfg := &config.DatabaseConfig{
		Host: envOr("DB_HOST", "localhost"), Port: dbPort,
		User: envOr("DB_USER", "vantageedge"), Password: envOr("DB_PASSWORD", "changeme_db_password"),
		Name: envOr("DB_NAME", "vantageedge"), SSLMode: "disable",
		MaxConnections: 5, MaxIdleConnections: 2, MaxLifetime: 5 * time.Minute,
	}
	log := logger.New("error", "json")
	db, err := database.New(dbCfg, log)
	if err != nil {
		t.Fatalf("failed to connect to test database: %v", err)
	}
	t.Cleanup(func() { db.Close() })

	redisClient, err := redispkg.NewClient(fmt.Sprintf("redis://%s:%s/0", envOr("REDIS_HOST", "localhost"), envOr("REDIS_PORT", "6379")))
	if err != nil {
		t.Fatalf("failed to connect to test Redis: %v", err)
	}
	t.Cleanup(func() { redisClient.Close() })

	repos := repository.New(db)
	credentialDB, err := database.Open(dbCfg, log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = credentialDB.Close() })
	credentials := repository.New(credentialDB)

	jwksURL := testJWKSServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	jwtValidator, err := authjwt.NewJWTValidator(ctx, jwksURL, "", "")
	if err != nil {
		t.Fatalf("failed to build JWT validator: %v", err)
	}
	authenticator := middleware.NewCachedAuthenticator(jwtValidator, apikey.NewCachedValidator(credentials), credentials.User)

	// The gateway no longer reads route/origin config from Postgres
	// directly — it calls the control plane's gRPC ConfigService, so the
	// harness has to run a real (if minimal) instance of that service
	// in-process for the gateway-under-test to dial.
	grpcListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to listen for test gRPC server: %v", err)
	}
	grpcServer := grpc.NewServer()
	configpb.RegisterConfigServiceServer(grpcServer, grpcserver.NewConfigServer(repos, eventbus.NewHub(), log))
	go grpcServer.Serve(grpcListener)
	t.Cleanup(grpcServer.Stop)

	configClient, err := configclient.NewClient(grpcListener.Addr().String(), log)
	if err != nil {
		t.Fatalf("failed to create config client: %v", err)
	}
	t.Cleanup(func() { configClient.Close() })
	// Short TTL: tests seed data via the repository directly and then hit
	// the gateway immediately, so the cache must not serve a pre-seed miss
	// for the default 5s window.
	configCache := NewConfigCache(NewGRPCSource(configClient), 50*time.Millisecond)

	cfg := &config.Config{
		RateLimit:    config.RateLimitConfig{DefaultRPS: 100, DefaultBurst: 200},
		LoadBalancer: config.LoadBalancerConfig{HealthCheckInterval: time.Minute},
	}

	gatewayCtx, drain := context.WithCancel(t.Context())
	t.Cleanup(drain)
	deps := Deps{
		ShutdownContext: gatewayCtx,
		Ingress:         policy,
		ConfigCache:     configCache,
		Authenticator:   authenticator,
		Limiter:         ratelimit.NewRedisLimiter(redisClient),
		Cache:           middleware.NewResponseCache(middleware.NewRedisStore(redisClient)),
		Proxy:           proxy.NewReverseProxy(5 * time.Second),
		Metrics:         observability.NewMetrics("test_" + uuid.NewString()[:8]),
		HealthChecker:   loadbalancer.NewHealthChecker(log, time.Minute),
	}

	return &testHarness{
		drain:        drain,
		repos:        repos,
		credentialDB: credentialDB,
		gateway:      New(cfg, repos, deps, log),
	}
}

// seedTenantWithRoute creates a tenant, one or more origins pointing at
// origins (already-running httptest servers), and a route whose pool
// contains every one of them. Returns the tenant's subdomain.
func (h *testHarness) seedTenantWithRoute(t *testing.T, route *models.Route, originURLs ...string) string {
	t.Helper()
	ctx := context.Background()

	subdomain := "it-" + uuid.NewString()[:8]
	tenant := &models.Tenant{Name: "Integration Test", Subdomain: subdomain, Status: "active", Settings: models.JSONB{}}
	if err := h.repos.Tenant.Create(ctx, tenant); err != nil {
		t.Fatalf("Tenant.Create: %v", err)
	}
	t.Cleanup(func() { _ = h.repos.Tenant.Delete(context.Background(), tenant.ID) })

	var originIDs []uuid.UUID
	for i, url := range originURLs {
		origin := &models.Origin{TenantID: tenant.ID, Name: fmt.Sprintf("origin-%d", i), URL: url, TimeoutSeconds: 5, Weight: 100}
		if err := h.repos.Origin.Create(ctx, origin); err != nil {
			t.Fatalf("Origin.Create: %v", err)
		}
		originIDs = append(originIDs, origin.ID)
	}

	route.TenantID = tenant.ID
	route.OriginID = originIDs[0]
	route.IsActive = true
	route.Metadata = models.JSONB{}
	if err := h.repos.Route.Create(ctx, route); err != nil {
		t.Fatalf("Route.Create: %v", err)
	}
	for _, id := range originIDs[1:] {
		if err := h.repos.Route.AddOrigin(ctx, route.ID, id); err != nil {
			t.Fatalf("Route.AddOrigin: %v", err)
		}
	}

	return subdomain
}

func fakeOrigin(t *testing.T, body string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return server
}

func doRequest(t *testing.T, gateway http.Handler, subdomain, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Host = subdomain + ".vantageedge.test"
	rec := httptest.NewRecorder()
	gateway.ServeHTTP(rec, req)
	return rec
}

func TestIntegration_PublicRoute_ProxiesToOrigin(t *testing.T) {
	h := newTestHarness(t)
	origin := fakeOrigin(t, "hello from origin")

	route := &models.Route{
		Name: "public", PathPattern: "/api/*", Methods: models.StringArray{"GET"},
		AuthMode: "public", RateLimitEnabled: true, RateLimitRequestsPerSecond: 1000, RateLimitBurst: 1000,
	}
	subdomain := h.seedTenantWithRoute(t, route, origin.URL)

	rec := doRequest(t, h.gateway, subdomain, "/api/hello")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != "hello from origin" {
		t.Fatalf("expected proxied body from origin, got %q", rec.Body.String())
	}
}

func TestIntegration_RateLimit_BlocksAfterBurst(t *testing.T) {
	h := newTestHarness(t)
	origin := fakeOrigin(t, "ok")

	route := &models.Route{
		Name: "limited", PathPattern: "/api/*", Methods: models.StringArray{"GET"},
		AuthMode: "public", RateLimitEnabled: true, RateLimitRequestsPerSecond: 1, RateLimitBurst: 3,
	}
	subdomain := h.seedTenantWithRoute(t, route, origin.URL)

	sawRateLimited := false
	for i := 0; i < 10; i++ {
		rec := doRequest(t, h.gateway, subdomain, "/api/hello")
		if rec.Code == http.StatusTooManyRequests {
			sawRateLimited = true
			if rec.Header().Get("Retry-After") == "" {
				t.Error("expected Retry-After header on a 429 response")
			}
			break
		}
	}
	if !sawRateLimited {
		t.Fatal("expected at least one request beyond burst capacity to be rate limited")
	}
}

func TestIntegration_Cache_SecondRequestIsHit(t *testing.T) {
	h := newTestHarness(t)
	callCount := 0
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++
		w.Write([]byte("cached-body"))
	}))
	t.Cleanup(origin.Close)

	route := &models.Route{
		Name: "cached", PathPattern: "/api/*", Methods: models.StringArray{"GET"},
		AuthMode: "public", RateLimitEnabled: true, RateLimitRequestsPerSecond: 1000, RateLimitBurst: 1000,
		CacheEnabled: true, CacheTTLSeconds: 60, CacheKeyPattern: "path+query",
	}
	subdomain := h.seedTenantWithRoute(t, route, origin.URL)

	first := doRequest(t, h.gateway, subdomain, "/api/cacheme")
	if first.Header().Get("X-Cache") == "HIT" {
		t.Fatal("expected first request to be a cache miss")
	}
	second := doRequest(t, h.gateway, subdomain, "/api/cacheme")
	if second.Header().Get("X-Cache") != "HIT" {
		t.Fatalf("expected second request to be served from cache, got X-Cache=%q", second.Header().Get("X-Cache"))
	}
	if callCount != 1 {
		t.Fatalf("expected origin to be hit exactly once, got %d calls", callCount)
	}
}

func TestIntegration_OriginPool_DistributesAcrossOrigins(t *testing.T) {
	h := newTestHarness(t)
	originA := fakeOrigin(t, "origin-a")
	originB := fakeOrigin(t, "origin-b")

	route := &models.Route{
		Name: "pooled", PathPattern: "/api/*", Methods: models.StringArray{"GET"},
		AuthMode: "public", RateLimitEnabled: true, RateLimitRequestsPerSecond: 1000, RateLimitBurst: 1000,
	}
	subdomain := h.seedTenantWithRoute(t, route, originA.URL, originB.URL)

	seenA, seenB := false, false
	for i := 0; i < 40 && !(seenA && seenB); i++ {
		rec := doRequest(t, h.gateway, subdomain, "/api/hello")
		switch rec.Body.String() {
		case "origin-a":
			seenA = true
		case "origin-b":
			seenB = true
		}
	}
	if !seenA || !seenB {
		t.Fatalf("expected requests to be distributed across both pool members within 40 tries, saw A=%v B=%v", seenA, seenB)
	}
}

func TestIntegration_DistributedFeedConvergesThreeGatewayCaches(t *testing.T) {
	h := newTestHarness(t)
	origin := fakeOrigin(t, "active")
	route := &models.Route{Name: "feed", PathPattern: "/*", Methods: models.StringArray{"GET"}, AuthMode: "public"}
	subdomain := h.seedTenantWithRoute(t, route, origin.URL)
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	log := logger.New("error", "json")
	addresses := make([]string, 2)
	for i := range addresses {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		server := grpc.NewServer()
		control := grpcserver.NewConfigServer(h.repos, eventbus.NewHub(), log)
		configpb.RegisterConfigServiceServer(server, control)
		go server.Serve(listener)
		defer server.Stop()
		go control.Reconcile(ctx, 25*time.Millisecond)
		addresses[i] = listener.Addr().String()
	}

	caches := make([]*ConfigCache, 3)
	for i := range caches {
		client, err := configclient.NewClient(addresses[i%len(addresses)], log)
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		cache := NewConfigCache(NewGRPCSource(client), time.Hour)
		caches[i] = cache
		if _, _, _, err := cache.Match(ctx, subdomain, "/", "GET"); err != nil {
			t.Fatal(err)
		}
		go client.WatchInvalidations(ctx, cache.Invalidate)
	}

	// Issue the change through PostgreSQL, bypassing both processes' local
	// event hubs. It must be delivered from the durable feed.
	tenant, err := h.repos.Tenant.GetBySubdomain(ctx, subdomain)
	if err != nil {
		t.Fatal(err)
	}
	tenant.Status = "suspended"
	if err := h.repos.Tenant.Update(ctx, tenant); err != nil {
		t.Fatal(err)
	}
	for {
		suspended := 0
		for _, cache := range caches {
			if _, _, _, err := cache.Match(ctx, subdomain, "/", "GET"); errors.Is(err, ErrTenantSuspended) {
				suspended++
			}
		}
		if suspended == len(caches) {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("only %d of %d caches converged", suspended, len(caches))
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func TestIntegration_StoredRewritePreservesEscapingAndQuery(t *testing.T) {
	h := newTestHarness(t)
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(r.RequestURI))
	}))
	defer origin.Close()
	pattern, replacement := "^/api/public/(posts.*)$", "/$1"
	route := &models.Route{
		Name: "rewrite", PathPattern: "/api/public/posts*", AuthMode: "public",
		PathRewritePattern: &pattern, PathRewriteTarget: &replacement,
	}
	subdomain := h.seedTenantWithRoute(t, route, origin.URL)
	request := doRequest(t, h.gateway, subdomain, "/api/public/posts/%E2%98%83?q=a%2Fb")
	if request.Code != http.StatusOK || request.Body.String() != "/posts/%E2%98%83?q=a%2Fb" {
		t.Fatalf("rewrite: HTTP %d %q", request.Code, request.Body.String())
	}
	direct := doRequest(t, h.gateway, subdomain, "/posts/%E2%98%83")
	if direct.Code != http.StatusNotFound {
		t.Fatalf("rewritten target unexpectedly routes directly: HTTP %d", direct.Code)
	}
}

func TestIntegration_IngressIdentityMatchesQuotaAndForwarding(t *testing.T) {
	policy, err := ingress.New("vantageedge.test", "10.0.0.0/24")
	if err != nil {
		t.Fatal(err)
	}
	h := newTestHarnessWithIngress(t, policy)
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "%s|%s", r.Header.Get("X-Forwarded-For"), r.Header.Get("Forwarded"))
	}))
	defer origin.Close()
	route := &models.Route{Name: "ingress", PathPattern: "/*", AuthMode: "public",
		RateLimitEnabled: true, RateLimitRequestsPerSecond: 1, RateLimitBurst: 1, RateLimitKeyStrategy: "ip"}
	subdomain := h.seedTenantWithRoute(t, route, origin.URL)
	call := func(peer, chain, tenant string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "http://"+subdomain+".vantageedge.test/api", nil)
		req.RemoteAddr = peer
		req.Header.Set("X-Forwarded-For", chain)
		req.Header.Set("Forwarded", "for=203.0.113.9")
		if tenant != "" {
			req.Header.Set("X-Tenant-Subdomain", tenant)
		}
		res := httptest.NewRecorder()
		h.gateway.ServeHTTP(res, req)
		return res
	}

	for _, tc := range []struct {
		peer, chain, want string
	}{
		{"192.0.2.10:1234", "203.0.113.10", "192.0.2.10|"},
		{"10.0.0.5:1234", "203.0.113.10, 192.0.2.20", "192.0.2.20|"},
	} {
		res := call(tc.peer, tc.chain, "")
		if res.Code != http.StatusOK || res.Body.String() != tc.want {
			t.Fatalf("forwarding for %s: HTTP %d %q", tc.peer, res.Code, res.Body.String())
		}
	}
	if got := call("192.0.2.10:5678", "203.0.113.30", "").Code; got != http.StatusTooManyRequests {
		t.Fatalf("direct client's quota changed with forged headers: HTTP %d", got)
	}
	if got := call("10.0.0.6:1234", "203.0.113.40, 192.0.2.20", "").Code; got != http.StatusTooManyRequests {
		t.Fatalf("proxied client's quota changed with ingress peer: HTTP %d", got)
	}
	if got := call("10.0.0.5:1234", "192.0.2.20", "other-tenant").Code; got < 400 || got == http.StatusTooManyRequests {
		t.Fatalf("conflicting tenant selector reached rate limiting: HTTP %d", got)
	}
}

func TestIntegration_WebSocketAuthorizesRelaysAndDrains(t *testing.T) {
	h := newTestHarness(t)
	connected := make(chan string, 1)
	origin := httptest.NewServer(websocket.Handler(func(conn *websocket.Conn) {
		connected <- conn.Request().RequestURI
		defer conn.Close()
		for {
			var message string
			if err := websocket.Message.Receive(conn, &message); err != nil {
				return
			}
			if err := websocket.Message.Send(conn, "echo:"+message); err != nil {
				return
			}
		}
	}))
	defer origin.Close()
	pattern, replacement := "^/socket/(.*)$", "/ws/$1"
	route := &models.Route{Name: "socket", PathPattern: "/socket/*", AuthMode: "apikey_required",
		Methods: models.StringArray{"GET"}, PathRewritePattern: &pattern, PathRewriteTarget: &replacement}
	subdomain := h.seedTenantWithRoute(t, route, origin.URL)
	const secret = "disposable-websocket-fixture"
	hash := sha256.Sum256([]byte(secret))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := h.repos.APIKey.Create(ctx, &models.APIKey{TenantID: route.TenantID,
		Name: "fixture", KeyPrefix: "fixture", KeyHash: fmt.Sprintf("%x", hash), IsActive: true,
	}); err != nil {
		t.Fatal(err)
	}
	gateway := httptest.NewServer(h.gateway)
	defer gateway.Close()
	location := "ws" + strings.TrimPrefix(gateway.URL, "http") + "/socket/%E2%98%83?x=a%2Fb"
	cfg, err := websocket.NewConfig(location, "http://"+subdomain+".test")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Header.Set("X-Tenant-Subdomain", subdomain)
	if conn, err := cfg.DialContext(ctx); err == nil {
		conn.Close()
		t.Fatal("unauthorized WebSocket was upgraded")
	}
	select {
	case got := <-connected:
		t.Fatalf("unauthorized request reached origin: %q", got)
	default:
	}
	cfg.Header.Set("X-API-Key", secret)
	conn, err := cfg.DialContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := websocket.Message.Send(conn, "hello"); err != nil {
		t.Fatal(err)
	}
	var message string
	if err := websocket.Message.Receive(conn, &message); err != nil || message != "echo:hello" {
		t.Fatalf("got %q err=%v", message, err)
	}
	if got := <-connected; got != "/ws/%E2%98%83?x=a%2Fb" {
		t.Fatalf("origin request target = %q", got)
	}
	h.drain()
	if err := websocket.Message.Receive(conn, &message); err == nil {
		t.Fatal("stream stayed open during shutdown")
	} else if netErr, ok := err.(net.Error); ok && netErr.Timeout() {
		t.Fatalf("drain did not close connection: %v", err)
	}
}

func TestIntegration_RequestedSSEUsesStreamBudgetAndDrains(t *testing.T) {
	h := newTestHarness(t)
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
			return
		case <-time.After(1200 * time.Millisecond):
		}
		_, _ = fmt.Fprint(w, "data: second\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer origin.Close()
	route := &models.Route{Name: "events", PathPattern: "/events", AuthMode: "public",
		TimeoutSeconds: 1, CacheEnabled: true}
	subdomain := h.seedTenantWithRoute(t, route, origin.URL)
	gateway := httptest.NewServer(h.gateway)
	defer gateway.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, gateway.URL+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Tenant-Subdomain", subdomain)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := gateway.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected stream, got HTTP %d", resp.StatusCode)
	}
	lines := bufio.NewScanner(resp.Body)
	for _, want := range []string{"data: first", "", "data: second"} {
		if !lines.Scan() || lines.Text() != want {
			t.Fatalf("want %q, got %q, error %v", want, lines.Text(), lines.Err())
		}
	}
	h.drain()
	for lines.Scan() {
	}
	if ctx.Err() != nil {
		t.Fatalf("stream did not drain before the test deadline: %v", ctx.Err())
	}
}

func TestIntegration_CachedRevocationAndCredentialPoolFailure(t *testing.T) {
	primary := newTestHarness(t)
	replicas := []*testHarness{primary, newTestHarness(t), newTestHarness(t)}
	unavailable := newTestHarness(t)
	origin := fakeOrigin(t, "authorized")
	route := &models.Route{Name: "protected", PathPattern: "/protected", AuthMode: "apikey_required",
		Methods: models.StringArray{"GET"}}
	subdomain := primary.seedTenantWithRoute(t, route, origin.URL)

	createKey := func() (string, uuid.UUID) {
		t.Helper()
		secret := uuid.NewString()
		hash := sha256.Sum256([]byte(secret))
		key := &models.APIKey{TenantID: route.TenantID, Name: "fixture", KeyPrefix: "fixture",
			KeyHash: fmt.Sprintf("%x", hash), IsActive: true}
		if err := primary.repos.APIKey.Create(t.Context(), key); err != nil {
			t.Fatal(err)
		}
		return secret, key.ID
	}
	request := func(h *testHarness, secret string) int {
		req := httptest.NewRequest(http.MethodGet, "/protected", nil)
		req.Host = subdomain + ".vantageedge.test"
		req.Header.Set("X-API-Key", secret)
		rec := httptest.NewRecorder()
		h.gateway.ServeHTTP(rec, req)
		return rec.Code
	}
	revoked, id := createKey()
	healthy, _ := createKey()
	for i, replica := range replicas {
		if got := request(replica, revoked); got != http.StatusOK {
			t.Fatalf("replica %d could not warm revocable key: %d", i, got)
		}
	}
	if got := request(unavailable, healthy); got != http.StatusOK {
		t.Fatalf("could not warm healthy key: %d", got)
	}
	if err := primary.repos.APIKey.Delete(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(auth.CredentialFreshness)
	if err := unavailable.credentialDB.Close(); err != nil {
		t.Fatal(err)
	}
	if got := request(unavailable, healthy); got != http.StatusOK {
		t.Fatalf("warm key during credential pool failure returned %d", got)
	}
	if got := request(unavailable, "uncached"); got != http.StatusServiceUnavailable {
		t.Fatalf("cold lookup during credential pool failure returned %d", got)
	}
	time.Sleep(time.Until(deadline))
	for i, replica := range replicas {
		if got := request(replica, revoked); got != http.StatusUnauthorized {
			t.Fatalf("replica %d returned %d after revocation deadline", i, got)
		}
	}
	if got := request(unavailable, healthy); got != http.StatusServiceUnavailable {
		t.Fatalf("expired key during credential pool failure returned %d", got)
	}
}

func TestIntegration_PostgresConfigSourceForwardsFirstRequest(t *testing.T) {
	h := newTestHarness(t)
	h.gateway.configCache = NewConfigCache(NewDBSource(h.repos), 5*time.Second)
	origin := fakeOrigin(t, "postgres config")
	subdomain := h.seedTenantWithRoute(t, &models.Route{
		Name: "direct", PathPattern: "/direct", AuthMode: "public", Methods: models.StringArray{"GET"},
	}, origin.URL)
	response := doRequest(t, h.gateway, subdomain, "/direct")
	if response.Code != http.StatusOK || response.Body.String() != "postgres config" {
		t.Fatalf("got status %d and body %q", response.Code, response.Body.String())
	}
}
