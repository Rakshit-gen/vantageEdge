package config

import (
	"flag"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
)

type Config struct {
	App           AppConfig
	ControlPlane  ControlPlaneConfig
	Gateway       GatewayConfig
	Database      DatabaseConfig
	Redis         RedisConfig
	Clerk         ClerkConfig
	RateLimit     RateLimitConfig
	Cache         CacheConfig
	LoadBalancer  LoadBalancerConfig
	Observability ObservabilityConfig
	CORS          CORSConfig
}

type AppConfig struct {
	Env  string
	Name string
}

type ControlPlaneConfig struct {
	Host     string
	Port     int
	GRPCPort int
}

type GatewayConfig struct {
	ConfigSource string
	Host         string
	Port         int
	Domain       string
	// ControlPlaneGRPCAddr is where the gateway's config client dials the
	// control plane's ConfigService (see api/proto/config.proto). When
	// empty, the gateway reads tenant config straight from Postgres
	// instead (see cmd/gateway and internal/gateway/router/dbsource.go).
	ControlPlaneGRPCAddr string
}

type DatabaseConfig struct {
	Host               string
	Port               int
	User               string
	Password           string
	Name               string
	SSLMode            string
	MaxConnections     int
	MaxIdleConnections int
	MaxLifetime        time.Duration
}

type RedisConfig struct {
	Host       string
	Port       int
	Password   string
	DB         int
	MaxRetries int
	PoolSize   int
}

type ClerkConfig struct {
	SecretKey      string
	PublishableKey string
	APIURL         string
	JWKSURL        string
	Issuer         string
	Audience       string
}

type RateLimitConfig struct {
	Enabled       bool
	DefaultRPS    int
	DefaultBurst  int
	FailureMode   string
	FallbackRPS   int
	FallbackBurst int
}

type CacheConfig struct {
	RedisURL   string
	Enabled    bool
	DefaultTTL time.Duration
	MaxSizeMB  int
}

type LoadBalancerConfig struct {
	Strategy            string
	HealthCheckInterval time.Duration
	HealthCheckTimeout  time.Duration
	MaxRetryAttempts    int
}

type ObservabilityConfig struct {
	OTELEnabled          bool
	OTELServiceName      string
	OTELExporterEndpoint string
	MetricsEnabled       bool
	MetricsPort          int
	LogLevel             string
	LogFormat            string
}

type CORSConfig struct {
	AllowedOrigins   []string
	AllowedMethods   []string
	AllowedHeaders   []string
	AllowCredentials bool
}

