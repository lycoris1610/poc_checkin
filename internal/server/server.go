// Package server builds the whole API (services, HTTP router and background
// jobs) from the configuration. cmd/api runs it; the integration tests start
// the same thing against a test database.
package server

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertype"

	"github.com/yourorg/checkin-api/internal/app"
	"github.com/yourorg/checkin-api/internal/audit"
	"github.com/yourorg/checkin-api/internal/auth"
	"github.com/yourorg/checkin-api/internal/checkin"
	"github.com/yourorg/checkin-api/internal/checklist"
	"github.com/yourorg/checkin-api/internal/config"
	"github.com/yourorg/checkin-api/internal/httpserver"
	"github.com/yourorg/checkin-api/internal/notify"
	"github.com/yourorg/checkin-api/internal/schedule"
	"github.com/yourorg/checkin-api/internal/site"
	"github.com/yourorg/checkin-api/internal/storage"
	"github.com/yourorg/checkin-api/internal/user"
)

// Options replace parts built from the configuration (for tests).
type Options struct {
	Store  storage.Storage // nil: from STORAGE_DRIVER
	Sender notify.Sender   // nil: FCM, or a log-only sender without credentials
}

type Server struct {
	Handler http.Handler
	Jobs    *river.Client[pgx.Tx]
}

// New builds the API on pool. Call Start to run the background jobs.
func New(ctx context.Context, cfg config.Config, pool *pgxpool.Pool, opts Options) (*Server, error) {
	store := opts.Store
	if store == nil {
		var err error
		if store, err = NewStorage(ctx, cfg); err != nil {
			return nil, err
		}
	}
	sender := opts.Sender
	if sender == nil {
		var err error
		if sender, err = PushSender(ctx, cfg); err != nil {
			return nil, err
		}
	}

	tokens := auth.NewTokens(cfg.JWTSecret, cfg.JWTIssuer, cfg.AccessTokenTTL)
	authSvc := auth.NewService(pool, auth.NewGoogleVerifier(cfg.GoogleClientIDs, cfg.GoogleHostedDomains), tokens, cfg.RefreshTokenTTL)
	userSvc := user.NewService(pool, authSvc)
	if err := userSvc.BootstrapSystemAdmins(ctx, cfg.SystemAdminEmails); err != nil {
		return nil, fmt.Errorf("bootstrap system admins: %w", err)
	}
	if cfg.DevLoginEnabled {
		slog.Warn("DEV_LOGIN_ENABLED is on: POST /api/v1/auth/dev-login signs in without Google. Never enable in production.")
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
		return nil, fmt.Errorf("job queue: %w", err)
	}
	queue.client = jobs

	router, err := httpserver.NewRouter(httpserver.Deps{
		Config:           cfg,
		Pool:             pool,
		Tokens:           tokens,
		AuthHandler:      auth.NewHandler(authSvc, cfg.DevLoginEnabled),
		UserHandler:      user.NewHandler(userSvc),
		ChecklistHandler: checklist.NewHandler(checklist.NewService(pool)),
		CheckinHandler: checkin.NewHandler(checkin.NewService(pool, store, checkin.Config{
			MaxFuture:      cfg.CheckinMaxFuture,
			LateAfter:      cfg.CheckinLateAfter,
			MaxUploadBytes: cfg.MaxUploadBytes,
		})),
		NotifyHandler:   notify.NewHandler(notifySvc),
		SiteHandler:     site.NewHandler(site.NewService(pool)),
		ScheduleHandler: schedule.NewHandler(scheduleSvc),
		AuditHandler:    audit.NewHandler(pool),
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
		return nil, err
	}
	return &Server{Handler: router, Jobs: jobs}, nil
}

// laterQueue forwards to the River client, which is created after the
// services that queue jobs.
type laterQueue struct{ client *river.Client[pgx.Tx] }

func (q *laterQueue) InsertManyTx(ctx context.Context, tx pgx.Tx, params []river.InsertManyParams) ([]*rivertype.JobInsertResult, error) {
	return q.client.InsertManyTx(ctx, tx, params)
}

// NewStorage returns the photo storage STORAGE_DRIVER selects.
func NewStorage(ctx context.Context, cfg config.Config) (storage.Storage, error) {
	if cfg.StorageDriver == config.StorageS3 {
		s, err := storage.NewS3(ctx, storage.S3Config{
			Endpoint: cfg.S3Endpoint, Region: cfg.S3Region, Bucket: cfg.S3Bucket,
			AccessKeyID: cfg.S3AccessKeyID, SecretAccessKey: cfg.S3SecretAccessKey,
			UseSSL: cfg.S3UseSSL, PathStyle: cfg.S3PathStyle, Prefix: cfg.S3Prefix,
			PresignDownloads: cfg.S3PresignDownloads,
		})
		if err != nil {
			return nil, err
		}
		slog.Info("photo storage", "driver", "s3", "endpoint", cfg.S3Endpoint, "bucket", cfg.S3Bucket,
			"prefix", cfg.S3Prefix, "presigned_downloads", cfg.S3PresignDownloads)
		return s, nil
	}
	s, err := storage.NewLocal(cfg.StorageLocalDir)
	if err != nil {
		return nil, err
	}
	slog.Info("photo storage", "driver", "local", "dir", cfg.StorageLocalDir)
	return s, nil
}

// PushSender returns the FCM sender, or a sender that only logs when no
// credentials are configured.
func PushSender(ctx context.Context, cfg config.Config) (notify.Sender, error) {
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
