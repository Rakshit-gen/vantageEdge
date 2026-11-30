package apikey

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/vantageedge/backend/internal/auth"
	"github.com/vantageedge/backend/internal/repository"
)

type Validator struct {
	repos      *repository.Repository
	usageSlots chan struct{}
}

func NewValidator(repos *repository.Repository) *Validator {
	return &Validator{repos: repos, usageSlots: make(chan struct{}, 8)}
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

// trackUsage drops best-effort writes when all writer slots are occupied.
func (v *Validator) trackUsage(id uuid.UUID) {
	select {
	case v.usageSlots <- struct{}{}:
	default:
		return
	}
	go func() {
		defer func() { <-v.usageSlots }()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = v.repos.APIKey.UpdateUsage(ctx, id)
	}()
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
