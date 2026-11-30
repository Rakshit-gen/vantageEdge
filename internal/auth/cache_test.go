package auth

import (
	"strconv"
	"testing"
	"time"
)

func TestCredentialCacheBoundedAndNonSliding(t *testing.T) {
	cache := NewCredentialCache[int]()
	now := time.Now()
	cache.Store("old", 1, now)
	for i := range cache.capacity {
		cache.Store(strconv.Itoa(i), i, now)
	}
	if _, ok := cache.Get("old", now); ok || len(cache.entries) != cache.capacity {
		t.Fatalf("capacity eviction failed, %d entries", len(cache.entries))
	}
	cache.Store("new", 2, now)
	cache.Store("new", 1, now.Add(-time.Second))
	if got, ok := cache.Get("new", now.Add(4*time.Second)); !ok || got != 2 {
		t.Fatalf("newer positive overwritten: %v, %v", got, ok)
	}
	if _, ok := cache.Get("new", now.Add(CredentialFreshness)); ok {
		t.Fatal("cache hit extended the freshness deadline")
	}
}
