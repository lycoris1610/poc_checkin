package schedule

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/yourorg/checkin-api/internal/db"
)

type Repo struct{ q db.Querier }

func NewRepo(q db.Querier) Repo { return Repo{q: q} }

func (r Repo) WithQ(q db.Querier) Repo { return Repo{q: q} }

const scheduleSelect = `
SELECT s.id, t.id, t.name, t.is_active, r.id, r.code, r.name,
       s.days_of_week, to_char(s.opens_at, 'HH24:MI'), to_char(s.due_at, 'HH24:MI'),
       s.remind_before_minutes, s.grace_minutes, s.notify_missed, s.is_active, s.created_at, s.updated_at
FROM schedules s
JOIN checklist_templates t ON t.id = s.template_id
JOIN roles r ON r.id = t.role_id`

func scanSchedule(row pgx.Row) (*Schedule, error) {
	var (
		s    Schedule
		days []int16
	)
	err := row.Scan(&s.ID, &s.Template.ID, &s.Template.Name, &s.Template.IsActive, &s.Role.ID, &s.Role.Code, &s.Role.Name,
		&days, &s.OpensAt, &s.DueAt, &s.RemindBeforeMinutes, &s.GraceMinutes, &s.NotifyMissed, &s.IsActive,
		&s.CreatedAt, &s.UpdatedAt)
	if err != nil {
		return nil, err
	}
	s.DaysOfWeek = make([]int, len(days))
	for i, d := range days {
		s.DaysOfWeek[i] = int(d)
	}
	s.CreatedAt, s.UpdatedAt = s.CreatedAt.UTC(), s.UpdatedAt.UTC()
	return &s, nil
}

type Filter struct {
	TemplateID *uuid.UUID
	RoleCode   string
	RoleID     *uuid.UUID
	// Running: only active schedules of active templates.
	Running bool
}