func Load() (*Config, error) {
	// Load .env file if it exists
	_ = godotenv.Load()

	cfg := &Config{
		App: AppConfig{
			Env:  getEnv("APP_ENV", "development"),
			Name: getEnv("APP_NAME", "VantageEdge"),
		},
		ControlPlane: ControlPlaneConfig{
			Host:     getEnv("CONTROL_PLANE_HOST", "0.0.0.0"),
			Port:     getEnvAsInt("CONTROL_PLANE_PORT", getEnvAsInt("PORT", 8080)),
			GRPCPort: getEnvAsInt("CONTROL_PLANE_GRPC_PORT", 9090),
		},
		Gateway: GatewayConfig{
			ConfigSource:         getEnv("GATEWAY_CONFIG_SOURCE", ""),
			Host:                 getEnv("GATEWAY_HOST", "0.0.0.0"),
			Port:                 getEnvAsInt("GATEWAY_PORT", getEnvAsInt("PORT", 8000)),
			Domain:               getEnv("GATEWAY_DOMAIN", "vantageedge.dev"),
			ControlPlaneGRPCAddr: getEnv("CONTROL_PLANE_GRPC_ADDR", ""),
		},
		Database: DatabaseConfig{
			Host:               getEnv("DB_HOST", "localhost"),
			Port:               getEnvAsInt("DB_PORT", 5432),
			User:               getEnv("DB_USER", "vantageedge"),
			Password:           getEnv("DB_PASSWORD", "changeme"),
			Name:               getEnv("DB_NAME", "vantageedge"),
			SSLMode:            getEnv("DB_SSLMODE", "disable"),
			MaxConnections:     getEnvAsInt("DB_MAX_CONNECTIONS", 25),
			MaxIdleConnections: getEnvAsInt("DB_MAX_IDLE_CONNECTIONS", 5),
			MaxLifetime:        getEnvAsDuration("DB_CONNECTION_MAX_LIFETIME", 5*time.Minute),
		},
		Redis: RedisConfig{
			Host:       getEnv("REDIS_HOST", "localhost"),
			Port:       getEnvAsInt("REDIS_PORT", 6379),
			Password:   getEnv("REDIS_PASSWORD", ""),
			DB:         getEnvAsInt("REDIS_DB", 0),
			MaxRetries: getEnvAsInt("REDIS_MAX_RETRIES", 3),
			PoolSize:   getEnvAsInt("REDIS_POOL_SIZE", 10),
		},
		Clerk: ClerkConfig{
			SecretKey:      getEnv("CLERK_SECRET_KEY", ""),
			PublishableKey: getEnv("CLERK_PUBLISHABLE_KEY", ""),
			APIURL:         getEnv("CLERK_API_URL", "https://api.clerk.com/v1"),
			JWKSURL:        getEnv("CLERK_JWKS_URL", ""),
			Issuer:         getEnv("JWT_ISSUER", ""),
			Audience:       getEnv("JWT_AUDIENCE", ""),
		},
		RateLimit: RateLimitConfig{
			Enabled:       getEnvAsBool("RATE_LIMIT_ENABLED", true),
			DefaultRPS:    getEnvAsInt("RATE_LIMIT_DEFAULT_RPS", 100),
			DefaultBurst:  getEnvAsInt("RATE_LIMIT_DEFAULT_BURST", 200),
			FailureMode:   getEnv("RATE_LIMIT_FAILURE_MODE", ""),
			FallbackRPS:   getEnvAsInt("RATE_LIMIT_FALLBACK_RPS", 10),
			FallbackBurst: getEnvAsInt("RATE_LIMIT_FALLBACK_BURST", 10),
		},
		Cache: CacheConfig{
			Enabled:    getEnvAsBool("CACHE_ENABLED", getEnv("APP_ENV", "development") != "production"),
			RedisURL:   getEnv("CACHE_REDIS_URL", ""),
			DefaultTTL: getEnvAsDuration("CACHE_DEFAULT_TTL", 5*time.Minute),
			MaxSizeMB:  getEnvAsInt("CACHE_MAX_SIZE_MB", 512),
		},
		LoadBalancer: LoadBalancerConfig{
			Strategy:            getEnv("LB_STRATEGY", "round_robin"),
			HealthCheckInterval: getEnvAsDuration("LB_HEALTH_CHECK_INTERVAL", 10*time.Second),
			HealthCheckTimeout:  getEnvAsDuration("LB_HEALTH_CHECK_TIMEOUT", 5*time.Second),
			MaxRetryAttempts:    getEnvAsInt("LB_MAX_RETRY_ATTEMPTS", 3),
		},
		Observability: ObservabilityConfig{
			OTELEnabled:     getEnvAsBool("OTEL_ENABLED", true),
			OTELServiceName: getEnv("OTEL_SERVICE_NAME", "vantageedge"),
			// Jaeger's OTLP/HTTP receiver, not the legacy Thrift collector
			// port (14268): the OTel Go SDK exports via OTLP, and the
			// otel-go Jaeger Thrift exporter that used to pair with that
			// port has been removed upstream.
			OTELExporterEndpoint: getEnv("OTEL_EXPORTER_ENDPOINT", "jaeger:4318"),
			MetricsEnabled:       getEnvAsBool("METRICS_ENABLED", true),
			MetricsPort:          getEnvAsInt("METRICS_PORT", 9091),
			LogLevel:             getEnv("LOG_LEVEL", "info"),
			LogFormat:            getEnv("LOG_FORMAT", "json"),
		},
		CORS: func() CORSConfig {
			env := getEnv("APP_ENV", "development")
			var defaultOrigins []string
			if os.Getenv("CORS_ALLOWED_ORIGINS") != "" {
				defaultOrigins = getEnvAsSlice("CORS_ALLOWED_ORIGINS", []string{})
			} else if env == "production" {
				// No safe default in production: a wildcard origin combined
				// with AllowCredentials lets any site read authenticated
				// responses cross-origin. Force an explicit, empty list so
				// CORS_ALLOWED_ORIGINS must be set deliberately.
				defaultOrigins = []string{}
			} else {
				defaultOrigins = []string{"http://localhost:3000", "https://vantageedge.vercel.app"}
			}
			return CORSConfig{
				AllowedOrigins:   defaultOrigins,
				AllowedMethods:   getEnvAsSlice("CORS_ALLOWED_METHODS", []string{"GET", "POST", "PUT", "DELETE", "OPTIONS", "PATCH"}),
				AllowedHeaders:   getEnvAsSlice("CORS_ALLOWED_HEADERS", []string{"Authorization", "Content-Type", "X-API-Key", "X-Tenant-ID"}),
				AllowCredentials: getEnvAsBool("CORS_ALLOW_CREDENTIALS", true),
			}
		}(),
	}

	return cfg, nil
}

