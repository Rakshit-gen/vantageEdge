package router

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/vantageedge/backend/api/proto/configpb"
	"github.com/vantageedge/backend/internal/gateway/configclient"
	"github.com/vantageedge/backend/internal/models"
	"github.com/vantageedge/backend/pkg/logger"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

// fakeConfigServer is a hand-rolled ConfigServiceServer stub — no
// database, no real network — so ConfigCache's own logic (caching,
// wire-format conversion, route/method matching, tenant-status handling)
// can be tested without standing up Postgres.
type fakeConfigServer struct {
	configpb.UnimplementedConfigServiceServer
	configs map[string]*configpb.TenantConfig // subdomain -> config
}

func (f *fakeConfigServer) GetTenantConfig(_ context.Context, req *configpb.GetTenantConfigRequest) (*configpb.TenantConfig, error) {
	cfg, ok := f.configs[req.Subdomain]
	if !ok {
		return nil, status.Errorf(codes.NotFound, "tenant not found")
	}
	return cfg, nil
}

func newTestConfigCache(t *testing.T, configs map[string]*configpb.TenantConfig) *ConfigCache {
	t.Helper()

	lis := bufconn.Listen(1024 * 1024)
	server := grpc.NewServer()
	configpb.RegisterConfigServiceServer(server, &fakeConfigServer{configs: configs})
	go server.Serve(lis)
	t.Cleanup(server.Stop)

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("failed to dial bufconn: %v", err)
	}
	t.Cleanup(func() { conn.Close() })

	// configclient.NewClient dials by address; build the Client struct
	// directly here instead, reusing the same bufconn connection, since
	// there's no real address to dial in-memory.
	client := configclient.NewClientFromConn(conn, logger.New("error", "json"))

	return NewConfigCache(NewGRPCSource(client), time.Minute)
}

func TestConfigCache_MatchesHighestPriorityRoute(t *testing.T) {
	tenantID := uuid.New().String()
	routeIDLow := uuid.New().String()
	routeIDHigh := uuid.New().String()
	originID := uuid.New().String()

	configs := map[string]*configpb.TenantConfig{
		"acme": {
			TenantId:  tenantID,
			Subdomain: "acme",
			Status:    "active",
			Routes: []*configpb.RouteConfig{
				{
					Id: routeIDLow, Name: "low-priority", PathPattern: "/api/*",
					Methods: []string{"GET"}, Priority: 1, AuthMode: "public",
					Origins: []*configpb.OriginConfig{{Id: originID, Url: "http://low.example.com", Weight: 100}},
				},
				{
					Id: routeIDHigh, Name: "high-priority", PathPattern: "/api/*",
					Methods: []string{"GET"}, Priority: 100, AuthMode: "public",
					Origins: []*configpb.OriginConfig{{Id: originID, Url: "http://high.example.com", Weight: 100}},
				},
			},
		},
	}
	cache := newTestConfigCache(t, configs)

	route, pool, gotTenantID, err := cache.Match(context.Background(), "acme", "/api/hello", "GET")
	if err != nil {
		t.Fatalf("Match: %v", err)
	}
	if route.Name != "high-priority" {
		t.Errorf("expected the higher-priority route to win when both match, got %q", route.Name)
	}
	if gotTenantID.String() != tenantID {
		t.Errorf("tenant ID mismatch: got %s, want %s", gotTenantID, tenantID)
	}
	if len(pool) != 1 || pool[0].URL != "http://high.example.com" {
		t.Errorf("expected pool from the matched route, got %+v", pool)
	}
}

func TestConfigCache_UnknownTenant(t *testing.T) {
	cache := newTestConfigCache(t, map[string]*configpb.TenantConfig{})

	_, _, _, err := cache.Match(context.Background(), "nonexistent", "/api/hello", "GET")
	if err != ErrTenantNotFound {
		t.Fatalf("expected ErrTenantNotFound, got %v", err)
	}
}

func TestConfigCache_SuspendedTenant(t *testing.T) {
	configs := map[string]*configpb.TenantConfig{
		"suspended-co": {TenantId: uuid.New().String(), Subdomain: "suspended-co", Status: "suspended"},
	}
	cache := newTestConfigCache(t, configs)

	_, _, _, err := cache.Match(context.Background(), "suspended-co", "/api/hello", "GET")
	if err != ErrTenantSuspended {
		t.Fatalf("expected ErrTenantSuspended, got %v", err)
	}
}

func TestConfigCache_NoMatchingRoute(t *testing.T) {
	configs := map[string]*configpb.TenantConfig{
		"acme": {
			TenantId: uuid.New().String(), Subdomain: "acme", Status: "active",
			Routes: []*configpb.RouteConfig{
				{Id: uuid.New().String(), PathPattern: "/only-this/*", Methods: []string{"GET"}},
			},
		},
	}
	cache := newTestConfigCache(t, configs)

	_, _, _, err := cache.Match(context.Background(), "acme", "/somewhere/else", "GET")
	if err != ErrNoMatchingRoute {
		t.Fatalf("expected ErrNoMatchingRoute, got %v", err)
	}
}

