package notify

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/yourorg/checkin-api/internal/db"
)

// PushArgs is one push: one notification to one device. Jobs are per device
// so a retry after a temporary failure doesn't resend to devices that got it.
type PushArgs struct {
	NotificationID uuid.UUID `json:"notification_id"`
	DeviceID       uuid.UUID `json:"device_id"`
}

func (PushArgs) Kind() string { return "push" }

func (PushArgs) InsertOpts() river.InsertOpts {
	// River backs off between attempts (seconds, then minutes, then hours), so
	// 8 attempts cover roughly a day of FCM or network trouble.
	return river.InsertOpts{MaxAttempts: 8}
}

// pushStore is what PushWorker needs from the database (Repo in production).
type pushStore interface {
	PushTarget(ctx context.Context, notificationID, deviceID uuid.UUID) (*pushTarget, error)
	DeleteDevice(ctx context.Context, id uuid.UUID, token string) error
}

type PushWorker struct {
	river.WorkerDefaults[PushArgs]
	store  pushStore
	sender Sender
}

func NewPushWorker(repo Repo, sender Sender) *PushWorker {
	return &PushWorker{store: repo, sender: sender}
}

func (w *PushWorker) Timeout(*river.Job[PushArgs]) time.Duration { return 30 * time.Second }

func (w *PushWorker) Work(ctx context.Context, job *river.Job[PushArgs]) error {
	a := job.Args
	t, err := w.store.PushTarget(ctx, a.NotificationID, a.DeviceID)
	if db.IsNotFound(err) {
		return nil // the device was removed (logout, dead token) since the job was queued
	} else if err != nil {
		return err
	}
	// The token may have moved to another user's account (a shared or
	// handed-over phone): never show one user's notification to another.
	if !t.UserActive || t.DeviceUserID != t.UserID {
		return nil
	}

	data := make(map[string]string, len(t.Data)+2)
	for k, v := range t.Data {
		data[k] = v
	}
	data["notification_id"] = t.ID.String()
	data["type"] = t.Type

	err = w.sender.Send(ctx, Message{Token: t.Token, Title: t.Title, Body: t.Body, Data: data})
	var se *SendError
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrTokenGone):
		slog.InfoContext(ctx, "removing device with a dead push token", "device_id", a.DeviceID)
		return w.store.DeleteDevice(ctx, a.DeviceID, t.Token)
	case errors.As(err, &se) && se.Permanent:
		return river.JobCancel(err)
	case errors.As(err, &se) && se.RetryAfter > 0:
		return river.JobSnooze(se.RetryAfter)
	default:
		return err // River retries with backoff
	}
}

// DeleteStaleDevicesArgs removes devices that haven't registered for a long
// time. Runs daily.
type DeleteStaleDevicesArgs struct{}

func (DeleteStaleDevicesArgs) Kind() string { return "delete_stale_devices" }

type DeleteStaleDevicesWorker struct {
	river.WorkerDefaults[DeleteStaleDevicesArgs]
	repo       Repo
	staleAfter time.Duration
}

func NewDeleteStaleDevicesWorker(repo Repo, staleAfter time.Duration) *DeleteStaleDevicesWorker {
	return &DeleteStaleDevicesWorker{repo: repo, staleAfter: staleAfter}
}

func (w *DeleteStaleDevicesWorker) Work(ctx context.Context, _ *river.Job[DeleteStaleDevicesArgs]) error {
	n, err := w.repo.DeleteStaleDevices(ctx, time.Now().Add(-w.staleAfter))
	if err == nil && n > 0 {
		slog.InfoContext(ctx, "removed stale devices", "count", n)
	}
	return err
}

// PeriodicJobs are the jobs River schedules by itself.
func PeriodicJobs() []*river.PeriodicJob {
	return []*river.PeriodicJob{
		river.NewPeriodicJob(river.PeriodicInterval(24*time.Hour),
			func() (river.JobArgs, *river.InsertOpts) { return DeleteStaleDevicesArgs{}, nil },
			&river.PeriodicJobOpts{ID: "delete_stale_devices", RunOnStart: true}),
	}
}
