// cache.go implements the gateway's response cache.
//
// The previous Cache type stored raw []byte under a caller-supplied key
// with no notion of *what* was cached or *who* it was cached for. Wiring
// that naively into route-level caching (cache_key_pattern: "path+query")
// would be a cross-user data leak: two different authenticated users
// hitting the same jwt_required route with the same path+query would be
// served each other's cached response, because nothing distinguished them
// in the key. ResponseCache fixes this by requiring the caller to fold the
// resolved Identity into the cache key for any non-public route (see
// router.go's cacheKey helper) and by caching the full response (status +
// headers + body) rather than just a body blob.
package middleware

import (
	"container/list"
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	redispkg "github.com/vantageedge/backend/internal/cache/redis"
)

// CachedResponse is what gets stored per cache key.
type CachedResponse struct {
	StatusCode int                 `json:"status_code"`
	Header     map[string][]string `json:"header"`
	Body       []byte              `json:"body"`
	ReceivedAt time.Time           `json:"received_at"`
	ExpiresAt  time.Time           `json:"expires_at"`
	InitialAge time.Duration       `json:"initial_age"`
}

// byteStore is the minimal storage interface both cache backends satisfy.
type byteStore interface {
	Get(ctx context.Context, key string) ([]byte, bool, error)
	Set(ctx context.Context, key string, data []byte, ttl time.Duration) error
}

// ResponseCache is the gateway-facing cache API; it JSON-encodes
// CachedResponse and delegates raw storage to a byteStore.
type ResponseCache struct {
	store byteStore
	mu    sync.Mutex
	fills map[string]chan struct{}
}

func NewResponseCache(store byteStore) *ResponseCache {
	return &ResponseCache{store: store, fills: make(map[string]chan struct{})}
}

func (c *ResponseCache) Get(ctx context.Context, key string) (*CachedResponse, bool) {
	raw, ok, err := c.store.Get(ctx, key)
	if err != nil || !ok || len(raw) > maxEncodedResponseBytes {
		// A cache backend error must never fail the request — treat it as
		// a miss and fall through to the origin.
		return nil, false
	}
	var resp CachedResponse
	if err := json.Unmarshal(raw, &resp); err != nil || (!resp.ExpiresAt.IsZero() && !time.Now().Before(resp.ExpiresAt)) {
		return nil, false
	}
	return &resp, true
}

func (c *ResponseCache) Set(ctx context.Context, key string, resp *CachedResponse, ttl time.Duration) {
	raw, err := json.Marshal(resp)
	if err != nil || len(raw) > maxEncodedResponseBytes || ttl <= 0 {
		return
	}
	// Best-effort: a failed cache write must not fail the request that
	// already succeeded against the origin.
	_ = c.store.Set(ctx, key, raw, ttl)
}

const maxEncodedResponseBytes = 3 << 20

// BeginFill admits one leader per key, bounded across all pending fills.
// Followers wait for the cache write and never receive a shared raw response.
func (c *ResponseCache) BeginFill(key string) (finish func(), ready <-chan struct{}) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if pending := c.fills[key]; pending != nil {
		return nil, pending
	}
	if len(c.fills) >= 1024 {
		return nil, nil
	}
	done := make(chan struct{})
	c.fills[key] = done
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.fills, key)
		close(done)
	}, nil
}

type memoryEntry struct {
	key       string
	data      []byte
	expiresAt time.Time
}

// MemoryStore is the bounded development-only cache. Eviction is LRU.
type MemoryStore struct {
	mu                          sync.Mutex
	entries                     map[string]*list.Element
	lru                         list.List
	bytes, maxBytes, maxEntries int
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{entries: make(map[string]*list.Element), maxBytes: 64 << 20, maxEntries: 4096}
}

func (s *MemoryStore) remove(element *list.Element) {
	entry := element.Value.(memoryEntry)
	s.bytes -= len(entry.key) + len(entry.data)
	delete(s.entries, entry.key)
	s.lru.Remove(element)
}

func (s *MemoryStore) Get(_ context.Context, key string) ([]byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	element := s.entries[key]
	if element == nil {
		return nil, false, nil
	}
	entry := element.Value.(memoryEntry)
	if !time.Now().Before(entry.expiresAt) {
		s.remove(element)
		return nil, false, nil
	}
	s.lru.MoveToFront(element)
	return entry.data, true, nil
}

func (s *MemoryStore) Set(_ context.Context, key string, data []byte, ttl time.Duration) error {
	size := len(key) + len(data)
	if size > s.maxBytes || ttl <= 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing := s.entries[key]; existing != nil {
		s.remove(existing)
	}
	for len(s.entries) >= s.maxEntries || s.bytes+size > s.maxBytes {
		s.remove(s.lru.Back())
	}
	s.entries[key] = s.lru.PushFront(memoryEntry{key: key, data: data, expiresAt: time.Now().Add(ttl)})
	s.bytes += size
	return nil
}

// --- Redis backend (production / multi-replica) ---

// RedisStore adapts internal/cache/redis.Client (raw byte Get/Set) to
// byteStore.
type RedisStore struct {
	client *redispkg.Client
}

func NewRedisStore(client *redispkg.Client) *RedisStore {
	return &RedisStore{client: client}
}

func (s *RedisStore) Get(ctx context.Context, key string) ([]byte, bool, error) {
	return s.client.GetBytes(ctx, key)
}

func (s *RedisStore) Set(ctx context.Context, key string, data []byte, ttl time.Duration) error {
	return s.client.SetBytes(ctx, key, data, ttl)
}

// BuildCacheKey builds a namespaced cache key. identityKey must be folded
// in for any non-public route so responses are never shared across
// distinct callers (see the package doc comment above).
func BuildCacheKey(tenantID, routeID, identityKey, pattern, path, query string) string {
	switch pattern {
	case "path":
		return fmt.Sprintf("resp:v3:%s:%s:%q:%s", tenantID, routeID, identityKey, path)
	default: // "path+query" and any unrecognized pattern default to the safer choice
		return fmt.Sprintf("resp:v3:%s:%s:%q:%s?%s", tenantID, routeID, identityKey, path, query)
	}
}