// Validate checks the fields required by the HTTP-facing services
// (control-plane and gateway): Clerk/JWT verification, database, cache,
// and (in production) CORS/secret hygiene.
//
// Load() previously called this unconditionally, which meant cmd/migrator
// — a one-shot SQL runner with no use for Clerk credentials, JWT
// verification, or CORS — failed to start without CLERK_SECRET_KEY and
// CLERK_JWKS_URL set. That's how the CI integration job's migration step
// failed: it configured DB_*/REDIS_* for the migrator and had no reason to
// also configure Clerk. Callers that actually need these guarantees (see
// cmd/control-plane and cmd/gateway) call Validate() explicitly.
func (c *Config) Validate() error {
	if c.Clerk.SecretKey == "" {
		return fmt.Errorf("CLERK_SECRET_KEY is required")
	}

	if c.Clerk.JWKSURL == "" {
		return fmt.Errorf("CLERK_JWKS_URL is required (found under your Clerk instance's API Keys page, typically https://<your-instance>.clerk.accounts.dev/.well-known/jwks.json)")
	}

	if c.Database.Host == "" {
		return fmt.Errorf("DB_HOST is required")
	}

	if c.Redis.Host == "" {
		return fmt.Errorf("REDIS_HOST is required")
	}

	switch c.RateLimit.FailureMode {
	case "", "open", "closed":
	case "local":
		if c.RateLimit.FallbackRPS <= 0 || c.RateLimit.FallbackBurst <= 0 {
			return fmt.Errorf("local rate-limit fallback requires positive rate and burst")
		}
	default:
		return fmt.Errorf("RATE_LIMIT_FAILURE_MODE must be open, closed, or local")
	}

	if c.App.Env == "production" {
		if c.Database.Password == "" || c.Database.Password == "changeme" || c.Database.Password == "changeme_db_password" {
			return fmt.Errorf("DB_PASSWORD must be set to a non-default value in production")
		}
		for _, origin := range c.CORS.AllowedOrigins {
			if origin == "*" {
				return fmt.Errorf("CORS_ALLOWED_ORIGINS cannot be \"*\" in production, especially with credentials enabled")
			}
		}
		if len(c.CORS.AllowedOrigins) == 0 {
			return fmt.Errorf("CORS_ALLOWED_ORIGINS must be set explicitly in production")
		}
	}

	return nil
}

// BindConfigSourceFlag lets startup commands override the environment default.
func (c *Config) BindConfigSourceFlag(flags *flag.FlagSet) {
	flags.StringVar(&c.Gateway.ConfigSource, "config-source", c.Gateway.ConfigSource,
		"gateway configuration source: grpc or postgres")
}

