package repository

import (
	"context"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/vantageedge/backend/internal/models"
	"github.com/vantageedge/backend/pkg/database"
)

type APIKeyRepository interface {
	Create(ctx context.Context, key *models.APIKey) error
	GetByID(ctx context.Context, id uuid.UUID) (*models.APIKey, error)
	GetByHash(ctx context.Context, hash string) (*models.APIKey, error)
	ListByTenant(ctx context.Context, tenantID uuid.UUID) ([]*models.APIKey, error)
	Update(ctx context.Context, key *models.APIKey) error
	Delete(ctx context.Context, id uuid.UUID) error
	UpdateUsage(ctx context.Context, id uuid.UUID) error
	UpdateUsageBatch(ctx context.Context, counts map[uuid.UUID]int64) error
}

type apiKeyRepository struct {
	db *database.DB
}

func NewAPIKeyRepository(db *database.DB) APIKeyRepository {
	return &apiKeyRepository{db: db}
}

func (r *apiKeyRepository) Create(ctx context.Context, key *models.APIKey) error {
	query := `INSERT INTO api_keys (tenant_id, user_id, name, key_prefix, key_hash, scopes, expires_at)
	          VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id, created_at, updated_at`
	return r.db.QueryRowContext(ctx, query,
		key.TenantID, key.UserID, key.Name, key.KeyPrefix, key.KeyHash, key.Scopes, key.ExpiresAt).
		Scan(&key.ID, &key.CreatedAt, &key.UpdatedAt)
}

func (r *apiKeyRepository) GetByID(ctx context.Context, id uuid.UUID) (*models.APIKey, error) {
	var key models.APIKey
	query := `SELECT * FROM api_keys WHERE id = $1`
	err := r.db.GetContext(ctx, &key, query, id)
	return &key, err
}

func (r *apiKeyRepository) GetByHash(ctx context.Context, hash string) (*models.APIKey, error) {
	var key models.APIKey
	query := `SELECT k.* FROM api_keys k
		JOIN tenants t ON t.id = k.tenant_id AND t.status = 'active'
		WHERE k.key_hash = $1 AND k.is_active = true
		AND (k.user_id IS NULL OR EXISTS (
			SELECT 1 FROM users u WHERE u.id = k.user_id AND u.tenant_id = k.tenant_id AND u.status = 'active'
		))`
	err := r.db.GetContext(ctx, &key, query, hash)
	return &key, err
}

func (r *apiKeyRepository) ListByTenant(ctx context.Context, tenantID uuid.UUID) ([]*models.APIKey, error) {
	var keys []*models.APIKey
	query := `SELECT * FROM api_keys WHERE tenant_id = $1 ORDER BY created_at DESC`
	err := r.db.SelectContext(ctx, &keys, query, tenantID)
	return keys, err
}

func (r *apiKeyRepository) Update(ctx context.Context, key *models.APIKey) error {
	query := `UPDATE api_keys SET name = $1, is_active = $2 WHERE id = $3`
	_, err := r.db.ExecContext(ctx, query, key.Name, key.IsActive, key.ID)
	return err
}

func (r *apiKeyRepository) Delete(ctx context.Context, id uuid.UUID) error {
	query := `DELETE FROM api_keys WHERE id = $1`
	_, err := r.db.ExecContext(ctx, query, id)
	return err
}

func (r *apiKeyRepository) UpdateUsage(ctx context.Context, id uuid.UUID) error {
	query := `UPDATE api_keys SET usage_count = usage_count + 1, last_used_at = NOW() WHERE id = $1`
	_, err := r.db.ExecContext(ctx, query, id)
	return err
}

func (r *apiKeyRepository) UpdateUsageBatch(ctx context.Context, counts map[uuid.UUID]int64) error {
	ids := make([]string, 0, len(counts))
	values := make([]int64, 0, len(counts))
	for id, count := range counts {
		ids = append(ids, id.String())
		values = append(values, count)
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE api_keys AS k SET usage_count = k.usage_count + b.count, last_used_at = NOW()
		FROM unnest($1::uuid[], $2::bigint[]) AS b(id, count)
		WHERE k.id = b.id
	`, pq.Array(ids), pq.Array(values))
	return err
}
