// Command api runs the check-in backend.
//
//	api              start the HTTP server (same as "api serve")
//	api migrate up   apply migrations (also: down, status, redo, version)
//
// OpenAPI general info for swag (regenerate with "make swagger"):
//
//	@title						Check-in API
//	@version					1.0
//	@description				Check-in backend. Success bodies are wrapped in {"data": ...}; errors are {"error": {"code", "message", "details"}}. Clients should switch on error.code.
//	@BasePath					/api/v1
//	@securityDefinitions.apikey	BearerAuth
//	@in							header
//	@name						Authorization
//	@description				Access token as "Bearer <token>". Get one from /auth/google or /auth/dev-login.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata" // IANA time zones inside the distroless image

	"github.com/yourorg/checkin-api/internal/config"
	"github.com/yourorg/checkin-api/internal/db"
	"github.com/yourorg/checkin-api/internal/server"
)

func main() {
	if err := run(); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	setupLogger(cfg)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	args := os.Args[1:]
	if len(args) > 0 && args[0] == "migrate" {
		cmd := "up"
		if len(args) > 1 {
			cmd = args[1]
		}
		return db.Migrate(ctx, cfg.DatabaseURL, cmd)
	}
	if len(args) > 0 && args[0] != "serve" {
		return fmt.Errorf("unknown command %q (use: serve | migrate [up|down|status|redo|version])", args[0])
	}
	return serve(ctx, cfg)
}

func serve(ctx context.Context, cfg config.Config) error {
	if cfg.MigrateOnStart {
		if err := db.Migrate(ctx, cfg.DatabaseURL, "up"); err != nil {
			return fmt.Errorf("migrate: %w", err)
		}
	}
	pool, err := db.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	api, err := server.New(ctx, cfg, pool, server.Options{})
	if err != nil {
		return err
	}
	jobs := api.Jobs

	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           api.Handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second, // generous for photo uploads on slow mobile networks
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	// Jobs keep running while HTTP shuts down, and stop gracefully after it.
	if err := jobs.Start(context.WithoutCancel(ctx)); err != nil {
		return fmt.Errorf("start job queue: %w", err)
	}
	errCh := make(chan error, 1)
	go func() {
		slog.Info("http server listening", "addr", cfg.HTTPAddr, "env", cfg.AppEnv)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}
	slog.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	httpErr := srv.Shutdown(shutdownCtx)
	if err := jobs.Stop(shutdownCtx); err != nil {
		slog.Warn("job queue did not stop cleanly", "err", err) // unfinished jobs run again later
	}
	return httpErr
}

func setupLogger(cfg config.Config) {
	var level slog.Level
	if err := level.UnmarshalText([]byte(cfg.LogLevel)); err != nil {
		level = slog.LevelInfo
	}
	opts := &slog.HandlerOptions{Level: level}
	var h slog.Handler = slog.NewJSONHandler(os.Stdout, opts)
	if cfg.LogFormat == "text" {
		h = slog.NewTextHandler(os.Stdout, opts)
	}
	slog.SetDefault(slog.New(h))
}
