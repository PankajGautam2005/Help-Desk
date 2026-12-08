package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"helpdesk/internal/ai"
	"helpdesk/internal/config"
	"helpdesk/internal/handler"
	"helpdesk/internal/middleware"
	"helpdesk/internal/model"
	"helpdesk/internal/repository"
	"helpdesk/internal/service"
	"helpdesk/internal/triage"
	"helpdesk/migrations"

	"github.com/gin-gonic/gin"
)

// maxRequestBodyBytes caps every request body (1 MiB; the largest legitimate payload is a 50,000-character KB article).
const maxRequestBodyBytes = 1 << 20

func main() {
	cfg, err := config.Load()
	if err != nil {
		slog.Error("failed to load configuration", "error", err)
		os.Exit(1)
	}

	logger := newLogger(cfg.LogLevel)
	slog.SetDefault(logger)

	if cfg.AppEnv == "production" {
		gin.SetMode(gin.ReleaseMode)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	db, err := repository.OpenPostgres(ctx, cfg.DatabaseURL, cfg.AppEnv != "production")
	if err != nil {
		logger.Error("failed to connect to postgres", "error", err)
		os.Exit(1)
	}
	defer func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	}()

	if cfg.MigrateOnStart {
		version, err := repository.RunMigrations(migrations.FS, cfg.DatabaseURL)
		if err != nil {
			logger.Error("failed to run database migrations", "error", err)
			os.Exit(1)
		}
		logger.Info("database migrations applied", "version", version)
	}

	// Repositories
	userRepo := repository.NewUserRepository(db)
	ticketRepo := repository.NewTicketRepository(db)
	messageRepo := repository.NewMessageRepository(db)
	kbRepo := repository.NewKBRepository(db)
	statsRepo := repository.NewStatsRepository(db)
	draftRepo := repository.NewDraftRepository(db)

	// AI triage: Ollama client → processor → in-memory worker pool.
	aiClient := ai.NewClient(cfg.OllamaBaseURL, cfg.OllamaModel, cfg.OllamaTimeout)
	processor := triage.NewProcessor(ticketRepo, messageRepo, kbRepo, draftRepo, aiClient, logger)
	triagePool := triage.NewPool(cfg.WorkerCount, cfg.WorkerQueueSize, processor.Process, logger)
	triagePool.Start()
	if err := triage.Recover(ctx, ticketRepo, triagePool, cfg.WorkerQueueSize, logger); err != nil {
		logger.Error("failed to recover pending triage", "error", err)
		os.Exit(1)
	}

	// Services
	jwtManager := service.NewJWTManager(
		cfg.JWTAccessSecret,
		cfg.JWTRefreshSecret,
		cfg.JWTAccessTTL,
		cfg.JWTRefreshTTL,
	)
	authService := service.NewAuthService(userRepo, jwtManager)
	ticketService := service.NewTicketService(ticketRepo, userRepo, triagePool)
	messageService := service.NewMessageService(ticketService, messageRepo)
	kbService := service.NewKBService(kbRepo)
	statsService := service.NewStatsService(statsRepo)
	draftService := service.NewDraftService(ticketService, draftRepo, messageRepo)

	if cfg.AdminEmail != "" {
		if err := bootstrapAdmin(ctx, logger, authService, cfg); err != nil {
			logger.Error("failed to bootstrap admin account", "error", err)
			os.Exit(1)
		}
	}

	// Handlers
	healthHandler := handler.NewHealthHandler(db)
	authHandler := handler.NewAuthHandler(authService)
	adminHandler := handler.NewAdminHandler(authService)
	ticketHandler := handler.NewTicketHandler(ticketService)
	messageHandler := handler.NewMessageHandler(messageService)
	kbHandler := handler.NewKBHandler(kbService)
	statsHandler := handler.NewStatsHandler(statsService)
	draftHandler := handler.NewDraftHandler(draftService)

	// Rate limiters
	apiLimiter := middleware.NewRateLimiter(120, time.Minute)
	authLimiter := middleware.NewRateLimiter(20, time.Minute)

	router := gin.New()
	// Trust no proxy headers: ClientIP() (used by the rate limiter) is the TCP peer address.
	if err := router.SetTrustedProxies(nil); err != nil {
		logger.Error("failed to configure trusted proxies", "error", err)
		os.Exit(1)
	}
	router.Use(middleware.RequestID())
	router.Use(middleware.Logger(logger))
	router.Use(gin.Recovery())
	// No endpoint needs more than a ticket body (10,000 chars) or a KB article (50,000 chars).
	router.Use(middleware.MaxBodyBytes(maxRequestBodyBytes))

	router.GET("/healthz", healthHandler.Healthz)
	router.GET("/readyz", healthHandler.Readyz)

	v1 := router.Group("/api/v1")
	v1.Use(apiLimiter.Middleware())

	authGroup := v1.Group("/auth")
	{
		authGroup.POST("/register", authLimiter.Middleware(), authHandler.Register)
		authGroup.POST("/login", authLimiter.Middleware(), authHandler.Login)
		authGroup.POST("/refresh", authLimiter.Middleware(), authHandler.Refresh)
		authGroup.GET("/me", middleware.Auth(jwtManager), authHandler.Me)
	}

	adminGroup := v1.Group("/admin")
	adminGroup.Use(middleware.Auth(jwtManager), middleware.RequireRoles(model.RoleAdmin))
	{
		adminGroup.GET("/users", adminHandler.ListUsers)
		adminGroup.PATCH("/users/:id/role", adminHandler.UpdateUserRole)
	}

	ticketHandler.RegisterRoutes(v1, middleware.Auth(jwtManager))
	messageHandler.RegisterRoutes(v1, middleware.Auth(jwtManager))
	kbHandler.RegisterRoutes(v1, middleware.Auth(jwtManager))
	statsHandler.RegisterRoutes(v1, middleware.Auth(jwtManager))
	draftHandler.RegisterRoutes(v1, middleware.Auth(jwtManager))

	srv := &http.Server{
		Addr:              ":" + cfg.ServerPort,
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second, // handlers never wait on the AI: triage runs in the background
		IdleTimeout:       120 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("starting HTTP server", "port", cfg.ServerPort, "env", cfg.AppEnv)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case <-ctx.Done():
		logger.Info("shutdown signal received")
	case err := <-errCh:
		logger.Error("http server error", "error", err)
	}

	// Order matters: stop HTTP first (no new tickets are enqueued), then let triage workers
	// finish or hand their tickets back to pending, and only then close the database (deferred).
	exitCode := 0

	httpCtx, cancelHTTP := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelHTTP()
	if err := srv.Shutdown(httpCtx); err != nil {
		logger.Error("graceful HTTP shutdown failed", "error", err)
		exitCode = 1
	}

	poolCtx, cancelPool := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancelPool()
	if err := triagePool.Shutdown(poolCtx); err != nil {
		// In-flight tickets were canceled and returned to pending; they are re-queued on next start.
		logger.Warn("triage pool did not finish in time", "error", err)
	}

	if exitCode != 0 {
		os.Exit(exitCode) //nolint:gocritic // deferred DB close is skipped only on an already-failed shutdown
	}
	logger.Info("server stopped cleanly")
}

// bootstrapAdmin creates the configured admin account on first start.
func bootstrapAdmin(ctx context.Context, logger *slog.Logger, auth *service.AuthService, cfg *config.Config) error {
	user, created, err := auth.EnsureAdmin(ctx, cfg.AdminName, cfg.AdminEmail, cfg.AdminPassword)
	if err != nil {
		return err
	}
	switch {
	case created:
		logger.Info("bootstrap admin account created", "user_id", user.ID)
	case user.Role != model.RoleAdmin:
		logger.Warn("ADMIN_EMAIL belongs to an existing non-admin account; it was not promoted", "user_id", user.ID)
	}
	return nil
}

func newLogger(level string) *slog.Logger {
	var slogLevel slog.Level
	switch level {
	case "debug":
		slogLevel = slog.LevelDebug
	case "warn":
		slogLevel = slog.LevelWarn
	case "error":
		slogLevel = slog.LevelError
	default:
		slogLevel = slog.LevelInfo
	}

	return slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slogLevel,
	}))
}