// countingSource is a ConfigSource that records how many times Fetch was
// called, with an optional delay and error, for exercising ConfigCache's
// single-flight and stale-fallback behaviour without a gRPC server.
type countingSource struct {
	mu    sync.Mutex
	calls int
	delay time.Duration
	err   error
	cfg   *tenantConfig
}

func (s *countingSource) Fetch(_ context.Context, _ string) (*tenantConfig, error) {
	s.mu.Lock()
	s.calls++
	s.mu.Unlock()
	if s.delay > 0 {
		time.Sleep(s.delay)
	}
	if s.err != nil {
		return nil, s.err
	}
	return s.cfg, nil
}

func TestConfigCache_SingleFlightsConcurrentRefetch(t *testing.T) {
	src := &countingSource{delay: 50 * time.Millisecond, cfg: &tenantConfig{tenantID: uuid.New(), status: "active"}}
	c := NewConfigCache(src, time.Minute)

	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := c.get(context.Background(), "acme"); err != nil {
				t.Errorf("get: %v", err)
			}
		}()
	}
	wg.Wait()

	if src.calls != 1 {
		t.Fatalf("expected 50 concurrent refetches to collapse into 1 upstream call, got %d", src.calls)
	}
}

func TestConfigCache_ServesStaleWhenRefetchFails(t *testing.T) {
	good := &tenantConfig{tenantID: uuid.New(), status: "active"}
	src := &countingSource{cfg: good}
	c := NewConfigCache(src, 10*time.Millisecond)

	if _, err := c.get(context.Background(), "acme"); err != nil {
		t.Fatalf("first fetch: %v", err)
	}
	time.Sleep(20 * time.Millisecond) // let the cached entry expire
	src.err = errors.New("control plane unreachable")

	got, err := c.get(context.Background(), "acme")
	if err != nil {
		t.Fatalf("expected the expired-but-cached config to be served on refetch failure, got error: %v", err)
	}
	if got.tenantID != good.tenantID || !got.stale || good.stale {
		t.Fatal("expected a stale view of the previously cached configuration")
	}
}

func TestConfigCache_Invalidate_ForcesRefetch(t *testing.T) {
	tenantID := uuid.New().String()
	server := &fakeConfigServer{configs: map[string]*configpb.TenantConfig{
		"acme": {TenantId: tenantID, Subdomain: "acme", Status: "active"},
	}}

	lis := bufconn.Listen(1024 * 1024)
	grpcServer := grpc.NewServer()
	configpb.RegisterConfigServiceServer(grpcServer, server)
	go grpcServer.Serve(lis)
	t.Cleanup(grpcServer.Stop)

	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("failed to dial bufconn: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	client := configclient.NewClientFromConn(conn, logger.New("error", "json"))

	// Long TTL: without invalidation, a second Match within the TTL window
	// must NOT see the route added below.
	cache := NewConfigCache(NewGRPCSource(client), time.Hour)

	if _, _, _, err := cache.Match(context.Background(), "acme", "/api/hello", "GET"); err != ErrNoMatchingRoute {
		t.Fatalf("expected no route on first fetch, got %v", err)
	}

	// Mutate the "backend" and invalidate — without calling Invalidate,
	// the long TTL would keep serving the stale (routeless) config.
	newRouteID := uuid.New().String()
	server.configs["acme"].Routes = []*configpb.RouteConfig{
		{Id: newRouteID, PathPattern: "/api/*", Methods: []string{"GET"}, AuthMode: "public"},
	}
	cache.Invalidate(tenantID)

	route, _, _, err := cache.Match(context.Background(), "acme", "/api/hello", "GET")
	if err != nil {
		t.Fatalf("expected the newly-added route to be visible after Invalidate, got error: %v", err)
	}
	if route.ID.String() != newRouteID {
		t.Errorf("expected route %s, got %s", newRouteID, route.ID)
	}
}

func TestConfigCache_RejectsOldOrDeletedConfig(t *testing.T) {
	outage := errors.New("config source unavailable")
	for _, tc := range []struct {
		name        string
		err         error
		usableUntil time.Time
	}{
		{"over age", outage, time.Now().Add(-time.Minute)},
		{"deleted", ErrTenantNotFound, time.Now().Add(time.Minute)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			good := &tenantConfig{tenantID: uuid.New(), status: "active"}
			cache := NewConfigCache(&countingSource{err: tc.err}, time.Second)
			cache.bySubdomain["acme"] = configCacheEntry{
				config: good, expiresAt: time.Now().Add(-time.Second), usableUntil: tc.usableUntil,
			}
			cache.subdomainByTID[good.tenantID.String()] = "acme"
			got, err := cache.get(context.Background(), "acme")
			if got != nil || !errors.Is(err, tc.err) {
				t.Fatalf("get = (%v, %v), want no configuration and %v", got, err, tc.err)
			}
			if _, exists := cache.bySubdomain["acme"]; tc.err == ErrTenantNotFound && exists {
				t.Fatal("deleted tenant remains in the cache")
			}
		})
	}
}

