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

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertype"

	"github.com/yourorg/checkin-api/internal/app"
	"github.com/yourorg/checkin-api/internal/audit"
	"github.com/yourorg/checkin-api/internal/auth"
	"github.com/yourorg/checkin-api/internal/checkin"
	"github.com/yourorg/checkin-api/internal/checklist"
	"github.com/yourorg/checkin-api/internal/config"
	"github.com/yourorg/checkin-api/internal/db"
	"github.com/yourorg/checkin-api/internal/httpserver"
	"github.com/yourorg/checkin-api/internal/notify"
	"github.com/yourorg/checkin-api/internal/schedule"
	"github.com/yourorg/checkin-api/internal/site"
	"github.com/yourorg/checkin-api/internal/storage"
	"github.com/yourorg/checkin-api/internal/user"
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

	store, err := storage.NewLocal(cfg.StorageLocalDir)
	if err != nil {
		return err
	}
	slog.Info("photo storage", "driver", cfg.StorageDriver, "dir", cfg.StorageLocalDir)

	tokens := auth.NewTokens(cfg.JWTSecret, cfg.JWTIssuer, cfg.AccessTokenTTL)
	authSvc := auth.NewService(pool, auth.NewGoogleVerifier(cfg.GoogleClientIDs, cfg.GoogleHostedDomains), tokens, cfg.RefreshTokenTTL)
	userSvc := user.NewService(pool, authSvc)

	if err := userSvc.BootstrapSystemAdmins(ctx, cfg.SystemAdminEmails); err != nil {
		return fmt.Errorf("bootstrap system admins: %w", err)
	}
	if cfg.DevLoginEnabled {
		slog.Warn("DEV_LOGIN_ENABLED is on: POST /api/v1/auth/dev-login signs in without Google. Never enable in production.")
	}

	sender, err := pushSender(ctx, cfg)
	if err != nil {
		return err
	}
	// The reminder worker sends through notifySvc, which queues pushes on the
	// client the workers are registered with: queue forwards to it once built.
	queue := &laterQueue{}
	notifySvc := notify.NewService(pool, queue)
	scheduleSvc := schedule.NewService(pool)
	notifyRepo := notify.NewRepo(pool)
	workers := river.NewWorkers()
	river.AddWorker(workers, notify.NewPushWorker(notifyRepo, sender))
	river.AddWorker(workers, notify.NewDeleteStaleDevicesWorker(notifyRepo, cfg.DeviceStaleAfter))
	river.AddWorker(workers, schedule.NewRemindersWorker(schedule.NewReminders(scheduleSvc, notifySvc)))
	jobs, err := river.NewClient(riverpgxv5.New(pool), &river.Config{
		Queues:       map[string]river.QueueConfig{river.QueueDefault: {MaxWorkers: 10}},
		Workers:      workers,
		PeriodicJobs: append(notify.PeriodicJobs(), schedule.PeriodicJobs()...),
		Logger:       slog.Default(),
	})
	if err != nil {
		return fmt.Errorf("job queue: %w", err)
	}
	queue.client = jobs

	checkinHandler := checkin.NewHandler(checkin.NewService(pool, store, checkin.Config{
		MaxFuture:      cfg.CheckinMaxFuture,
		LateAfter:      cfg.CheckinLateAfter,
		MaxUploadBytes: cfg.MaxUploadBytes,
	}))

	router, err := httpserver.NewRouter(httpserver.Deps{
		Config:           cfg,
		Pool:             pool,
		Tokens:           tokens,
		AuthHandler:      auth.NewHandler(authSvc, cfg.DevLoginEnabled),
		UserHandler:      user.NewHandler(userSvc),
		ChecklistHandler: checklist.NewHandler(checklist.NewService(pool)),
		CheckinHandler:   checkinHandler,
		NotifyHandler:    notify.NewHandler(notifySvc),
		SiteHandler:      site.NewHandler(site.NewService(pool)),
		ScheduleHandler:  schedule.NewHandler(scheduleSvc),
		AuditHandler:     audit.NewHandler(pool),
		AppHandler: app.NewHandler(app.Settings{
			MinVersion:       cfg.AppMinVersion,
			LatestVersion:    cfg.AppLatestVersion,
			UpdateURLAndroid: cfg.AppUpdateURLAndroid,
			UpdateURLIOS:     cfg.AppUpdateURLIOS,
			PushEnabled:      cfg.FCMCredentialsFile != "",
			MaxUploadBytes:   cfg.MaxUploadBytes,
			SyncBatchMax:     checkin.MaxBatch,
		}),
		Sessions: authSvc,
		UserRepo: userSvc.Repo(),
	})
	if err != nil {
		return err
	}

	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           router,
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

// laterQueue forwards to the River client, which is created after the
// services that queue jobs.
type laterQueue struct{ client *river.Client[pgx.Tx] }

func (q *laterQueue) InsertManyTx(ctx context.Context, tx pgx.Tx, params []river.InsertManyParams) ([]*rivertype.JobInsertResult, error) {
	return q.client.InsertManyTx(ctx, tx, params)
}

// pushSender returns the FCM sender, or a sender that only logs when no
// credentials are configured.
func pushSender(ctx context.Context, cfg config.Config) (notify.Sender, error) {
	if cfg.FCMCredentialsFile == "" {
		msg := "FCM_CREDENTIALS_FILE not set: push notifications are logged, not sent"
		if cfg.IsProduction() {
			slog.Warn(msg)
		} else {
			slog.Info(msg)
		}
		return notify.LogSender{}, nil
	}
	key, err := os.ReadFile(cfg.FCMCredentialsFile)
	if err != nil {
		return nil, fmt.Errorf("FCM_CREDENTIALS_FILE: %w", err)
	}
	fcm, err := notify.NewFCM(ctx, key)
	if err != nil {
		return nil, err
	}
	slog.Info("push notifications via FCM")
	return fcm, nil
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
