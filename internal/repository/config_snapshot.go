package repository

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/google/uuid"
	"github.com/vantageedge/backend/internal/models"
)

type ConfigSnapshot struct {
	Revision int64
	Tenant   *models.Tenant
	Routes   []*models.Route
	Origins  map[uuid.UUID][]*models.Origin
}

// ReadConfigSnapshot returns policy and its revision from the same transaction
// snapshot. Each configuration mutation and its revision commit together.
func (r *Repository) ReadConfigSnapshot(ctx context.Context, subdomain string) (*ConfigSnapshot, error) {
	tx, err := r.db.BeginTxx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var snapshot ConfigSnapshot
	var tenant models.Tenant
	if err := tx.GetContext(ctx, &tenant, "SELECT * FROM tenants WHERE subdomain = $1", subdomain); err != nil {
		return nil, fmt.Errorf("read tenant: %w", err)
	}
	snapshot.Tenant = &tenant
	if err := tx.GetContext(ctx, &snapshot.Revision, "SELECT revision FROM tenant_config_feed WHERE tenant_id = $1", tenant.ID); err != nil {
		return nil, fmt.Errorf("read config revision: %v", err)
	}
	if err := tx.SelectContext(ctx, &snapshot.Routes, activeRoutesSQL, tenant.ID); err != nil {
		return nil, fmt.Errorf("read active routes: %w", err)
	}
	snapshot.Origins = make(map[uuid.UUID][]*models.Origin, len(snapshot.Routes))
	for _, route := range snapshot.Routes {
		var origins []*models.Origin
		if err := tx.SelectContext(ctx, &origins, routeOriginsSQL, route.ID); err != nil {
			return nil, fmt.Errorf("read origins: %w", err)
		}
		snapshot.Origins[route.ID] = origins
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &snapshot, nil
}

type ConfigChange struct {
	TenantID uuid.UUID `db:"tenant_id"`
	Revision int64     `db:"revision"`
}

// ConfigChanges returns a bounded page of the durable, coalesced change feed.
func (r *Repository) ConfigChanges(ctx context.Context, after int64) ([]ConfigChange, error) {
	var changes []ConfigChange
	err := r.db.SelectContext(ctx, &changes, `
		SELECT tenant_id, revision FROM tenant_config_feed
		WHERE revision > $1 ORDER BY revision LIMIT 256
	`, after)
	return changes, err
}
