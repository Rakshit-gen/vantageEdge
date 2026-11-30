package redis

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

type Client struct {
	client *redis.Client
}

func NewClient(redisURL string) (*Client, error) {
	client, err := openClient(redisURL, false)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.client.Ping(ctx).Err(); err != nil {
		client.Close()
		return nil, fmt.Errorf("failed to connect to redis: %w", err)
	}
	return client, nil
}

// NewBoundedClient opens a client that can recover from startup outages and
// does not retry a command whose outcome may be ambiguous.
func NewBoundedClient(redisURL string) (*Client, error) {
	return openClient(redisURL, true)
}

// NewIsolatedCacheClient rejects response caches sharing the quota Redis
// endpoint. Operators must provision distinct instances behind these names.
func NewIsolatedCacheClient(quotaURL, cacheURL string) (*Client, error) {
	quota, err := redis.ParseURL(quotaURL)
	if err != nil {
		return nil, fmt.Errorf("invalid quota Redis URL")
	}
	cache, err := redis.ParseURL(cacheURL)
	if err != nil || cacheURL == "" {
		return nil, fmt.Errorf("CACHE_REDIS_URL must specify a dedicated Redis instance")
	}
	normalize := func(address string) string {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return address
		}
		if ip := net.ParseIP(host); ip != nil {
			host = ip.String()
		}
		return net.JoinHostPort(strings.ToLower(strings.TrimSuffix(host, ".")), port)
	}
	if quota.Network == cache.Network && normalize(quota.Addr) == normalize(cache.Addr) {
		return nil, fmt.Errorf("response cache and quota Redis endpoints must differ")
	}
	return NewBoundedClient(cacheURL)
}

func openClient(redisURL string, bounded bool) (*Client, error) {
	if redisURL == "" {
		return nil, fmt.Errorf("redis URL is empty")
	}

	opts, err := redis.ParseURL(redisURL)
	if err != nil {
		return nil, fmt.Errorf("failed to parse redis URL: %w", err)
	}

	if bounded {
		opts.ContextTimeoutEnabled = true
		opts.DialTimeout = 250 * time.Millisecond
		opts.ReadTimeout = 250 * time.Millisecond
		opts.WriteTimeout = 250 * time.Millisecond
		opts.PoolTimeout = 250 * time.Millisecond
		opts.MaxRetries = -1
	}
	return &Client{client: redis.NewClient(opts)}, nil
}

// Get retrieves a value from cache
func (c *Client) Get(ctx context.Context, key string) (string, error) {
	val, err := c.client.Get(ctx, key).Result()
	if err != nil {
		if err == redis.Nil {
			return "", nil // Key doesn't exist
		}
		return "", err
	}
	return val, nil
}

// Set stores a value in cache with optional expiration
func (c *Client) Set(ctx context.Context, key string, value interface{}, ttl time.Duration) error {
	data, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("failed to marshal value: %w", err)
	}

	return c.client.Set(ctx, key, data, ttl).Err()
}

// GetBytes retrieves a raw value from cache without any JSON envelope.
// ok is false on a cache miss (no error).
func (c *Client) GetBytes(ctx context.Context, key string) ([]byte, bool, error) {
	val, err := c.client.Get(ctx, key).Bytes()
	if err != nil {
		if err == redis.Nil {
			return nil, false, nil
		}
		return nil, false, err
	}
	return val, true, nil
}

// SetBytes stores a raw value in cache without any JSON envelope.
func (c *Client) SetBytes(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	return c.client.Set(ctx, key, value, ttl).Err()
}

// Eval runs a Lua script against Redis, used for atomic rate-limit
// check-and-decrement operations.
func (c *Client) Eval(ctx context.Context, script string, keys []string, args ...interface{}) (interface{}, error) {
	return c.client.Eval(ctx, script, keys, args...).Result()
}

// GetJSON retrieves and unmarshals a JSON value from cache
func (c *Client) GetJSON(ctx context.Context, key string, dest interface{}) error {
	val, err := c.client.Get(ctx, key).Result()
	if err != nil {
		if err == redis.Nil {
			return fmt.Errorf("key not found")
		}
		return err
	}

	return json.Unmarshal([]byte(val), dest)
}

// Delete removes a key from cache
func (c *Client) Delete(ctx context.Context, keys ...string) error {
	if len(keys) == 0 {
		return nil
	}
	return c.client.Del(ctx, keys...).Err()
}

// Exists checks if a key exists in cache
func (c *Client) Exists(ctx context.Context, key string) (bool, error) {
	exists, err := c.client.Exists(ctx, key).Result()
	if err != nil {
		return false, err
	}
	return exists > 0, nil
}

// Increment increments a numeric value
func (c *Client) Increment(ctx context.Context, key string, by int64) (int64, error) {
	return c.client.IncrBy(ctx, key, by).Result()
}

// Decrement decrements a numeric value
func (c *Client) Decrement(ctx context.Context, key string, by int64) (int64, error) {
	return c.client.DecrBy(ctx, key, by).Result()
}

// SetIfNotExists sets a key only if it doesn't exist
func (c *Client) SetIfNotExists(ctx context.Context, key string, value interface{}, ttl time.Duration) (bool, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return false, fmt.Errorf("failed to marshal value: %w", err)
	}

	result, err := c.client.SetNX(ctx, key, data, ttl).Result()
	return result, err
}

// Close closes the Redis connection
func (c *Client) Close() error {
	return c.client.Close()
}

// FlushAll clears all keys in Redis (use carefully!)
func (c *Client) FlushAll(ctx context.Context) error {
	return c.client.FlushAll(ctx).Err()
}

// Keys returns all keys matching a pattern
func (c *Client) Keys(ctx context.Context, pattern string) ([]string, error) {
	return c.client.Keys(ctx, pattern).Result()
}

func (c *Client) Ping(ctx context.Context) error {
	return c.client.Ping(ctx).Err()
}