type blockedConfigSource struct {
	started chan struct{}
	release chan struct{}
	config  *tenantConfig
}

func (s *blockedConfigSource) Fetch(ctx context.Context, _ string) (*tenantConfig, error) {
	close(s.started)
	select {
	case <-s.release:
		return s.config, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestConfigCacheDiscardsFetchOverlappingInvalidation(t *testing.T) {
	source := &blockedConfigSource{
		started: make(chan struct{}), release: make(chan struct{}),
		config: &tenantConfig{tenantID: uuid.New(), status: "active"},
	}
	cache := NewConfigCache(source, time.Second)
	result := make(chan error, 1)
	go func() {
		_, err := cache.get(context.Background(), "acme")
		result <- err
	}()
	<-source.started
	cache.Invalidate(source.config.tenantID.String())
	close(source.release)
	if err := <-result; !errors.Is(err, errConfigInvalidated) {
		t.Fatalf("got %v, want invalidated fetch", err)
	}
	if _, ok := cache.bySubdomain["acme"]; ok {
		t.Fatal("invalidated result was published")
	}
}

func TestMalformedConfigCannotRemoveHigherPriorityRoute(t *testing.T) {
	_, err := toTenantConfig(&configpb.TenantConfig{
		TenantId: uuid.NewString(),
		Status:   "active",
		Routes: []*configpb.RouteConfig{
			{Id: "broken", PathPattern: "/private", Priority: 10, AuthMode: "jwt_required"},
			{Id: uuid.NewString(), PathPattern: "/*", Priority: 0, AuthMode: "public"},
		},
	})
	if err == nil {
		t.Fatal("malformed configuration accepted")
	}
}

func TestStalePolicyOnlyServesPublicUnmeteredReads(t *testing.T) {
	for _, tc := range []struct {
		mode, method string
		metered      bool
		allow        bool
	}{
		{"public", "GET", false, true},
		{"public", "HEAD", false, true},
		{"public", "POST", false, false},
		{"public", "GET", true, false},
		{"jwt_required", "GET", false, false},
		{"apikey_required", "GET", false, false},
	} {
		cache := NewConfigCache(&countingSource{err: errors.New("unavailable")}, time.Second)
		now := time.Now()
		cfg := &tenantConfig{tenantID: uuid.New(), status: "active", routes: []*models.Route{{
			PathPattern: "/*", AuthMode: tc.mode, RateLimitEnabled: tc.metered,
		}}}
		cache.bySubdomain["acme"] = configCacheEntry{config: cfg, expiresAt: now.Add(-time.Second), usableUntil: now.Add(time.Second)}
		_, _, _, err := cache.Match(context.Background(), "acme", "/", tc.method)
		if tc.allow && err != nil || !tc.allow && !errors.Is(err, errStalePolicy) {
			t.Errorf("%+v: got %v", tc, err)
		}
	}
}

func TestUnrelatedInvalidationAllowsColdFetch(t *testing.T) {
	source := &blockedConfigSource{
		started: make(chan struct{}), release: make(chan struct{}),
		config: &tenantConfig{tenantID: uuid.New(), status: "active"},
	}
	cache := NewConfigCache(source, time.Second)
	result := make(chan error, 1)
	go func() {
		_, err := cache.get(context.Background(), "acme")
		result <- err
	}()
	<-source.started
	cache.Invalidate(uuid.NewString())
	close(source.release)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}

func TestInvalidationRetainsRevisionFloor(t *testing.T) {
	id := uuid.New()
	source := &countingSource{cfg: &tenantConfig{tenantID: id, revision: 12, status: "active"}}
	cache := NewConfigCache(source, time.Minute)
	if _, err := cache.get(context.Background(), "acme"); err != nil {
		t.Fatal(err)
	}
	cache.Invalidate(id.String())
	source.cfg = &tenantConfig{tenantID: id, revision: 11, status: "active"}
	if got, err := cache.get(context.Background(), "acme"); got != nil || !errors.Is(err, errConfigRevisionRegressed) {
		t.Fatalf("regressed fetch returned config=%v err=%v", got, err)
	}
}

func TestRevisionFloorSurvivesServingEntryDeletion(t *testing.T) {
	id := uuid.New()
	source := &countingSource{cfg: &tenantConfig{tenantID: id, revision: 12, status: "active"}}
	cache := NewConfigCache(source, time.Minute)
	if _, err := cache.get(context.Background(), "acme"); err != nil {
		t.Fatal(err)
	}
	cache.Invalidate(id.String())
	source.err = ErrTenantNotFound
	if _, err := cache.get(context.Background(), "acme"); !errors.Is(err, ErrTenantNotFound) {
		t.Fatalf("deletion lookup returned %v", err)
	}
	source.err = nil
	source.cfg = &tenantConfig{tenantID: id, revision: 11, status: "active"}
	if got, err := cache.get(context.Background(), "acme"); got != nil || !errors.Is(err, errConfigRevisionRegressed) {
		t.Fatalf("deleted cache admitted older snapshot: %+v, %v", got, err)
	}
}
