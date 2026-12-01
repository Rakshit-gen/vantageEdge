package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"
	"github.com/vantageedge/backend/internal/auth/clerk"
	authjwt "github.com/vantageedge/backend/internal/auth/jwt"
	"github.com/vantageedge/backend/internal/configtls"
	"github.com/vantageedge/backend/internal/controlplane/handlers"
	cpmiddleware "github.com/vantageedge/backend/internal/controlplane/middleware"
	"github.com/vantageedge/backend/internal/controlplane/service"
	"github.com/vantageedge/backend/internal/eventbus"
	"github.com/vantageedge/backend/internal/observability"
	"github.com/vantageedge/backend/internal/repository"
	"github.com/vantageedge/backend/pkg/config"
	"github.com/vantageedge/backend/pkg/database"
	"github.com/vantageedge/backend/pkg/logger"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"

	"github.com/vantageedge/backend/api/proto/configpb"
	"github.com/vantageedge/backend/internal/controlplane/grpcserver"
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
	log.Info().Msg("Starting Control Plane service")

	production := cfg.App.Env == "production"
	rpcEnabled, err := cfg.ConfigRPCEnabled()
	if err != nil {
		log.Fatal().Err(err).Msg("Invalid configuration topology")
	}
	var rpcCredentials credentials.TransportCredentials
	if rpcEnabled {
		rpcCredentials, err = configtls.Load(production, true)
		if err != nil {
			log.Fatal().Err(err).Msg("Invalid configuration RPC transport")
		}
	}

	db, err := database.New(&cfg.Database, log)
	if err != nil {
		log.Fatal().Err(err).Msg("Failed to connect to database")
	}
	defer db.Close()

	repos := repository.New(db)
	clerkClient := clerk.NewClerkClient(cfg.Clerk.SecretKey, cfg.Clerk.APIURL)
	hub := eventbus.NewHub()
	svc := service.New(repos, clerkClient, hub, log)
	h := handlers.New(svc, log)

	rootCtx, rootCancel := context.WithCancel(context.Background())
	defer rootCancel()

	shutdownTracing, err := observability.InitTracing(rootCtx, "vantageedge-controlplane", cfg.Observability.OTELExporterEndpoint, cfg.Observability.OTELEnabled)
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

	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.RealIP)
	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer)
	r.Use(middleware.Timeout(60 * time.Second))

	r.Use(cors.Handler(cors.Options{
		AllowedOrigins:   cfg.CORS.AllowedOrigins,
		AllowedMethods:   cfg.CORS.AllowedMethods,
		AllowedHeaders:   cfg.CORS.AllowedHeaders,
		AllowCredentials: cfg.CORS.AllowCredentials,
	}))

	r.Get("/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("OK"))
	})

	reportReadiness := func(dependency string, unavailable bool) {
		if unavailable {
			log.Warn().Str("dependency", dependency).Msg("Readiness dependency unavailable")
			return
		}
		log.Info().Str("dependency", dependency).Msg("Readiness dependency recovered")
	}
	r.Get("/ready", observability.Readiness(rootCtx, observability.ReadinessCheck("postgres", db.HealthCheck, reportReadiness)))

	r.Route("/api/v1", func(r chi.Router) {
		r.Use(cpmiddleware.LimitBody)
		r.Use(cpmiddleware.RequireAuth(jwtValidator, svc.Auth, repos.Tenant, log))
		h.RegisterRoutes(r)
	})

	addr := fmt.Sprintf("%s:%d", cfg.ControlPlane.Host, cfg.ControlPlane.Port)
	server := &http.Server{
		Addr:    addr,
		Handler: otelhttp.NewHandler(r, "control-plane"),
		// ReadHeaderTimeout bounds a slow-header (Slowloris) client; the
		// per-request deadline is chi's Timeout middleware above, so no
		// WriteTimeout here (it would fight that and cut long handlers).
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	metrics := observability.NewMetrics("vantageedge_controlplane")
	metricsAddr := fmt.Sprintf(":%d", cfg.Observability.MetricsPort)

	// gRPC ConfigService: what the gateway reads tenant/route/origin
	// config from instead of hitting Postgres directly. Route/origin
	// mutations publish to hub (see internal/controlplane/service), which
	// StreamConfigUpdates forwards to any gateway subscribed for a given
	// tenant's invalidations.
	var grpcServer *grpc.Server
	if rpcEnabled {
		rpcHost := os.Getenv("CONFIG_RPC_BIND_HOST")
		if rpcHost == "" {
			rpcHost = cfg.ControlPlane.Host
			if production {
				rpcHost = "127.0.0.1"
			}
		}
		grpcAddr := net.JoinHostPort(rpcHost, fmt.Sprint(cfg.ControlPlane.GRPCPort))
		grpcListener, err := net.Listen("tcp", grpcAddr)
		if err != nil {
			log.Fatal().Err(err).Msg("Failed to listen for gRPC")
		}
		rpcOptions := []grpc.ServerOption{
			grpc.MaxConcurrentStreams(32),
			grpc.MaxRecvMsgSize(16 << 10),
			grpc.MaxSendMsgSize(4 << 20),
			grpc.ConnectionTimeout(5 * time.Second),
			grpc.KeepaliveParams(keepalive.ServerParameters{
				MaxConnectionAge: 5 * time.Minute, MaxConnectionAgeGrace: 5 * time.Second,
			}),
		}
		if rpcCredentials != nil {
			rpcOptions = append(rpcOptions, grpc.Creds(rpcCredentials))
		}
		grpcServer = grpc.NewServer(rpcOptions...)
		configServer := grpcserver.NewConfigServer(repos, hub, log)
		configpb.RegisterConfigServiceServer(grpcServer, configServer)
		go configServer.Reconcile(rootCtx, time.Second)

		go func() {
			log.Info().Str("addr", grpcAddr).Msg("gRPC ConfigService listening")
			if err := grpcServer.Serve(grpcListener); err != nil {
				log.Error().Err(err).Msg("gRPC server failed")
			}
		}()
	}

	go func() {
		log.Info().Str("addr", addr).Msg("HTTP server listening")
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatal().Err(err).Msg("HTTP server failed")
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

	log.Info().Msg("Shutting down gracefully...")
	rootCancel()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := server.Shutdown(ctx); err != nil {
		log.Error().Err(err).Msg("Server shutdown error")
	}
	if grpcServer != nil {
		grpcDone := make(chan struct{})
		go func() {
			grpcServer.GracefulStop()
			close(grpcDone)
		}()
		select {
		case <-grpcDone:
		case <-ctx.Done():
			grpcServer.Stop()
		}
	}

	log.Info().Msg("Shutdown complete")
}
