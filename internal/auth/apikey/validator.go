package apikey

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/vantageedge/backend/internal/auth"
	"github.com/vantageedge/backend/internal/repository"
)

type Validator struct {
	repos          *repository.Repository
	usageMu        sync.Mutex
	pendingUsage   map[uuid.UUID]int64
	usageScheduled bool
	usageDropped   atomic.Int64
}

func NewValidator(repos *repository.Repository) *Validator {
	return &Validator{repos: repos, pendingUsage: make(map[uuid.UUID]int64)}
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

	// Look up the key in database
	apiKey, err := v.repos.APIKey.GetByHash(ctx, keyHash)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("invalid api key")
		}
		return nil, fmt.Errorf("%w: %w", auth.ErrUnavailable, err)
	}

	if !apiKey.IsActive {
		return nil, fmt.Errorf("api key is inactive")
	}

	// Check expiration
	if apiKey.ExpiresAt != nil && apiKey.ExpiresAt.Before(time.Now()) {
		return nil, fmt.Errorf("api key is expired")
	}

	v.trackUsage(apiKey.ID)

	return &KeyInfo{
		ID:       apiKey.ID,
		TenantID: apiKey.TenantID,
		UserID:   apiKey.UserID,
		Scopes:   apiKey.Scopes,
	}, nil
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
