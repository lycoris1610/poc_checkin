package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/yourorg/checkin-api/internal/db"
)

// Repo is the Postgres access layer for devices and notifications.
type Repo struct{ q db.Querier }

func NewRepo(q db.Querier) Repo { return Repo{q: q} }

// WithQ returns a Repo bound to q (typically a transaction).
func (r Repo) WithQ(q db.Querier) Repo { return Repo{q: q} }

// --- devices ---

// UpsertDevice registers token for userID, moving it from any other user.
// It reports whether a new row was inserted.
func (r Repo) UpsertDevice(ctx context.Context, id, userID uuid.UUID, sessionID *uuid.UUID, in DeviceInput) (*Device, bool, error) {
	var (
		d        Device
		inserted bool
	)
	err := r.q.QueryRow(ctx, `
		INSERT INTO devices (id, user_id, platform, fcm_token, app_version, locale, session_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (fcm_token) DO UPDATE SET
			user_id = EXCLUDED.user_id, session_id = EXCLUDED.session_id, platform = EXCLUDED.platform,
			app_version = EXCLUDED.app_version, locale = EXCLUDED.locale, last_seen_at = now()
		RETURNING id, platform, app_version, locale, last_seen_at, created_at, (xmax = 0)`,
		id, userID, in.Platform, in.FCMToken, in.AppVersion, in.Locale, sessionID,
	).Scan(&d.ID, &d.Platform, &d.AppVersion, &d.Locale, &d.LastSeenAt, &d.CreatedAt, &inserted)
	if err != nil {
		return nil, false, err
	}
	d.LastSeenAt, d.CreatedAt = d.LastSeenAt.UTC(), d.CreatedAt.UTC()
	return &d, inserted, nil
}

// DeleteDeviceByToken removes the user's device with this token, if any.
func (r Repo) DeleteDeviceByToken(ctx context.Context, userID uuid.UUID, token string) error {
	_, err := r.q.Exec(ctx, `DELETE FROM devices WHERE user_id = $1 AND fcm_token = $2`, userID, token)
	return err
}

// DeleteDevice removes a device whose token FCM rejected. The token must
// still match: if the app registered a new token meanwhile, it stays.
func (r Repo) DeleteDevice(ctx context.Context, id uuid.UUID, token string) error {
	_, err := r.q.Exec(ctx, `DELETE FROM devices WHERE id = $1 AND fcm_token = $2`, id, token)
	return err
}

// DeleteStaleDevices removes devices not registered since before.
func (r Repo) DeleteStaleDevices(ctx context.Context, before time.Time) (int64, error) {
	tag, err := r.q.Exec(ctx, `DELETE FROM devices WHERE last_seen_at < $1`, before)
	return tag.RowsAffected(), err
}

type deviceRef struct {
	ID     uuid.UUID
	UserID uuid.UUID
}