// ConfigRPCEnabled resolves the configuration topology before listeners start.
func (c *Config) ConfigRPCEnabled() (bool, error) {
	switch c.Gateway.ConfigSource {
	case "", "grpc":
		return true, nil
	case "postgres":
		if c.Gateway.ControlPlaneGRPCAddr != "" {
			return false, fmt.Errorf("unset CONTROL_PLANE_GRPC_ADDR when GATEWAY_CONFIG_SOURCE=postgres")
		}
		if c.App.Env == "production" && c.Database.SSLMode != "verify-full" {
			return false, fmt.Errorf("GATEWAY_CONFIG_SOURCE=postgres requires DB_SSLMODE=verify-full in production")
		}
		return false, nil
	default:
		return false, fmt.Errorf("GATEWAY_CONFIG_SOURCE must be grpc or postgres")
	}
}

func (c *DatabaseConfig) ConnectionString() string {
	return fmt.Sprintf(
		"host=%s port=%d user=%s password=%s dbname=%s sslmode=%s connect_timeout=5",
		quotePostgresOption(c.Host), c.Port, quotePostgresOption(c.User),
		quotePostgresOption(c.Password), quotePostgresOption(c.Name), quotePostgresOption(c.SSLMode),
	)
}

var postgresOptionEscaper = strings.NewReplacer(`\`, `\\`, "'", `\'`)

func quotePostgresOption(value string) string {
	return "'" + postgresOptionEscaper.Replace(value) + "'"
}

func (c *RedisConfig) Address() string {
	host := strings.TrimPrefix(strings.TrimSuffix(c.Host, "]"), "[")
	return net.JoinHostPort(host, strconv.Itoa(c.Port))
}

// ConnectionURL uses verified Redis TLS in production.
func (c *RedisConfig) ConnectionURL(production bool) string {
	scheme := "redis"
	if production {
		scheme = "rediss"
	}
	address := url.URL{Scheme: scheme, Host: c.Address(), Path: "/" + strconv.Itoa(c.DB)}
	if c.Password != "" {
		address.User = url.UserPassword("", c.Password)
	}
	return address.String()
}

// Helper functions

func getEnv(key, defaultValue string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return defaultValue
}

func getEnvAsInt(key string, defaultValue int) int {
	if value := os.Getenv(key); value != "" {
		if intValue, err := strconv.Atoi(value); err == nil {
			return intValue
		}
	}
	return defaultValue
}

func getEnvAsBool(key string, defaultValue bool) bool {
	if value := os.Getenv(key); value != "" {
		if boolValue, err := strconv.ParseBool(value); err == nil {
			return boolValue
		}
	}
	return defaultValue
}

func getEnvAsDuration(key string, defaultValue time.Duration) time.Duration {
	if value := os.Getenv(key); value != "" {
		if duration, err := time.ParseDuration(value); err == nil {
			return duration
		}
	}
	return defaultValue
}

func getEnvAsSlice(key string, defaultValue []string) []string {
	if value := os.Getenv(key); value != "" {
		var result []string
		for _, item := range splitAndTrim(value, ",") {
			if item != "" {
				result = append(result, item)
			}
		}
		return result
	}
	return defaultValue
}

func splitAndTrim(s, sep string) []string {
	var result []string
	for _, item := range split(s, sep) {
		if trimmed := trim(item); trimmed != "" {
			result = append(result, trimmed)
		}
	}
	return result
}

func split(s, sep string) []string {
	var result []string
	current := ""
	for _, char := range s {
		if string(char) == sep {
			result = append(result, current)
			current = ""
		} else {
			current += string(char)
		}
	}
	if current != "" {
		result = append(result, current)
	}
	return result
}

func trim(s string) string {
	start := 0
	end := len(s)
	for start < end && (s[start] == ' ' || s[start] == '\t' || s[start] == '\n') {
		start++
	}
	for end > start && (s[end-1] == ' ' || s[end-1] == '\t' || s[end-1] == '\n') {
		end--
	}
	return s[start:end]
}
