//go:build integration

// Integration tests run against a real Postgres instance with migrations
// already applied (see .github/workflows/ci.yml and Makefile's
// `test-integration` target). They exercise the SQL in this package
// directly — the layer unit tests can't cover, since unit tests here would
// otherwise just be testing that a fake driver echoes back what was sent
// to it.
//
// Run locally with:
//
//	docker compose up -d postgres
//	DB_HOST=localhost DB_PASSWORD=changeme_db_password make migrate-up
//	go test -tags=integration ./internal/repository/...
package repository

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/vantageedge/backend/internal/models"
	"github.com/vantageedge/backend/pkg/config"
	"github.com/vantageedge/backend/pkg/database"
	"github.com/vantageedge/backend/pkg/logger"
)

func testDB(t *testing.T) *database.DB {
	t.Helper()

	port, _ := strconv.Atoi(envOr("DB_PORT", "5432"))
	cfg := &config.DatabaseConfig{
		Host:               envOr("DB_HOST", "localhost"),
		Port:               port,
		User:               envOr("DB_USER", "vantageedge"),
		Password:           envOr("DB_PASSWORD", "changeme_db_password"),
		Name:               envOr("DB_NAME", "vantageedge"),
		SSLMode:            envOr("DB_SSLMODE", "disable"),
		MaxConnections:     5,
		MaxIdleConnections: 2,
		MaxLifetime:        5 * time.Minute,
	}

	log := logger.New("error", "json")
	db, err := database.New(cfg, log)
	if err != nil {
		t.Fatalf("failed to connect to test database (is Postgres running with migrations applied? see file doc comment): %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func TestIntegration_TenantOriginRouteLifecycle(t *testing.T) {
	db := testDB(t)
	repos := New(db)
	ctx := context.Background()

	tenant := &models.Tenant{
		Name:      "Integration Test Tenant",
		Subdomain: "it-" + uuid.NewString()[:8],
		Status:    "active",
		Settings:  models.JSONB{},
	}
	if err := repos.Tenant.Create(ctx, tenant); err != nil {
		t.Fatalf("Tenant.Create: %v", err)
	}

	origin := &models.Origin{
		TenantID:        tenant.ID,
		Name:            "primary",
		URL:             "https://example.com",
		HealthCheckPath: "/health",
		TimeoutSeconds:  30,
		Weight:          100,
	}
	if err := repos.Origin.Create(ctx, origin); err != nil {
		t.Fatalf("Origin.Create: %v", err)
	}

	secondOrigin := &models.Origin{
		TenantID:       tenant.ID,
		Name:           "secondary",
		URL:            "https://example2.com",
		TimeoutSeconds: 30,
		Weight:         50,
	}
	if err := repos.Origin.Create(ctx, secondOrigin); err != nil {
		t.Fatalf("Origin.Create (second): %v", err)
	}

	route := &models.Route{
		TenantID:                   tenant.ID,
		OriginID:                   origin.ID,
		Name:                       "test-route",
		PathPattern:                "/api/*",
		Methods:                    models.StringArray{"GET"},
		AuthMode:                   "public",
		IsActive:                   true,
		RateLimitEnabled:           true,
		RateLimitRequestsPerSecond: 10,
		RateLimitBurst:             20,
		CacheTTLSeconds:            60,
		Metadata:                   models.JSONB{},
	}
	if err := repos.Route.Create(ctx, route); err != nil {
		t.Fatalf("Route.Create: %v", err)
	}

	// The route's primary origin must be auto-registered as a pool member.
	pool, err := repos.Route.ListOrigins(ctx, route.ID)
	if err != nil {
		t.Fatalf("Route.ListOrigins: %v", err)
	}
	if len(pool) != 1 || pool[0].ID != origin.ID {
		t.Fatalf("expected pool to contain exactly the primary origin, got %+v", pool)
	}

	// Adding a second origin grows the pool.
	if err := repos.Route.AddOrigin(ctx, route.ID, secondOrigin.ID); err != nil {
		t.Fatalf("Route.AddOrigin: %v", err)
	}
	pool, err = repos.Route.ListOrigins(ctx, route.ID)
	if err != nil {
		t.Fatalf("Route.ListOrigins after add: %v", err)
	}
	if len(pool) != 2 {
		t.Fatalf("expected pool of 2 after AddOrigin, got %d", len(pool))
	}

	// Route matching semantics: FindMatchingRoute was removed in favor of
	// app-level matching, but Update must actually persist every mutable
	// field (regression test for the silent-data-loss bug fixed in this
	// pass).
	route.RateLimitRequestsPerSecond = 999
	route.CacheEnabled = true
	if err := repos.Route.Update(ctx, route); err != nil {
		t.Fatalf("Route.Update: %v", err)
	}
	reloaded, err := repos.Route.GetByID(ctx, route.ID)
	if err != nil {
		t.Fatalf("Route.GetByID: %v", err)
	}
	if reloaded.RateLimitRequestsPerSecond != 999 || !reloaded.CacheEnabled {
		t.Fatalf("Update did not persist rate_limit_requests_per_second/cache_enabled, got %+v", reloaded)
	}

	inactive := *route
	inactive.PathPattern = "/inactive"
	inactive.IsActive = false
	if err := repos.Route.Create(ctx, &inactive); err != nil {
		t.Fatal(err)
	}
	saved, err := repos.Route.GetByID(ctx, inactive.ID)
	if err != nil || saved.IsActive {
		t.Fatalf("inactive route must remain inactive: route=%+v err=%v", saved, err)
	}

	other := &models.Tenant{Name: "Other Tenant", Subdomain: "it-" + uuid.NewString()[:8], Status: "active"}
	if err := repos.Tenant.Create(ctx, other); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = repos.Tenant.Delete(ctx, other.ID) })
	foreign := &models.Origin{TenantID: other.ID, Name: "foreign", URL: "https://example.invalid"}
	if err := repos.Origin.Create(ctx, foreign); err != nil {
		t.Fatal(err)
	}
	if err := repos.Route.AddOrigin(ctx, route.ID, foreign.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("cross-tenant pool add: got %v", err)
	}
	foreignRoute := *route
	foreignRoute.OriginID = foreign.ID
	foreignRoute.PathPattern = "/foreign"
	if err := repos.Route.Create(ctx, &foreignRoute); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("cross-tenant primary origin: got %v", err)
	}

	start := make(chan struct{})
	removed := make(chan error, 2)
	for _, id := range []uuid.UUID{origin.ID, secondOrigin.ID} {
		go func() {
			<-start
			removed <- repos.Route.RemoveOrigin(ctx, route.ID, id)
		}()
	}
	close(start)
	success, rejected := 0, 0
	for range 2 {
		err := <-removed
		switch {
		case err == nil:
			success++
		case errors.Is(err, ErrLastRouteOrigin):
			rejected++
		default:
			t.Fatalf("unexpected remove error: %v", err)
		}
	}
	pool, err = repos.Route.ListOrigins(ctx, route.ID)
	if err != nil || len(pool) != 1 || success != 1 || rejected != 1 {
		t.Fatalf("removals=%d, rejections=%d, pool=%v, err=%v", success, rejected, pool, err)
	}

	// Cleanup (cascades to route_origins via FK ON DELETE CASCADE).
	_ = repos.Route.Delete(ctx, route.ID)
	_ = repos.Origin.Delete(ctx, origin.ID)
	_ = repos.Origin.Delete(ctx, secondOrigin.ID)
	_ = repos.Tenant.Delete(ctx, tenant.ID)
}

