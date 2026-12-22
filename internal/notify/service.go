package notify

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/yourorg/checkin-api/internal/apperr"
	"github.com/yourorg/checkin-api/internal/audit"
	"github.com/yourorg/checkin-api/internal/db"
	"github.com/yourorg/checkin-api/internal/user"
)

// Enqueuer queues jobs inside a transaction (the River client).
type Enqueuer interface {
	InsertManyTx(ctx context.Context, tx pgx.Tx, params []river.InsertManyParams) ([]*rivertype.JobInsertResult, error)
}

type Service struct {
	pool  *pgxpool.Pool
	repo  Repo
	users user.Repo
	queue Enqueuer
}

func NewService(pool *pgxpool.Pool, queue Enqueuer) *Service {
	return &Service{pool: pool, repo: NewRepo(pool), users: user.NewRepo(pool), queue: queue}
}

// Repo exposes the repository (for the job workers).
func (s *Service) Repo() Repo { return s.repo }

// --- devices ---

// RegisterDevice records the app's FCM token for actor. Call it after login
// and whenever FCM rotates the token. It reports whether the device is new.
// sessionID (uuid.Nil if unknown) links the device to the session it
// registered from: ending that session removes the device.
func (s *Service) RegisterDevice(ctx context.Context, actor *user.User, sessionID uuid.UUID, in DeviceInput) (*Device, bool, error) {
	if errs := in.normalise(); len(errs) > 0 {
		return nil, false, apperr.ErrValidation.WithDetails(errs)
	}
	var sid *uuid.UUID
	if sessionID != uuid.Nil {
		sid = &sessionID
	}
	return s.repo.UpsertDevice(ctx, uuid.Must(uuid.NewV7()), actor.ID, sid, in)
}

// RemoveDevice forgets actor's device with this token (on logout). Removing
// a token that isn't registered is not an error.
func (s *Service) RemoveDevice(ctx context.Context, actor *user.User, token string) error {
	return s.repo.DeleteDeviceByToken(ctx, actor.ID, strings.TrimSpace(token))
}

// --- inbox ---

type InboxPage struct {
	Notifications []Notification
	NextCursor    string // "" on the last page
	UnreadCount   int
}

func (s *Service) Inbox(ctx context.Context, actor *user.User, cursor string, unreadOnly bool, limit int) (*InboxPage, error) {
	if limit <= 0 || limit > maxPageLimit {
		limit = defaultPageLimit
	}
	var after *Cursor
	if cursor != "" {
		c, err := decodeCursor(cursor)
		if err != nil {
			return nil, apperr.ErrValidation.WithDetails(map[string]string{"cursor": "is invalid"})
		}
		after = c
	}
	ns, err := s.repo.ListInbox(ctx, actor.ID, after, unreadOnly, limit+1)
	if err != nil {
		return nil, err
	}
	page := &InboxPage{}
	if len(ns) > limit {
		ns = ns[:limit]
		last := ns[len(ns)-1]
		page.NextCursor = encodeCursor(Cursor{CreatedAt: last.CreatedAt, ID: last.ID})
	}
	page.Notifications = ns
	page.UnreadCount, err = s.repo.UnreadCount(ctx, actor.ID)
	return page, err
}

func (s *Service) MarkRead(ctx context.Context, actor *user.User, id uuid.UUID) (*Notification, error) {
	n, err := s.repo.MarkRead(ctx, actor.ID, id)
	if db.IsNotFound(err) {
		return nil, apperr.ErrNotFound
	}
	return n, err
}

func (s *Service) MarkAllRead(ctx context.Context, actor *user.User) (int64, error) {
	return s.repo.MarkAllRead(ctx, actor.ID)
}

// --- sending ---

