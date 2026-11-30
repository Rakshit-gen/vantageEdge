// Package middleware provides gateway-side request middleware: identity
// resolution, response caching, and (in ratelimit.go, superseded by
// internal/ratelimit) rate limiting.
//
// The previous AuthMiddleware here was dead code: it stripped a "Bearer "
// prefix, checked the result was non-empty, and injected a hardcoded
// "user_123" into the request context without validating the token at all
// or ever being called from router.go. Authenticate replaces it with
// per-route enforcement driven by the route's auth_mode, using the same
// verified JWT validator and hashed API key lookup the control plane uses.
package middleware

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/vantageedge/backend/internal/auth"
	"github.com/vantageedge/backend/internal/auth/apikey"
	authjwt "github.com/vantageedge/backend/internal/auth/jwt"
	"github.com/vantageedge/backend/internal/models"
	"github.com/vantageedge/backend/internal/repository"
)

// Identity describes who (if anyone) authenticated the current request.
type Identity struct {
	Method      string // "public", "jwt", "apikey", or "both"
	UserID      *uuid.UUID
	TenantID    uuid.UUID
	ClerkUserID string
	APIKeyID    *uuid.UUID
	Scopes      []string
}

// CacheIdentityKey returns a stable, low-cardinality identifier for this
// identity suitable for namespacing cached responses so one user's cached
// response is never served to a different authenticated user on the same
// route (see cache.go).
func (id Identity) CacheIdentityKey() string {
	if id.APIKeyID != nil {
		return "apikey:" + id.APIKeyID.String()
	}
	if id.ClerkUserID != "" {
		return "user:" + id.ClerkUserID
	}
	return "public"
}

// Authenticator resolves the caller's identity for a request against a
// specific route's auth_mode.
type Authenticator struct {
	jwtValidator *authjwt.JWTValidator
	apiKeys      *apikey.Validator
	users        repository.UserRepository
	memberships  *auth.CredentialCache[models.User]
}

func NewAuthenticator(jwtValidator *authjwt.JWTValidator, apiKeys *apikey.Validator, users repository.UserRepository) *Authenticator {
	return &Authenticator{jwtValidator: jwtValidator, apiKeys: apiKeys, users: users}
}

// NewCachedAuthenticator enables short-lived gateway membership snapshots.
func NewCachedAuthenticator(jwtValidator *authjwt.JWTValidator, apiKeys *apikey.Validator, users repository.UserRepository) *Authenticator {
	a := NewAuthenticator(jwtValidator, apiKeys, users)
	a.memberships = auth.NewCredentialCache[models.User]()
	return a
}

// Authenticate enforces route.AuthMode ("public", "jwt_required",
// "apikey_required", or "both") and returns the resolved identity. tenantID
// is the tenant the request was routed to (from the gateway's subdomain
// lookup); a JWT that verifies but belongs to a different tenant is
// rejected rather than silently trusted, so an authenticated user for
// tenant A can't be attributed to tenant B just by hitting B's subdomain.
func (a *Authenticator) Authenticate(ctx context.Context, r *http.Request, route *models.Route, tenantID uuid.UUID) (*Identity, error) {
	check := func(identity *Identity, err error) (*Identity, error) {
		if err != nil {
			return nil, err
		}
		for _, scope := range route.RequiredScopes {
			if !slices.Contains(identity.Scopes, scope) &&
				!(identity.Method == "apikey" && slices.Contains(identity.Scopes, "*")) {
				return nil, ErrScopeDenied
			}
		}
		return identity, nil
	}

	switch route.AuthMode {
	case "public", "":
		return check(&Identity{Method: "public", TenantID: tenantID}, nil)
	case "jwt_required":
		return check(a.authenticateJWT(ctx, r, tenantID))
	case "apikey_required":
		return check(a.authenticateAPIKey(ctx, r, tenantID, false))
	case "both_required":
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			return nil, fmt.Errorf("missing bearer token")
		}
		jwtIdentity, err := check(a.authenticateJWT(ctx, r, tenantID))
		if err != nil {
			return nil, err
		}
		keyIdentity, err := check(a.authenticateAPIKey(ctx, r, tenantID, true))
		if err != nil {
			return nil, err
		}
		if keyIdentity.UserID != nil && *keyIdentity.UserID != *jwtIdentity.UserID {
			return nil, fmt.Errorf("API key and token belong to different users")
		}
		jwtIdentity.APIKeyID = keyIdentity.APIKeyID
		jwtIdentity.Method = "both"
		// The individual grants were independently checked. Expose only
		// the route's effective required scopes to downstream middleware.
		jwtIdentity.Scopes = slices.Clone(route.RequiredScopes)
		return jwtIdentity, nil
	case "both", "either":
		// This legacy mode accepts either credential. Scope checks apply
		// to the selected credential without merging grants.
		id, jwtErr := check(a.authenticateJWT(ctx, r, tenantID))
		if jwtErr == nil {
			return id, nil
		}
		id, keyErr := check(a.authenticateAPIKey(ctx, r, tenantID, false))
		if keyErr == nil {
			return id, nil
		}
		if errors.Is(jwtErr, auth.ErrUnavailable) || errors.Is(keyErr, auth.ErrUnavailable) {
			return nil, auth.ErrUnavailable
		}
		if errors.Is(jwtErr, ErrScopeDenied) || errors.Is(keyErr, ErrScopeDenied) {
			return nil, ErrScopeDenied
		}
		return nil, keyErr
	default:
		return nil, fmt.Errorf("unknown auth_mode %q", route.AuthMode)
	}
}

