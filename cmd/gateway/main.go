package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/vantageedge/backend/internal/auth/apikey"
	authjwt "github.com/vantageedge/backend/internal/auth/jwt"
	redispkg "github.com/vantageedge/backend/internal/cache/redis"
	"github.com/vantageedge/backend/internal/configtls"
	"github.com/vantageedge/backend/internal/egress"
	"github.com/vantageedge/backend/internal/gateway/configclient"
	"github.com/vantageedge/backend/internal/gateway/ingress"
	"github.com/vantageedge/backend/internal/gateway/middleware"
	"github.com/vantageedge/backend/internal/gateway/proxy"
	"github.com/vantageedge/backend/internal/gateway/router"
	"github.com/vantageedge/backend/internal/loadbalancer"
	"github.com/vantageedge/backend/internal/observability"
	"github.com/vantageedge/backend/internal/ratelimit"
	"github.com/vantageedge/backend/internal/repository"
	"github.com/vantageedge/backend/pkg/config"
	"github.com/vantageedge/backend/pkg/database"
	"github.com/vantageedge/backend/pkg/logger"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		fmt.Printf("Failed to load config: %v\n", err)
		os.Exit(1)
	}
	flags := flag.NewFlagSet(os.Args[0], flag.ExitOnError)
	cfg.BindConfigSourceFlag(flags)
	flags.Parse(os.Args[1:])
	if err := cfg.Validate(); err != nil {
		fmt.Printf("Invalid config: %v\n", err)
		os.Exit(1)
	}

	log := logger.New(cfg.Observability.LogLevel, cfg.Observability.LogFormat)
	log.Info().Msg("Starting API Gateway")

	production := cfg.App.Env == "production"
	rpcEnabled, err := cfg.ConfigRPCEnabled()
	if err != nil {
		log.Fatal().Err(err).Msg("Invalid configuration topology")
	}
	var rpcCredentials credentials.TransportCredentials
	if rpcEnabled {
		rpcCredentials, err = configtls.Load(production, false)
		if err != nil {
			log.Fatal().Err(err).Msg("Invalid configuration RPC transport")
		}
	}

	if rpcEnabled && (production || cfg.Gateway.ConfigSource == "grpc" || rpcCredentials != nil) && cfg.Gateway.ControlPlaneGRPCAddr == "" {
		log.Fatal().Msg("CONTROL_PLANE_GRPC_ADDR is required with configuration RPC TLS")
	}

	var ingressPolicy *ingress.Policy
	var upstreamPolicy *egress.Policy
	if production {
		ingressPolicy, err = ingress.New(cfg.Gateway.Domain, os.Getenv("GATEWAY_TRUSTED_PROXY_CIDRS"))
		if err != nil {
			log.Fatal().Err(err).Msg("Invalid ingress policy")
		}
		upstreamPolicy, err = egress.New(os.Getenv("UPSTREAM_PRIVATE_CIDRS"), os.Getenv("UPSTREAM_EXTRA_PORTS"))
		if err != nil {
			log.Fatal().Err(err).Msg("Invalid upstream egress policy")
		}
	}

	db, err := database.New(&cfg.Database, log)
	if err != nil {
		log.Fatal().Err(err).Msg("Failed to connect to database")
	}
	defer db.Close()

	analyticsConfig := cfg.Database
	analyticsConfig.MaxConnections = 2
	analyticsConfig.MaxIdleConnections = 1
	analyticsDB, err := database.Open(&analyticsConfig, log)
	if err != nil {
		log.Fatal().Err(err).Msg("Invalid analytics database configuration")
	}
	defer analyticsDB.Close()

	repos := repository.New(db)

	rootCtx, rootCancel := context.WithCancel(context.Background())
	defer rootCancel()

	shutdownTracing, err := observability.InitTracing(rootCtx, "vantageedge-gateway", cfg.Observability.OTELExporterEndpoint, cfg.Observability.OTELEnabled)
	if err != nil {
		log.Warn().Err(err).Msg("Failed to initialize tracing; continuing without it")
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := shutdownTracing(ctx); err != nil {
			log.Warn().Err(err).Msg("Failed to flush trace exporter on shutdown")
		}
	}()

	newJWTValidator := authjwt.NewJWTValidator
	if production {
		newJWTValidator = authjwt.NewProductionValidator
	}
	jwtValidator, err := newJWTValidator(rootCtx, cfg.Clerk.JWKSURL, cfg.Clerk.Issuer, cfg.Clerk.Audience)
	if err != nil {
		log.Fatal().Err(err).Msg("Failed to initialize JWT validator from Clerk JWKS")
	}
	apiKeyValidator := apikey.NewCachedValidator(repos)
	authenticator := middleware.NewCachedAuthenticator(jwtValidator, apiKeyValidator, repos.User)

	var limiter ratelimit.Limiter
	var respCache *middleware.ResponseCache
	redisURL := cfg.Redis.ConnectionURL(production)
	openRedis := redispkg.NewClient
	if production {
		openRedis = redispkg.NewBoundedClient
	}
	redisClient, err := openRedis(redisURL)
	if err != nil {
		if production {
			log.Fatal().Err(err).Msg("Invalid Redis configuration")
		}
		log.Warn().Err(err).Msg("Redis unavailable; using development memory stores")
		limiter = ratelimit.NewMemoryLimiter()
		if cfg.Cache.Enabled {
			respCache = middleware.NewResponseCache(middleware.NewMemoryStore())
		}
	} else {
		defer redisClient.Close()
		limiter = ratelimit.NewRedisLimiter(redisClient)
		if cfg.Cache.Enabled && !production {
			respCache = middleware.NewResponseCache(middleware.NewRedisStore(redisClient))
		}
	}

	if production && cfg.Cache.Enabled {
		cacheClient, err := redispkg.NewIsolatedCacheClient(redisURL, cfg.Cache.RedisURL)
		if err != nil {
			log.Fatal().Err(err).Msg("Invalid production response cache configuration")
		}
		defer cacheClient.Close()
		respCache = middleware.NewResponseCache(middleware.NewRedisStore(cacheClient))
	}

	reverseProxy := proxy.NewReverseProxyWithPolicy(60*time.Second, upstreamPolicy)
	metrics := observability.NewMetrics("vantageedge_gateway")
	metrics.RegisterUsageDrops(apiKeyValidator.DroppedUsage)
	healthChecker := loadbalancer.NewHealthCheckerWithPolicy(log, cfg.LoadBalancer.HealthCheckInterval, upstreamPolicy)

	// Tenant/route/origin config comes from the control plane's gRPC
	// ConfigService when CONTROL_PLANE_GRPC_ADDR is set (with push
	// invalidation), otherwise straight from Postgres on a short TTL — the
	// latter for single-port hosts where the control plane's gRPC port
	// isn't reachable from the gateway. repos is already open for the
	// request-log write path either way.
	if rpcCredentials == nil {
		rpcCredentials = insecure.NewCredentials()
	}

	reportReadiness := func(dependency string, unavailable bool) {
		if unavailable {
			log.Warn().Str("dependency", dependency).Msg("Readiness dependency unavailable")
			return
		}
		log.Info().Str("dependency", dependency).Msg("Readiness dependency recovered")
	}
	checks := []func(context.Context) error{observability.ReadinessCheck("postgres", db.HealthCheck, reportReadiness)}
	if production {
		checks = append(checks, observability.ReadinessCheck("quota_redis", redisClient.Ping, reportReadiness))
	}
	var configCache *router.ConfigCache
	if addr := cfg.Gateway.ControlPlaneGRPCAddr; addr != "" {
		configClient, err := configclient.NewClientWithCredentials(addr, log, rpcCredentials)
		if err != nil {
			log.Fatal().Err(err).Msg("Failed to create control plane config client")
		}
		defer configClient.Close()
		checks = append(checks, observability.ReadinessCheck("configuration_rpc", configClient.HealthCheck, reportReadiness))
		configCache = router.NewConfigCache(router.NewGRPCSource(configClient), 5*time.Second)
		go configClient.WatchInvalidations(rootCtx, configCache.Invalidate)
		log.Info().Str("addr", addr).Msg("Config source: control plane gRPC")
	} else {
		configCache = router.NewConfigCache(router.NewDBSource(repos), 5*time.Second)
		log.Info().Msg("Config source: direct database (TTL only, no push invalidation)")
	}

	handler := router.New(cfg, &repository.Repository{Request: repository.NewRequestLogRepository(analyticsDB)}, router.Deps{
		ShutdownContext: rootCtx,
		Ingress:         ingressPolicy,
		ConfigCache:     configCache,
		Authenticator:   authenticator,
		Limiter:         limiter,
		Cache:           respCache,
		Proxy:           reverseProxy,
		Metrics:         metrics,
		HealthChecker:   healthChecker,
	}, log)

	addr := fmt.Sprintf("%s:%d", cfg.Gateway.Host, cfg.Gateway.Port)
	ready := observability.Readiness(rootCtx, checks...)
	withReadiness := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() == "/ready" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			ready(w, r)
			return
		}
		handler.ServeHTTP(w, r)
	})

	server := &http.Server{
		Addr:              addr,
		Handler:           withReadiness,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	metricsAddr := fmt.Sprintf(":%d", cfg.Observability.MetricsPort)

	go func() {
		log.Info().Str("addr", addr).Msg("Gateway listening")
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatal().Err(err).Msg("Gateway server failed")
		}
	}()

	if cfg.Observability.MetricsEnabled {
		go func() {
			log.Info().Str("addr", metricsAddr).Msg("Metrics server listening")
			if err := metrics.Serve(rootCtx, metricsAddr); err != nil {
				log.Error().Err(err).Msg("Metrics server failed")
			}
		}()
	}

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
	<-sigChan

	log.Info().Msg("Shutting down gateway...")
	rootCancel()
	healthChecker.Stop()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := server.Shutdown(ctx); err != nil {
		log.Error().Err(err).Msg("Gateway shutdown error")
	}

	flushCtx, cancelFlush := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancelFlush()
	if err := handler.DrainRequestLogs(flushCtx); err != nil {
		log.Warn().Err(err).Msg("Request analytics drain timed out")
	}

	log.Info().Msg("Gateway shutdown complete")
}