// DevicesOf returns the devices of the given users.
func (r Repo) DevicesOf(ctx context.Context, userIDs []uuid.UUID) ([]deviceRef, error) {
	rows, err := r.q.Query(ctx, `SELECT id, user_id FROM devices WHERE user_id = ANY($1) ORDER BY user_id, id`, userIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []deviceRef
	for rows.Next() {
		var d deviceRef
		if err := rows.Scan(&d.ID, &d.UserID); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// --- recipients ---

// ActiveUsersOfRole returns the ids of a role's active users.
func (r Repo) ActiveUsersOfRole(ctx context.Context, roleCode string) ([]uuid.UUID, error) {
	return r.ids(ctx, `
		SELECT u.id FROM users u JOIN roles ro ON ro.id = u.role_id
		WHERE ro.code = $1 AND u.status = 'active' ORDER BY u.id`, roleCode)
}

// ActiveUsersIn returns which of ids are existing, active users.
func (r Repo) ActiveUsersIn(ctx context.Context, ids []uuid.UUID) (active []uuid.UUID, known map[uuid.UUID]bool, err error) {
	rows, err := r.q.Query(ctx, `SELECT id, status = 'active' FROM users WHERE id = ANY($1) ORDER BY id`, ids)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	known = map[uuid.UUID]bool{}
	for rows.Next() {
		var (
			id uuid.UUID
			ok bool
		)
		if err := rows.Scan(&id, &ok); err != nil {
			return nil, nil, err
		}
		known[id] = true
		if ok {
			active = append(active, id)
		}
	}
	return active, known, rows.Err()
}

func (r Repo) ids(ctx context.Context, q string, args ...any) ([]uuid.UUID, error) {
	rows, err := r.q.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// --- notifications ---

// InsertNotifications writes one notification per user (ids[i] for userIDs[i]).
func (r Repo) InsertNotifications(ctx context.Context, ids, userIDs []uuid.UUID, typ, title, body string,
	data map[string]string, createdBy *uuid.UUID) error {
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	_, err = r.q.Exec(ctx, `
		INSERT INTO notifications (id, user_id, type, title, body, data, created_by)
		SELECT n.id, n.user_id, $3, $4, $5, $6, $7
		FROM unnest($1::uuid[], $2::uuid[]) AS n(id, user_id)`,
		ids, userIDs, typ, title, body, b, createdBy)
	return err
}

const notificationColumns = `id, type, title, body, data, read_at, created_at`

func scanNotification(row pgx.Row) (*Notification, error) {
	var (
		n    Notification
		data []byte
	)
	if err := row.Scan(&n.ID, &n.Type, &n.Title, &n.Body, &data, &n.ReadAt, &n.CreatedAt); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &n.Data); err != nil {
		return nil, fmt.Errorf("notification %s data: %w", n.ID, err)
	}
	n.CreatedAt = n.CreatedAt.UTC()
	if n.ReadAt != nil {
		t := n.ReadAt.UTC()
		n.ReadAt = &t
	}
	return &n, nil
}

// Cursor is a position in an inbox ordered newest first.
type Cursor struct {
	CreatedAt time.Time
	ID        uuid.UUID
}

// ListInbox returns up to limit of a user's notifications older than after
// (newest first).
func (r Repo) ListInbox(ctx context.Context, userID uuid.UUID, after *Cursor, unreadOnly bool, limit int) ([]Notification, error) {
	q := `SELECT ` + notificationColumns + ` FROM notifications WHERE user_id = $1`
	args := []any{userID}
	if unreadOnly {
		q += ` AND read_at IS NULL`
	}
	if after != nil {
		args = append(args, after.CreatedAt, after.ID)
		q += ` AND (created_at, id) < ($2, $3)`
	}
	args = append(args, limit)
	rows, err := r.q.Query(ctx, q+fmt.Sprintf(` ORDER BY created_at DESC, id DESC LIMIT $%d`, len(args)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Notification{}
	for rows.Next() {
		n, err := scanNotification(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *n)
	}
	return out, rows.Err()
}

func (r Repo) UnreadCount(ctx context.Context, userID uuid.UUID) (int, error) {
	var n int
	err := r.q.QueryRow(ctx, `SELECT count(*) FROM notifications WHERE user_id = $1 AND read_at IS NULL`, userID).Scan(&n)
	return n, err
}

// MarkRead sets read_at once (a second call keeps the first time).
func (r Repo) MarkRead(ctx context.Context, userID, id uuid.UUID) (*Notification, error) {
	return scanNotification(r.q.QueryRow(ctx, `
		UPDATE notifications SET read_at = COALESCE(read_at, now())
		WHERE id = $1 AND user_id = $2
		RETURNING `+notificationColumns, id, userID))
}

func (r Repo) MarkAllRead(ctx context.Context, userID uuid.UUID) (int64, error) {
	tag, err := r.q.Exec(ctx, `UPDATE notifications SET read_at = now() WHERE user_id = $1 AND read_at IS NULL`, userID)
	return tag.RowsAffected(), err
}

// pushTarget is what a push job needs, read when it runs.
type pushTarget struct {
	Notification
	UserID       uuid.UUID
	UserActive   bool
	DeviceUserID uuid.UUID
	Token        string
}

// PushTarget loads a notification and a device for a push job. It returns
// pgx.ErrNoRows when either is gone.
func (r Repo) PushTarget(ctx context.Context, notificationID, deviceID uuid.UUID) (*pushTarget, error) {
	var (
		t    pushTarget
		data []byte
	)
	err := r.q.QueryRow(ctx, `
		SELECT n.id, n.type, n.title, n.body, n.data, n.created_at, n.user_id, u.status = 'active',
		       d.user_id, d.fcm_token
		FROM notifications n
		JOIN users u ON u.id = n.user_id
		JOIN devices d ON d.id = $2
		WHERE n.id = $1`, notificationID, deviceID,
	).Scan(&t.ID, &t.Type, &t.Title, &t.Body, &data, &t.CreatedAt, &t.UserID, &t.UserActive, &t.DeviceUserID, &t.Token)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &t.Data); err != nil {
		return nil, err
	}
	return &t, nil
}