var ErrScopeDenied = errors.New("required route scope missing")

func (a *Authenticator) authenticateJWT(ctx context.Context, r *http.Request, tenantID uuid.UUID) (*Identity, error) {
	authHeader := r.Header.Get("Authorization")
	if authHeader == "" {
		return nil, fmt.Errorf("missing authorization header")
	}

	claims, err := a.jwtValidator.ValidateToken(authHeader)
	if err != nil {
		return nil, fmt.Errorf("invalid token: %w", err)
	}

	// A verified token only proves Clerk issued it, not that its holder
	// belongs to the tenant this request was routed to — look the Clerk
	// user up and reject a mismatch, the same cross-tenant check
	// authenticateAPIKey already does for API keys.
	checkedAt := time.Now()
	user, hit := a.memberships.Get(claims.ClerkUserID, checkedAt)
	if !hit {
		row, err := a.users.GetByClerkID(ctx, claims.ClerkUserID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, fmt.Errorf("unknown clerk user")
			}
			return nil, fmt.Errorf("%w: %w", auth.ErrUnavailable, err)
		}
		if a.memberships != nil && time.Since(checkedAt) >= auth.CredentialFreshness {
			return nil, auth.ErrUnavailable
		}
		user = models.User{ID: row.ID, TenantID: row.TenantID, Status: row.Status}
	}
	if user.Status != "active" {
		return nil, fmt.Errorf("user is inactive")
	}
	if user.TenantID != tenantID {
		return nil, fmt.Errorf("token does not belong to this tenant")
	}
	if !hit && len(claims.ClerkUserID) <= 256 {
		a.memberships.Store(claims.ClerkUserID, user, checkedAt)
	}

	return &Identity{
		Method:      "jwt",
		TenantID:    tenantID,
		ClerkUserID: claims.ClerkUserID,
		UserID:      &user.ID,
		Scopes:      strings.Fields(claims.Scope),
	}, nil
}

func (a *Authenticator) authenticateAPIKey(ctx context.Context, r *http.Request, tenantID uuid.UUID, explicitHeader bool) (*Identity, error) {
	keyString := r.Header.Get("X-API-Key")
	if keyString == "" && !explicitHeader {
		keyString = r.Header.Get("Authorization")
	}
	if keyString == "" {
		return nil, fmt.Errorf("missing API key")
	}

	info, err := a.apiKeys.ValidateKey(ctx, keyString)
	if err != nil {
		return nil, err
	}
	if info.TenantID != tenantID {
		// The key is valid but belongs to a different tenant than the one
		// this request was routed to — reject rather than cross-attribute.
		return nil, fmt.Errorf("api key does not belong to this tenant")
	}

	return &Identity{
		Method:   "apikey",
		TenantID: tenantID,
		APIKeyID: &info.ID,
		UserID:   info.UserID,
		Scopes:   info.Scopes,
	}, nil
}
