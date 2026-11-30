package apikey

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/vantageedge/backend/internal/auth"
	"github.com/vantageedge/backend/internal/models"
	"github.com/vantageedge/backend/internal/repository"
)

type Validator struct {
	repos          *repository.Repository
	cache          *auth.CredentialCache[models.APIKey]
	usageMu        sync.Mutex
	pendingUsage   map[uuid.UUID]int64
	usageScheduled bool
	usageDropped   atomic.Int64
}

func NewValidator(repos *repository.Repository) *Validator {
	return &Validator{repos: repos, pendingUsage: make(map[uuid.UUID]int64)}
}

// NewCachedValidator enables short-lived positive lookups for the data plane.
func NewCachedValidator(repos *repository.Repository) *Validator {
	v := NewValidator(repos)
	v.cache = auth.NewCredentialCache[models.APIKey]()
	return v
}

// ValidateKey validates an API key and returns the associated tenant and user IDs
func (v *Validator) ValidateKey(ctx context.Context, keyString string) (*KeyInfo, error) {
	if keyString == "" {
		return nil, fmt.Errorf("api key is empty")
	}

	// Remove "Bearer " or "ApiKey " prefix if present
	keyString = strings.TrimPrefix(keyString, "Bearer ")
	keyString = strings.TrimPrefix(keyString, "ApiKey ")

	// Hash the key to look up in database
	hash := sha256.Sum256([]byte(keyString))
	keyHash := hex.EncodeToString(hash[:])

	checkedAt := time.Now()
	apiKey, hit := v.cache.Get(keyHash, checkedAt)
	if !hit {
		row, err := v.repos.APIKey.GetByHash(ctx, keyHash)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, fmt.Errorf("invalid api key")
			}
			return nil, fmt.Errorf("%w: %w", auth.ErrUnavailable, err)
		}
		if v.cache != nil && time.Since(checkedAt) >= auth.CredentialFreshness {
			return nil, auth.ErrUnavailable
		}
		apiKey = models.APIKey{ID: row.ID, TenantID: row.TenantID, UserID: row.UserID, Scopes: row.Scopes, IsActive: row.IsActive, ExpiresAt: row.ExpiresAt}
	}

	if !apiKey.IsActive {
		return nil, fmt.Errorf("api key is inactive")
	}

	// Check expiration
	if apiKey.ExpiresAt != nil && !time.Now().Before(*apiKey.ExpiresAt) {
		return nil, fmt.Errorf("api key is expired")
	}

	if !hit && cacheableScopes(apiKey.Scopes) {
		v.cache.Store(keyHash, apiKey, checkedAt)
	}
	v.trackUsage(apiKey.ID)
	userID := apiKey.UserID
	if userID != nil {
		id := *userID
		userID = &id
	}

	return &KeyInfo{
		ID:       apiKey.ID,
		TenantID: apiKey.TenantID,
		UserID:   userID,
		Scopes:   slices.Clone(apiKey.Scopes),
	}, nil
}

// Oversized scope sets can still authenticate through PostgreSQL.
func cacheableScopes(scopes []string) bool {
	if len(scopes) > 64 {
		return false
	}
	bytes := 0
	for _, scope := range scopes {
		if len(scope) > 4096-bytes {
			return false
		}
		bytes += len(scope)
	}
	return true
}

const maxPendingUsageKeys = 1024

// trackUsage aggregates best-effort counters with one writer per validator.
func (v *Validator) trackUsage(id uuid.UUID) {
	v.usageMu.Lock()
	defer v.usageMu.Unlock()
	if _, exists := v.pendingUsage[id]; !exists && len(v.pendingUsage) >= maxPendingUsageKeys {
		v.usageDropped.Add(1)
		return
	}
	v.pendingUsage[id]++
	if !v.usageScheduled {
		v.usageScheduled = true
		time.AfterFunc(time.Second, v.flushUsage)
	}
}

func (v *Validator) flushUsage() {
	v.usageMu.Lock()
	batch := v.pendingUsage
	v.pendingUsage = make(map[uuid.UUID]int64)
	v.usageMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	err := v.repos.APIKey.UpdateUsageBatch(ctx, batch)
	cancel()
	if err != nil {
		for _, count := range batch {
			v.usageDropped.Add(count)
		}
	}

	v.usageMu.Lock()
	defer v.usageMu.Unlock()
	if len(v.pendingUsage) == 0 {
		v.usageScheduled = false
		return
	}
	time.AfterFunc(time.Second, v.flushUsage)
}

// DroppedUsage reports the cumulative number of dropped best-effort uses.
func (v *Validator) DroppedUsage() int64 {
	return v.usageDropped.Load()
}

// KeyInfo contains the validated key information
type KeyInfo struct {
	ID       uuid.UUID
	TenantID uuid.UUID
	UserID   *uuid.UUID
	Scopes   []string
}

// HasScope checks if the key has a specific scope
func (k *KeyInfo) HasScope(scope string) bool {
	for _, s := range k.Scopes {
		if s == scope || s == "*" {
			return true
		}
	}
	return false
}