func TestIntegration_APIKeyHashLookup(t *testing.T) {
	db := testDB(t)
	repos := New(db)
	ctx := context.Background()

	tenant := &models.Tenant{
		Name:      "API Key Test Tenant",
		Subdomain: "it-" + uuid.NewString()[:8],
		Status:    "active",
		Settings:  models.JSONB{},
	}
	if err := repos.Tenant.Create(ctx, tenant); err != nil {
		t.Fatalf("Tenant.Create: %v", err)
	}
	t.Cleanup(func() { _ = repos.Tenant.Delete(context.Background(), tenant.ID) })

	key := &models.APIKey{
		TenantID:  tenant.ID,
		Name:      "integration-test-key",
		KeyPrefix: "ve_test_",
		KeyHash:   "deadbeef" + uuid.NewString(),
		Scopes:    models.StringArray{"read", "write"},
		IsActive:  true,
		Metadata:  models.JSONB{},
	}
	if err := repos.APIKey.Create(ctx, key); err != nil {
		t.Fatalf("APIKey.Create: %v", err)
	}

	found, err := repos.APIKey.GetByHash(ctx, key.KeyHash)
	if err != nil {
		t.Fatalf("APIKey.GetByHash: %v", err)
	}
	if found.ID != key.ID {
		t.Fatalf("GetByHash returned wrong key: got %s, want %s", found.ID, key.ID)
	}
	if len(found.Scopes) != 2 {
		t.Fatalf("expected scopes to round-trip through StringArray, got %v", found.Scopes)
	}

	if err := repos.APIKey.UpdateUsage(ctx, key.ID); err != nil {
		t.Fatalf("APIKey.UpdateUsage: %v", err)
	}
	reloaded, err := repos.APIKey.GetByID(ctx, key.ID)
	if err != nil {
		t.Fatalf("APIKey.GetByID: %v", err)
	}
	if reloaded.UsageCount != 1 {
		t.Fatalf("expected usage_count to be incremented to 1, got %d", reloaded.UsageCount)
	}
	if err := repos.APIKey.UpdateUsageBatch(ctx, map[uuid.UUID]int64{key.ID: 7, uuid.New(): 9}); err != nil {
		t.Fatal(err)
	}
	reloaded, err = repos.APIKey.GetByID(ctx, key.ID)
	if err != nil || reloaded.UsageCount != 8 {
		t.Fatalf("batched usage = %v, error = %v", reloaded, err)
	}
}

