package ratelimit

import (
	"context"
	"strconv"
	"testing"
	"time"
)

func TestMemoryLimiter_AllowsUpToBurstThenBlocks(t *testing.T) {
	l := NewMemoryLimiter()
	ctx := context.Background()

	// A very low refill rate means, within this test's timeframe, only the
	// initial burst capacity is available.
	const rps = 0.001
	const burst = 3

	for i := 0; i < burst; i++ {
		result, err := l.Allow(ctx, "tenant:route:user", rps, burst)
		if err != nil {
			t.Fatalf("Allow() error: %v", err)
		}
		if !result.Allowed {
			t.Fatalf("request %d: expected allowed, got denied", i)
		}
	}

	result, err := l.Allow(ctx, "tenant:route:user", rps, burst)
	if err != nil {
		t.Fatalf("Allow() error: %v", err)
	}
	if result.Allowed {
		t.Fatal("expected request beyond burst capacity to be denied")
	}
	if result.RetryAfter <= 0 {
		t.Error("expected a positive RetryAfter when denied")
	}
}

func TestMemoryLimiter_KeysAreIndependent(t *testing.T) {
	l := NewMemoryLimiter()
	ctx := context.Background()

	// Exhaust one key's bucket.
	if _, err := l.Allow(ctx, "tenant-a:route", 0.001, 1); err != nil {
		t.Fatalf("Allow() error: %v", err)
	}
	deniedForA, err := l.Allow(ctx, "tenant-a:route", 0.001, 1)
	if err != nil {
		t.Fatalf("Allow() error: %v", err)
	}
	if deniedForA.Allowed {
		t.Fatal("expected tenant-a's bucket to be exhausted")
	}

	// A different key must not be affected.
	allowedForB, err := l.Allow(ctx, "tenant-b:route", 0.001, 1)
	if err != nil {
		t.Fatalf("Allow() error: %v", err)
	}
	if !allowedForB.Allowed {
		t.Fatal("expected tenant-b's independent bucket to allow its first request")
	}
}

// Raising a route's burst must take effect right away, not after the old
// bucket happens to be evicted.
func TestMemoryLimiter_PicksUpChangedPolicy(t *testing.T) {
	l := NewMemoryLimiter()
	ctx := context.Background()
	key := "tenant:route:user"

	if r, _ := l.Allow(ctx, key, 0.001, 1); !r.Allowed {
		t.Fatal("first request under burst 1 should be allowed")
	}
	if r, _ := l.Allow(ctx, key, 0.001, 1); r.Allowed {
		t.Fatal("second request under burst 1 should be denied")
	}
	if r, _ := l.Allow(ctx, key, 0.001, 5); !r.Allowed {
		t.Fatal("request after raising burst to 5 should be allowed")
	}
}

func TestMemoryLimiter_RetryAfterCountsPartialRefill(t *testing.T) {
	l := NewMemoryLimiter()
	ctx := context.Background()
	const rps, burst = 10.0, 1 // one token every 100ms

	l.Allow(ctx, "k", rps, burst)
	time.Sleep(60 * time.Millisecond) // about 0.6 of a token back
	r, _ := l.Allow(ctx, "k", rps, burst)
	if r.Allowed {
		t.Skip("scheduler slept past a full token; nothing to check")
	}
	if r.RetryAfter <= 0 || r.RetryAfter >= 60*time.Millisecond {
		t.Fatalf("RetryAfter = %v, want under 60ms (the rest of the token), not the full 100ms", r.RetryAfter)
	}
}

func TestMemoryLimiterDeniesNewKeysAtCapacity(t *testing.T) {
	limiter := NewMemoryLimiter()
	ctx := context.Background()
	for i := range maxMemoryBuckets {
		if result, err := limiter.Allow(ctx, strconv.Itoa(i), 0.001, 1); err != nil || !result.Allowed {
			t.Fatalf("bucket %d: result=%+v err=%v", i, result, err)
		}
	}
	for _, key := range []string{"new", "0"} {
		if result, err := limiter.Allow(ctx, key, 0.001, 1); err != nil || result.Allowed {
			t.Fatalf("capacity or exhausted bucket admitted %q: result=%+v err=%v", key, result, err)
		}
	}
	if got := len(limiter.buckets); got != maxMemoryBuckets {
		t.Fatalf("got %d buckets", got)
	}
}