func (r Repo) List(ctx context.Context, f Filter) ([]Schedule, error) {
	var (
		where []string
		args  []any
	)
	add := func(cond string, v any) {
		args = append(args, v)
		where = append(where, fmt.Sprintf(cond, len(args)))
	}
	if f.TemplateID != nil {
		add(`s.template_id = $%d`, *f.TemplateID)
	}
	if f.RoleCode != "" {
		add(`r.code = $%d`, f.RoleCode)
	}
	if f.RoleID != nil {
		add(`r.id = $%d`, *f.RoleID)
	}
	if f.Running {
		where = append(where, `s.is_active AND t.is_active`)
	}
	q := scheduleSelect
	if len(where) > 0 {
		q += ` WHERE ` + strings.Join(where, ` AND `)
	}
	rows, err := r.q.Query(ctx, q+` ORDER BY r.code, s.due_at, t.name, s.id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Schedule{}
	for rows.Next() {
		s, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *s)
	}
	return out, rows.Err()
}

func (r Repo) Get(ctx context.Context, id uuid.UUID) (*Schedule, error) {
	return scanSchedule(r.q.QueryRow(ctx, scheduleSelect+` WHERE s.id = $1`, id))
}

func daysArg(days []int) []int16 {
	out := make([]int16, len(days))
	for i, d := range days {
		out[i] = int16(d)
	}
	return out
}

func (r Repo) Insert(ctx context.Context, id, templateID uuid.UUID, s Schedule, createdBy uuid.UUID) error {
	_, err := r.q.Exec(ctx, `
		INSERT INTO schedules (id, template_id, days_of_week, opens_at, due_at,
			remind_before_minutes, grace_minutes, notify_missed, is_active, created_by)
		VALUES ($1, $2, $3, $4::time, $5::time, $6, $7, $8, $9, $10)`,
		id, templateID, daysArg(s.DaysOfWeek), s.OpensAt, s.DueAt,
		s.RemindBeforeMinutes, s.GraceMinutes, s.NotifyMissed, s.IsActive, createdBy)
	return err
}

func (r Repo) Update(ctx context.Context, s Schedule) error {
	_, err := r.q.Exec(ctx, `
		UPDATE schedules SET days_of_week = $2, opens_at = $3::time, due_at = $4::time,
			remind_before_minutes = $5, grace_minutes = $6, notify_missed = $7, is_active = $8
		WHERE id = $1`,
		s.ID, daysArg(s.DaysOfWeek), s.OpensAt, s.DueAt,
		s.RemindBeforeMinutes, s.GraceMinutes, s.NotifyMissed, s.IsActive)
	return err
}

// member is an active user a schedule applies to.
type member struct {
	ID        uuid.UUID
	Email     string
	Name      string
	Timezone  string
	CreatedAt time.Time
}

// Members returns the active users of a role.
func (r Repo) Members(ctx context.Context, roleID uuid.UUID, userID *uuid.UUID) ([]member, error) {
	q := `SELECT id, email::text, name, timezone, created_at FROM users WHERE role_id = $1 AND status = 'active'`
	args := []any{roleID}
	if userID != nil {
		q += ` AND id = $2`
		args = append(args, *userID)
	}
	rows, err := r.q.Query(ctx, q+` ORDER BY email`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []member
	for rows.Next() {
		var m member
		if err := rows.Scan(&m.ID, &m.Email, &m.Name, &m.Timezone, &m.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// Checkins returns, per user, the check-ins of a template made (device time)
// between from and to.
func (r Repo) Checkins(ctx context.Context, templateID uuid.UUID, from, to time.Time, userID *uuid.UUID) (map[uuid.UUID][]checkinAt, error) {
	q := `SELECT user_id, id, client_created_at FROM checkins
	      WHERE template_id = $1 AND client_created_at BETWEEN $2 AND $3`
	args := []any{templateID, from, to}
	if userID != nil {
		q += ` AND user_id = $4`
		args = append(args, *userID)
	}
	rows, err := r.q.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID][]checkinAt{}
	for rows.Next() {
		var (
			u uuid.UUID
			c checkinAt
		)
		if err := rows.Scan(&u, &c.ID, &c.At); err != nil {
			return nil, err
		}
		out[u] = append(out[u], c)
	}
	return out, rows.Err()
}

// noticeKey identifies a reminder already sent.
type noticeKey struct {
	UserID uuid.UUID
	Date   string
	Kind   string
}

// Notices returns the notices of a schedule for local dates from fromDate on.
func (r Repo) Notices(ctx context.Context, scheduleID uuid.UUID, fromDate string) (map[noticeKey]bool, error) {
	rows, err := r.q.Query(ctx, `
		SELECT user_id, to_char(local_date, 'YYYY-MM-DD'), kind FROM schedule_notices
		WHERE schedule_id = $1 AND local_date >= $2::date`, scheduleID, fromDate)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[noticeKey]bool{}
	for rows.Next() {
		var k noticeKey
		if err := rows.Scan(&k.UserID, &k.Date, &k.Kind); err != nil {
			return nil, err
		}
		out[k] = true
	}
	return out, rows.Err()
}

// InsertNotice records a notice and reports whether it is new: a notice that
// exists (sent by an earlier or concurrent run) is not sent again.
func (r Repo) InsertNotice(ctx context.Context, scheduleID, userID uuid.UUID, date, kind string) (bool, error) {
	tag, err := r.q.Exec(ctx, `
		INSERT INTO schedule_notices (schedule_id, user_id, local_date, kind)
		VALUES ($1, $2, $3::date, $4) ON CONFLICT DO NOTHING`, scheduleID, userID, date, kind)
	return tag.RowsAffected() == 1, err
}

// DeleteOldNotices forgets notices older than before.
func (r Repo) DeleteOldNotices(ctx context.Context, before time.Time) error {
	_, err := r.q.Exec(ctx, `DELETE FROM schedule_notices WHERE created_at < $1`, before)
	return err
}