func TestIntegration_RequestLogAnalytics(t *testing.T) {
	db := testDB(t)
	repos := New(db)
	ctx := context.Background()

	tenant := &models.Tenant{
		Name:      "Analytics Test Tenant",
		Subdomain: "it-" + uuid.NewString()[:8],
		Status:    "active",
		Settings:  models.JSONB{},
	}
	if err := repos.Tenant.Create(ctx, tenant); err != nil {
		t.Fatalf("Tenant.Create: %v", err)
	}
	t.Cleanup(func() { _ = repos.Tenant.Delete(context.Background(), tenant.ID) })

	// 3 OK on /a (one a cache hit), 1 500 on /b, 1 404 on /a.
	logs := []*models.RequestLog{
		{Method: "GET", Path: "/a", StatusCode: 200, ResponseTimeMs: 10, CacheHit: true},
		{Method: "GET", Path: "/a", StatusCode: 200, ResponseTimeMs: 20},
		{Method: "GET", Path: "/a", StatusCode: 200, ResponseTimeMs: 30},
		{Method: "GET", Path: "/a", StatusCode: 404, ResponseTimeMs: 5},
		{Method: "POST", Path: "/b", StatusCode: 500, ResponseTimeMs: 100},
	}
	for _, l := range logs {
		l.TenantID = tenant.ID
		if err := repos.Request.Create(ctx, l); err != nil {
			t.Fatalf("Request.Create: %v", err)
		}
	}

	since := time.Now().Add(-time.Hour)

	sum, err := repos.Request.Summary(ctx, tenant.ID, since)
	if err != nil {
		t.Fatalf("Summary: %v", err)
	}
	if sum.TotalRequests != 5 || sum.ErrorRequests != 2 || sum.CacheHits != 1 {
		t.Fatalf("Summary rollup wrong: %+v", sum)
	}
	if sum.AvgLatencyMs != 33 { // (10+20+30+5+100)/5
		t.Fatalf("Summary avg latency: got %v, want 33", sum.AvgLatencyMs)
	}

	series, err := repos.Request.TimeSeries(ctx, tenant.ID, since, "hour")
	if err != nil {
		t.Fatalf("TimeSeries: %v", err)
	}
	var seriesTotal int64
	for _, b := range series {
		seriesTotal += b.Count
	}
	if seriesTotal != 5 {
		t.Fatalf("TimeSeries counts should sum to 5, got %d across %d buckets", seriesTotal, len(series))
	}

	status, err := repos.Request.StatusBreakdown(ctx, tenant.ID, since)
	if err != nil {
		t.Fatalf("StatusBreakdown: %v", err)
	}
	if status[200] != 3 || status[404] != 1 || status[500] != 1 {
		t.Fatalf("StatusBreakdown wrong: %v", status)
	}

	top, err := repos.Request.TopRoutes(ctx, tenant.ID, since, 10)
	if err != nil {
		t.Fatalf("TopRoutes: %v", err)
	}
	if len(top) != 2 || top[0].Path != "/a" || top[0].Count != 4 || top[0].ErrorCount != 1 {
		t.Fatalf("TopRoutes wrong: %+v", top)
	}
}

