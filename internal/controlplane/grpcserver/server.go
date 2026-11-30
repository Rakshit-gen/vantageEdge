// Package grpcserver implements the gRPC ConfigService the gateway uses to
// fetch tenant/route/origin configuration instead of reading Postgres
// directly. See api/proto/config.proto for the RPC contract and rationale.
package grpcserver

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/vantageedge/backend/api/proto/configpb"
	"github.com/vantageedge/backend/internal/eventbus"
	"github.com/vantageedge/backend/internal/models"
	"github.com/vantageedge/backend/internal/repository"
	"github.com/vantageedge/backend/pkg/logger"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type ConfigServer struct {
	configpb.UnimplementedConfigServiceServer
	repos  *repository.Repository
	hub    *eventbus.Hub
	logger *logger.Logger
}

func NewConfigServer(repos *repository.Repository, hub *eventbus.Hub, log *logger.Logger) *ConfigServer {
	return &ConfigServer{repos: repos, hub: hub, logger: log}
}

func (s *ConfigServer) GetTenantConfig(ctx context.Context, req *configpb.GetTenantConfigRequest) (*configpb.TenantConfig, error) {
	if req.Subdomain == "" {
		return nil, status.Error(codes.InvalidArgument, "subdomain is required")
	}

	snapshot, err := s.repos.ReadConfigSnapshot(ctx, req.Subdomain)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, status.Error(codes.NotFound, "tenant not found")
		}
		s.logger.Error().Err(err).Msg("Failed to read configuration snapshot")
		return nil, status.Error(codes.Unavailable, "configuration lookup unavailable")
	}

	pbRoutes := make([]*configpb.RouteConfig, 0, len(snapshot.Routes))
	for _, route := range snapshot.Routes {
		pbRoutes = append(pbRoutes, toRouteConfig(route, snapshot.Origins[route.ID]))
	}
	return &configpb.TenantConfig{
		TenantId:  snapshot.Tenant.ID.String(),
		Subdomain: snapshot.Tenant.Subdomain,
		Status:    snapshot.Tenant.Status,
		Routes:    pbRoutes,
		Revision:  snapshot.Revision,
	}, nil
}

// Reconcile polls once per control-plane process and broadcasts tenant hints.
func (s *ConfigServer) Reconcile(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	var cursor int64
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			readCtx, cancel := context.WithTimeout(ctx, interval)
			changes, err := s.repos.ConfigChanges(readCtx, cursor)
			cancel()
			if err != nil {
				s.logger.Warn().Err(err).Msg("Configuration change reconciliation failed")
				continue
			}
			for _, change := range changes {
				s.hub.Publish(change.TenantID.String())
				cursor = change.Revision
			}
		}
	}
}

func (s *ConfigServer) StreamConfigUpdates(_ *configpb.StreamConfigUpdatesRequest, stream configpb.ConfigService_StreamConfigUpdatesServer) error {
	ch, unsubscribe := s.hub.Subscribe()
	defer unsubscribe()

	ctx := stream.Context()
	for {
		select {
		case <-ctx.Done():
			return nil
		case tenantID, ok := <-ch:
			if !ok {
				return nil
			}
			if err := stream.Send(&configpb.ConfigUpdateEvent{TenantId: tenantID}); err != nil {
				return err
			}
		}
	}
}

func toRouteConfig(route *models.Route, origins []*models.Origin) *configpb.RouteConfig {
	pbOrigins := make([]*configpb.OriginConfig, 0, len(origins))
	for _, o := range origins {
		pbOrigins = append(pbOrigins, &configpb.OriginConfig{
			Id:                         o.ID.String(),
			Url:                        o.URL,
			Weight:                     int32(o.Weight),
			TimeoutSeconds:             int32(o.TimeoutSeconds),
			HealthCheckPath:            o.HealthCheckPath,
			HealthCheckIntervalSeconds: int32(o.HealthCheckInterval),
		})
	}

	return &configpb.RouteConfig{
		Id:                         route.ID.String(),
		Name:                       route.Name,
		PathPattern:                route.PathPattern,
		Methods:                    []string(route.Methods),
		Priority:                   int32(route.Priority),
		AuthMode:                   route.AuthMode,
		RequiredScopes:             []string(route.RequiredScopes),
		PathRewritePattern:         route.PathRewritePattern,
		PathRewriteTarget:          route.PathRewriteTarget,
		RateLimitEnabled:           route.RateLimitEnabled,
		RateLimitRequestsPerSecond: int32(route.RateLimitRequestsPerSecond),
		RateLimitBurst:             int32(route.RateLimitBurst),
		RateLimitKeyStrategy:       route.RateLimitKeyStrategy,
		CacheEnabled:               route.CacheEnabled,
		CacheTtlSeconds:            int32(route.CacheTTLSeconds),
		CacheKeyPattern:            route.CacheKeyPattern,
		TimeoutSeconds:             int32(route.TimeoutSeconds),
		RetryAttempts:              int32(route.RetryAttempts),
		LoadBalancing:              route.LoadBalancing,
		Origins:                    pbOrigins,
	}
}
