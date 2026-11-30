package database

import (
	"testing"

	"github.com/vantageedge/backend/pkg/config"
	"github.com/vantageedge/backend/pkg/logger"
)

func TestOpenDoesNotDependOnReachabilityAndAppliesPoolLimit(t *testing.T) {
	db, err := Open(&config.DatabaseConfig{
		Host: "unreachable.invalid", Port: 5432, Name: "test",
		SSLMode: "verify-full", MaxConnections: 2, MaxIdleConnections: 1,
	}, logger.New("error", "json"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	stats := db.Stats()
	if stats.OpenConnections != 0 || stats.MaxOpenConnections != 2 {
		t.Fatalf("unexpected startup pool stats: %+v", stats)
	}
}
