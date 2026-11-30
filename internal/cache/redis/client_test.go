package redis

import "testing"

func TestResponseCacheRequiresAnIsolatedRedisEndpoint(t *testing.T) {
	for _, cache := range []string{"", "redis://QUOTA.test.:6379/2", "redis://quota.test"} {
		client, err := NewIsolatedCacheClient("redis://quota.test:6379/0", cache)
		if client != nil || err == nil {
			t.Fatalf("shared or missing endpoint %q accepted", cache)
		}
	}
	client, err := NewIsolatedCacheClient("redis://quota.test:6379/0", "redis://cache.test:6379/0")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
}
