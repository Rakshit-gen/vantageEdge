package config

import (
	"testing"

	"github.com/lib/pq"
)

func TestPostgresOptionsPreserveSpecialCharacters(t *testing.T) {
	config := DatabaseConfig{
		Host: "/tmp/socket path", Port: 5432, User: "gateway user",
		Password: `some' pass\word sslmode=disable`, Name: "gateway data", SSLMode: "verify-full",
	}
	dsn := config.ConnectionString()
	want := `host='/tmp/socket path' port=5432 user='gateway user' password='some\' pass\\word sslmode=disable' dbname='gateway data' sslmode='verify-full' connect_timeout=5`
	if dsn != want {
		t.Fatalf("incorrect connection option escaping: %q", dsn)
	}
	if _, err := pq.NewConnector(dsn); err != nil {
		t.Fatalf("parse connection options: %v", err)
	}
}

func TestRedisAddressSupportsIPv6(t *testing.T) {
	for _, host := range []string{"::1", "[::1]"} {
		cfg := RedisConfig{Host: host, Port: 6379}
		if got := cfg.Address(); got != "[::1]:6379" {
			t.Fatalf("host %q: address %q", host, got)
		}
	}
}