func TestIntegration_ConfigRevisionFollowsCommittedChanges(t *testing.T) {
	db := testDB(t)
	repos := New(db)
	ctx := context.Background()
	id := "revision-" + uuid.NewString()[:8]
	tenant := &models.Tenant{Name: "Revision", Subdomain: id, ClerkOrgID: &id, Status: "active"}
	if err := repos.Tenant.Create(ctx, tenant); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = repos.Tenant.Delete(ctx, tenant.ID) })
	first, err := repos.ReadConfigSnapshot(ctx, id)
	if err != nil {
		t.Fatal(err)
	}

	tx, err := db.BeginTxx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "UPDATE tenants SET status = 'suspended' WHERE id = $1", tenant.ID); err != nil {
		t.Fatal(err)
	}
	during, err := repos.ReadConfigSnapshot(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if during.Revision != first.Revision || during.Tenant.Status != "active" {
		t.Fatalf("uncommitted policy returned: revision %d, status %s", during.Revision, during.Tenant.Status)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	after, err := repos.ReadConfigSnapshot(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if after.Revision <= first.Revision || after.Tenant.Status != "suspended" {
		t.Fatalf("committed policy missing: revision %d, status %s", after.Revision, after.Tenant.Status)
	}
}

func TestIntegration_RequestLogBatchPersistsEvents(t *testing.T) {
	db := testDB(t)
	repos := New(db)
	ctx := context.Background()
	tenant := &models.Tenant{Name: "Telemetry", Subdomain: "it-" + uuid.NewString()[:8], Status: "active"}
	if err := repos.Tenant.Create(ctx, tenant); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = repos.Tenant.Delete(ctx, tenant.ID) })
	created := time.Now().Add(-time.Minute)
	if err := repos.Request.CreateBatch(ctx, []models.RequestLog{
		{TenantID: tenant.ID, Method: "GET", Path: "/one", StatusCode: 200, CreatedAt: created},
		{TenantID: tenant.ID, Method: "GET", Path: "/two", StatusCode: 502, CreatedAt: created},
	}); err != nil {
		t.Fatal(err)
	}
	summary, err := repos.Request.Summary(ctx, tenant.ID, created.Add(-time.Second))
	if err != nil || summary.TotalRequests != 2 || summary.ErrorRequests != 1 {
		t.Fatalf("unexpected aggregate: %+v, %v", summary, err)
	}
}

func TestIntegration_CredentialAuditCommitsWithRevocation(t *testing.T) {
	db := testDB(t)
	repos := New(db)
	ctx := t.Context()
	tenant := &models.Tenant{Name: "Audit Integration", Subdomain: "audit-" + uuid.NewString()[:8], Status: "active", Settings: models.JSONB{}}
	if err := repos.Tenant.Create(ctx, tenant); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = repos.Tenant.Delete(context.Background(), tenant.ID) })
	var user uuid.UUID
	if err := db.GetContext(ctx, &user, `INSERT INTO users (tenant_id, clerk_user_id, email)
		VALUES ($1, $2, 'audit@example.invalid') RETURNING id`, tenant.ID, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	key := &models.APIKey{TenantID: tenant.ID, UserID: &user, Name: "audit", KeyPrefix: "fixture", KeyHash: uuid.NewString(), IsActive: true}
	if err := repos.APIKey.Create(ctx, key); err != nil {
		t.Fatal(err)
	}

	tx, err := db.BeginTxx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "DELETE FROM users WHERE id = $1", user); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if _, err := repos.APIKey.GetByHash(ctx, key.KeyHash); err != nil {
		t.Fatalf("rollback lost the key: %v", err)
	}
	if err := repos.APIKey.UpdateUsage(ctx, key.ID); err != nil {
		t.Fatal(err)
	}
	if err := repos.User.Delete(ctx, user); err != nil {
		t.Fatal(err)
	}
	if _, err := repos.APIKey.GetByHash(ctx, key.KeyHash); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("deleted owner's key remained usable: %v", err)
	}
	if err := repos.Tenant.Delete(ctx, tenant.ID); err != nil {
		t.Fatal(err)
	}
	var operations []string
	if err := db.SelectContext(ctx, &operations, `SELECT resource_type || ':' || operation
		FROM credential_audit_events WHERE tenant_id = $1 ORDER BY resource_type, id`, tenant.ID); err != nil {
		t.Fatal(err)
	}
	want := []string{"api_keys:INSERT", "api_keys:DELETE", "users:INSERT", "users:DELETE"}
	if !slices.Equal(operations, want) {
		t.Fatalf("audit records got %v, want %v", operations, want)
	}
}