// Send writes a notification to each recipient's inbox and queues a push to
// each of their devices, all in one transaction. Only active users receive it.
func (s *Service) Send(ctx context.Context, actor *user.User, in SendInput) (*SendResult, error) {
	if errs := in.normalise(); len(errs) > 0 {
		return nil, apperr.ErrValidation.WithDetails(errs)
	}
	res := &SendResult{}
	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		repo := s.repo.WithQ(tx)
		var recipients []uuid.UUID
		if in.Role != "" {
			if _, err := s.users.WithQ(tx).GetRoleByCode(ctx, in.Role); db.IsNotFound(err) {
				return apperr.ErrValidation.WithDetails(map[string]string{"role": "unknown role"})
			} else if err != nil {
				return err
			}
			var err error
			if recipients, err = repo.ActiveUsersOfRole(ctx, in.Role); err != nil {
				return err
			}
		} else {
			active, known, err := repo.ActiveUsersIn(ctx, dedupe(in.UserIDs))
			if err != nil {
				return err
			}
			var unknown []string
			for _, id := range in.UserIDs {
				if !known[id] {
					unknown = append(unknown, id.String())
				}
			}
			if len(unknown) > 0 {
				return apperr.ErrValidation.WithDetails(map[string]string{
					"user_ids": "unknown users: " + strings.Join(unknown, ", ")})
			}
			recipients = active // disabled users are skipped
		}
		if len(recipients) == 0 {
			return nil
		}
		ids, queued, err := s.deliver(ctx, tx, recipients, Outgoing{Type: in.Type, Title: in.Title, Body: in.Body, Data: in.Data}, &actor.ID)
		if err != nil {
			return err
		}
		res.Recipients, res.PushesQueued = len(recipients), queued
		return audit.Log(ctx, tx, &actor.ID, "notification.send", "notification", ids[0].String(), map[string]any{
			"role": in.Role, "user_ids": len(in.UserIDs), "type": in.Type, "title": in.Title,
			"recipients": res.Recipients, "pushes_queued": res.PushesQueued,
		})
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}

// Outgoing is a notification the server sends by itself (reminders). Type,
// title and data follow the same rules as SendInput.
type Outgoing struct {
	Type  string
	Title string
	Body  string
	Data  map[string]string
}

// SendTx delivers a notification from the system (no sender) to recipients
// inside tx, so it is sent only if tx commits. Disabled users are not
// filtered out here: pass active users.
func (s *Service) SendTx(ctx context.Context, tx pgx.Tx, recipients []uuid.UUID, n Outgoing) (int, error) {
	if len(recipients) == 0 {
		return 0, nil
	}
	_, queued, err := s.deliver(ctx, tx, recipients, n, nil)
	return queued, err
}

// deliver writes one inbox row per recipient and queues a push per device.
func (s *Service) deliver(ctx context.Context, tx pgx.Tx, recipients []uuid.UUID, n Outgoing, createdBy *uuid.UUID) ([]uuid.UUID, int, error) {
	repo := s.repo.WithQ(tx)
	ids := make([]uuid.UUID, len(recipients))
	byUser := make(map[uuid.UUID]uuid.UUID, len(recipients))
	for i, u := range recipients {
		ids[i] = uuid.Must(uuid.NewV7())
		byUser[u] = ids[i]
	}
	if n.Data == nil {
		n.Data = map[string]string{}
	}
	if err := repo.InsertNotifications(ctx, ids, recipients, n.Type, n.Title, n.Body, n.Data, createdBy); err != nil {
		return nil, 0, err
	}
	devices, err := repo.DevicesOf(ctx, recipients)
	if err != nil {
		return nil, 0, err
	}
	jobs := make([]river.InsertManyParams, 0, len(devices))
	for _, d := range devices {
		jobs = append(jobs, river.InsertManyParams{Args: PushArgs{NotificationID: byUser[d.UserID], DeviceID: d.ID}})
	}
	for start := 0; start < len(jobs); start += 1000 {
		end := min(start+1000, len(jobs))
		if _, err := s.queue.InsertManyTx(ctx, tx, jobs[start:end]); err != nil {
			return nil, 0, fmt.Errorf("queue pushes: %w", err)
		}
	}
	return ids, len(jobs), nil
}

func dedupe(ids []uuid.UUID) []uuid.UUID {
	seen := make(map[uuid.UUID]bool, len(ids))
	out := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

func encodeCursor(c Cursor) string {
	return base64.RawURLEncoding.EncodeToString([]byte(c.CreatedAt.UTC().Format(time.RFC3339Nano) + "|" + c.ID.String()))
}

func decodeCursor(s string) (*Cursor, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return nil, err
	}
	ts, id, ok := strings.Cut(string(b), "|")
	if !ok {
		return nil, fmt.Errorf("bad cursor")
	}
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return nil, err
	}
	uid, err := uuid.Parse(id)
	if err != nil {
		return nil, err
	}
	return &Cursor{CreatedAt: t, ID: uid}, nil
}
