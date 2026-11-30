package router

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"

	"github.com/google/uuid"
	"github.com/vantageedge/backend/internal/models"
	"github.com/vantageedge/backend/internal/repository"
)

// dbConfigSource reads tenant config straight from Postgres. It's the
// source the gateway uses when no control-plane gRPC address is set —
// e.g. a managed host that routes only one port per service, which makes
// the control plane's separate gRPC port unreachable from the gateway.
// The gateway already holds a DB handle for the request-log write path,
// so this adds no new connection.
//
// Trade-off vs. grpcConfigSource: no push invalidation, so a route or
// origin change takes up to ConfigCache's TTL to take effect.
type dbConfigSource struct {
	repos *repository.Repository
}

// NewDBSource builds a ConfigSource that reads tenant/route/origin config
// directly from the database.
func NewDBSource(repos *repository.Repository) ConfigSource {
	return &dbConfigSource{repos: repos}
}

func (s *dbConfigSource) Fetch(ctx context.Context, subdomain string) (*tenantConfig, error) {
	snapshot, err := s.repos.ReadConfigSnapshot(ctx, subdomain)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrTenantNotFound
		}
		return nil, fmt.Errorf("read tenant snapshot: %w", err)
	}
	cfg := buildTenantConfig(snapshot.Tenant, snapshot.Routes, snapshot.Origins)
	cfg.revision = snapshot.Revision
	for _, route := range cfg.routes {
		route.ConfigRevision = snapshot.Revision
		if err := route.CompilePathRewrite(); err != nil {
			return nil, err
		}
	}
	return cfg, nil
}

// buildTenantConfig assembles the gateway-local tenantConfig and enforces
// priority ordering (highest first), so ConfigCache.Match can treat every
// source identically.
func buildTenantConfig(tenant *models.Tenant, routes []*models.Route, originsByRoute map[uuid.UUID][]*models.Origin) *tenantConfig {
	cfg := &tenantConfig{
		tenantID: tenant.ID,
		status:   tenant.Status,
		routes:   make([]*models.Route, len(routes)),
		origins:  make(map[uuid.UUID][]*models.Origin, len(originsByRoute)),
	}
	copy(cfg.routes, routes)
	for routeID, pool := range originsByRoute {
		cfg.origins[routeID] = pool
	}
	sort.SliceStable(cfg.routes, func(i, j int) bool {
		return cfg.routes[i].Priority > cfg.routes[j].Priority
	})
	return cfg
}
