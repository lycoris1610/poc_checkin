package schedule

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/yourorg/checkin-api/internal/db"
	"github.com/yourorg/checkin-api/internal/notify"
)

// Notification types sent by reminders.
const (
	TypeReminder = "checkin_reminder"
	TypeMissed   = "checkin_missed"

	kindReminder = "reminder"
	kindMissed   = "missed"

	// missedNoticeFor: a missed notice is not sent later than this after the
	// grace period ended (e.g. after the server was down for a day).
	missedNoticeFor = 12 * time.Hour
	keepNoticesFor  = 30 * 24 * time.Hour
)

// Notifier delivers a system notification inside a transaction (notify.Service).
type Notifier interface {
	SendTx(ctx context.Context, tx pgx.Tx, recipients []uuid.UUID, n notify.Outgoing) (int, error)
}

// Reminders sends "check-in due" and "missed check-in" notifications. Each is
// sent at most once per schedule, user and day: the notice row and the
// notification are written in one transaction.
type Reminders struct {
	svc    *Service
	notify Notifier
}

func NewReminders(svc *Service, n Notifier) *Reminders { return &Reminders{svc: svc, notify: n} }

// Run sends the notices due at the current time and returns how many it sent.
func (r *Reminders) Run(ctx context.Context) (int, error) {
	s := r.svc
	now := s.now()
	scheds, err := s.repo.List(ctx, Filter{Running: true})
	if err != nil {
		return 0, err
	}
	// Yesterday and today in every time zone, so a grace period that runs
	// past midnight is still seen.
	from := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -2)
	to := from.AddDate(0, 0, 3)
	type pending struct {
		e    Entry
		kind string
	}
	var todo []pending
	noticesBySchedule := map[uuid.UUID]map[noticeKey]bool{}
	err = s.evaluate(ctx, scheds, nil, from, to, func(e Entry) {
		kind := noticeKind(e, now)
		if kind == "" {
			return
		}
		todo = append(todo, pending{e, kind})
		noticesBySchedule[e.Schedule.ID] = nil
	})
	if err != nil {
		return 0, err
	}
	for id := range noticesBySchedule {
		if noticesBySchedule[id], err = s.repo.Notices(ctx, id, from.Format(dateLayout)); err != nil {
			return 0, err
		}
	}
	sent := 0
	for _, p := range todo {
		if noticesBySchedule[p.e.Schedule.ID][noticeKey{p.e.User.ID, p.e.Occ.Date, p.kind}] {
			continue
		}
		ok, err := r.send(ctx, p.e, p.kind, now)
		if err != nil {
			return sent, err
		}
		if ok {
			sent++
		}
	}
	if err := s.repo.DeleteOldNotices(ctx, now.Add(-keepNoticesFor)); err != nil {
		return sent, err
	}
	return sent, nil
}

// noticeKind is the notice an occurrence needs at now, or "".
func noticeKind(e Entry, now time.Time) string {
	sc, o := e.Schedule, e.Occ
	switch {
	case e.Status == StatusMissed:
		if sc.NotifyMissed && now.Before(o.Closes.Add(missedNoticeFor)) {
			return kindMissed
		}
	case Finished(e.Status):
	case sc.RemindBeforeMinutes > 0 && !now.Before(o.RemindAt):
		return kindReminder // until the grace period ends
	}
	return ""
}

func (r *Reminders) send(ctx context.Context, e Entry, kind string, now time.Time) (bool, error) {
	sent := false
	err := db.WithTx(ctx, r.svc.pool, func(tx pgx.Tx) error {
		isNew, err := r.svc.repo.WithQ(tx).InsertNotice(ctx, e.Schedule.ID, e.User.ID, e.Occ.Date, kind)
		if err != nil || !isNew {
			return err
		}
		_, err = r.notify.SendTx(ctx, tx, []uuid.UUID{e.User.ID}, message(e, kind, now))
		sent = err == nil
		return err
	})
	return sent, err
}

// message is the notification text, in the user's local time.
func message(e Entry, kind string, now time.Time) notify.Outgoing {
	o := e.Occ
	due := o.Due.Format("15:04")
	data := map[string]string{
		"schedule_id": e.Schedule.ID.String(),
		"template_id": e.Schedule.Template.ID.String(),
		"date":        o.Date,
		"due_at":      o.Due.UTC().Format(time.RFC3339),
	}
	if kind == kindMissed {
		return notify.Outgoing{
			Type:  TypeMissed,
			Title: "Missed check-in: " + e.Schedule.Template.Name,
			Body:  fmt.Sprintf("It was due at %s on %s.", due, o.Due.Format("Mon 2 Jan")),
			Data:  data,
		}
	}
	body := fmt.Sprintf("Due at %s today.", due)
	if o.Due.Before(now) {
		body = fmt.Sprintf("It was due at %s. You can still check in until %s.", due, o.Closes.Format("15:04"))
	}
	return notify.Outgoing{
		Type:  TypeReminder,
		Title: "Check-in due: " + e.Schedule.Template.Name,
		Body:  body,
		Data:  data,
	}
}

// --- River ---

type RemindersArgs struct{}

func (RemindersArgs) Kind() string { return "schedule_reminders" }

func (RemindersArgs) InsertOpts() river.InsertOpts { return river.InsertOpts{MaxAttempts: 1} }

type RemindersWorker struct {
	river.WorkerDefaults[RemindersArgs]
	r *Reminders
}

func NewRemindersWorker(r *Reminders) *RemindersWorker { return &RemindersWorker{r: r} }

func (w *RemindersWorker) Timeout(*river.Job[RemindersArgs]) time.Duration { return 50 * time.Second }

func (w *RemindersWorker) Work(ctx context.Context, _ *river.Job[RemindersArgs]) error {
	n, err := w.r.Run(ctx)
	if n > 0 {
		slog.InfoContext(ctx, "schedule reminders sent", "count", n)
	}
	return err
}

// PeriodicJobs checks schedules every minute. A run that fails is not
// retried: the next minute's run picks up whatever it didn't send.
func PeriodicJobs() []*river.PeriodicJob {
	return []*river.PeriodicJob{
		river.NewPeriodicJob(river.PeriodicInterval(time.Minute),
			func() (river.JobArgs, *river.InsertOpts) { return RemindersArgs{}, nil },
			&river.PeriodicJobOpts{ID: "schedule_reminders"}),
	}
}
