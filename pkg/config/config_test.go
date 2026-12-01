package config

import (
	"flag"
	"testing"
)

func TestConfigRPCMode(t *testing.T) {
	for _, tt := range []struct {
		name, source, sslMode, grpcAddr string
		wantEnabled, wantError          bool
	}{
		{name: "production default uses RPC", wantEnabled: true},
		{name: "verified database disables RPC", source: "postgres", sslMode: "verify-full"},
		{name: "plaintext database fails", source: "postgres", sslMode: "disable", wantError: true},
		{name: "unverified TLS fails", source: "postgres", sslMode: "require", wantError: true},
		{name: "ambiguous topology fails", source: "postgres", sslMode: "verify-full", grpcAddr: "control-plane:9090", wantError: true},
		{name: "invalid mode fails", source: "other", wantError: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := Config{App: AppConfig{Env: "production"}, Gateway: GatewayConfig{
				ConfigSource: tt.source, ControlPlaneGRPCAddr: tt.grpcAddr,
			}, Database: DatabaseConfig{SSLMode: tt.sslMode}}
			enabled, err := cfg.ConfigRPCEnabled()
			if enabled != tt.wantEnabled || (err != nil) != tt.wantError {
				t.Fatalf("enabled=%v err=%v", enabled, err)
			}
		})
	}
}

func TestManagedHTTPPortFallback(t *testing.T) {
	t.Setenv("PORT", "12345")
	t.Setenv("GATEWAY_PORT", "")
	t.Setenv("CONTROL_PLANE_PORT", "")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Gateway.Port != 12345 || cfg.ControlPlane.Port != 12345 {
		t.Fatalf("gateway=%d control plane=%d", cfg.Gateway.Port, cfg.ControlPlane.Port)
	}
	t.Setenv("GATEWAY_PORT", "8000")
	cfg, err = Load()
	if err != nil || cfg.Gateway.Port != 8000 {
		t.Fatalf("explicit port precedence failed: %+v, %v", cfg, err)
	}
}

func TestConfigSourceFlagOverridesEnvironmentAndKeepsTLSValidation(t *testing.T) {
	t.Setenv("GATEWAY_CONFIG_SOURCE", "grpc")
	t.Setenv("CONTROL_PLANE_GRPC_ADDR", "")
	t.Setenv("APP_ENV", "production")
	t.Setenv("DB_SSLMODE", "require")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	flags := flag.NewFlagSet("gateway", flag.ContinueOnError)
	cfg.BindConfigSourceFlag(flags)
	if err := flags.Parse([]string{"--config-source=postgres"}); err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.ConfigRPCEnabled(); err == nil {
		t.Fatal("flag bypassed hostname verification requirement")
	}
	cfg.Database.SSLMode = "verify-full"
	if enabled, err := cfg.ConfigRPCEnabled(); err != nil || enabled {
		t.Fatalf("PostgreSQL mode got enabled=%v err=%v", enabled, err)
	}
}
