package user

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/yourorg/checkin-api/internal/db"
)

// Repo is the Postgres access layer for users and roles.
type Repo struct{ q db.Querier }

func NewRepo(q db.Querier) Repo { return Repo{q: q} }

// WithQ returns a Repo bound to q (typically a transaction).
func (r Repo) WithQ(q db.Querier) Repo { return Repo{q: q} }

const userSelect = `
SELECT u.id, u.email::text, u.name, u.avatar_url, u.google_sub, u.status, u.timezone,
       u.last_login_at, u.created_at, u.updated_at,
       r.id, r.code, r.name, r.description, r.is_system, r.created_at, r.updated_at
FROM users u JOIN roles r ON r.id = u.role_id`

func scanUser(row pgx.Row) (*User, error) {
	var u User
	err := row.Scan(&u.ID, &u.Email, &u.Name, &u.AvatarURL, &u.GoogleSub, &u.Status, &u.Timezone,
		&u.LastLoginAt, &u.CreatedAt, &u.UpdatedAt,
		&u.Role.ID, &u.Role.Code, &u.Role.Name, &u.Role.Description, &u.Role.IsSystem,
		&u.Role.CreatedAt, &u.Role.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &u, nil
}

func (r Repo) GetByID(ctx context.Context, id uuid.UUID) (*User, error) {
	return scanUser(r.q.QueryRow(ctx, userSelect+` WHERE u.id = $1`, id))
}

func (r Repo) GetByEmail(ctx context.Context, email string) (*User, error) {
	return scanUser(r.q.QueryRow(ctx, userSelect+` WHERE u.email = $1::citext`, email))
}

func (r Repo) List(ctx context.Context, f ListFilter) ([]User, int, error) {
	var (
		where []string
		args  []any
	)
	add := func(cond string, v any) {
		args = append(args, v)
		where = append(where, fmt.Sprintf(cond, len(args)))
	}
	if f.Query != "" {
		add(`(u.email::text ILIKE '%%' || $%d || '%%' OR u.name ILIKE '%%' || $%[1]d || '%%')`, f.Query)
	}
	if f.RoleCode != "" {
		add(`r.code = $%d`, f.RoleCode)
	}
	if f.Status != "" {
		add(`u.status = $%d`, f.Status)
	}
	cond := ""
	if len(where) > 0 {
		cond = " WHERE " + strings.Join(where, " AND ")
	}

	var total int
	if err := r.q.QueryRow(ctx,
		`SELECT count(*) FROM users u JOIN roles r ON r.id = u.role_id`+cond, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	args = append(args, f.Limit, f.Offset)
	rows, err := r.q.Query(ctx, fmt.Sprintf(`%s%s ORDER BY u.created_at DESC, u.id LIMIT $%d OFFSET $%d`,
		userSelect, cond, len(args)-1, len(args)), args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	users := []User{}
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, 0, err
		}
		users = append(users, *u)
	}
	return users, total, rows.Err()
}

func (r Repo) Create(ctx context.Context, id uuid.UUID, email, name string, roleID uuid.UUID, timezone string, createdBy *uuid.UUID) error {
	_, err := r.q.Exec(ctx, `
		INSERT INTO users (id, email, name, role_id, timezone, created_by)
		VALUES ($1, $2::citext, $3, $4, $5, $6)`,
		id, email, name, roleID, timezone, createdBy)
	return err
}

type UpdateFields struct {
	Name     *string
	RoleID   *uuid.UUID
	Status   *string
	Timezone *string
}

func (r Repo) Update(ctx context.Context, id uuid.UUID, f UpdateFields) error {
	_, err := r.q.Exec(ctx, `
		UPDATE users SET
			name     = COALESCE($2, name),
			role_id  = COALESCE($3, role_id),
			status   = COALESCE($4, status),
			timezone = COALESCE($5, timezone)
		WHERE id = $1`,
		id, f.Name, f.RoleID, f.Status, f.Timezone)
	return err
}

// RecordLogin links the Google subject on first login and refreshes profile data.
func (r Repo) RecordLogin(ctx context.Context, id uuid.UUID, googleSub, name, avatarURL string, at time.Time) error {
	_, err := r.q.Exec(ctx, `
		UPDATE users SET
			google_sub    = COALESCE(google_sub, NULLIF($2, '')),
			name          = CASE WHEN name = '' THEN $3 ELSE name END,
			avatar_url    = CASE WHEN $4 <> '' THEN $4 ELSE avatar_url END,
			last_login_at = $5
		WHERE id = $1`,
		id, googleSub, name, avatarURL, at)
	return err
}

// UpsertSystemAdmin makes email an active system_admin, creating the user if needed.
// Returns true when a row was inserted or changed.
func (r Repo) UpsertSystemAdmin(ctx context.Context, id uuid.UUID, email string, roleID uuid.UUID) (bool, error) {
	tag, err := r.q.Exec(ctx, `
		INSERT INTO users (id, email, role_id, status)
		VALUES ($1, $2::citext, $3, 'active')
		ON CONFLICT (email) DO UPDATE
			SET role_id = EXCLUDED.role_id, status = 'active'
			WHERE users.role_id IS DISTINCT FROM EXCLUDED.role_id OR users.status <> 'active'`,
		id, email, roleID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// --- roles ---

const roleSelect = `SELECT id, code, name, description, is_system, created_at, updated_at FROM roles`

func scanRole(row pgx.Row) (*Role, error) {
	var ro Role
	if err := row.Scan(&ro.ID, &ro.Code, &ro.Name, &ro.Description, &ro.IsSystem, &ro.CreatedAt, &ro.UpdatedAt); err != nil {
		return nil, err
	}
	return &ro, nil
}

func (r Repo) ListRoles(ctx context.Context) ([]Role, error) {
	rows, err := r.q.Query(ctx, roleSelect+` ORDER BY is_system DESC, code`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	roles := []Role{}
	for rows.Next() {
		ro, err := scanRole(rows)
		if err != nil {
			return nil, err
		}
		roles = append(roles, *ro)
	}
	return roles, rows.Err()
}

func (r Repo) GetRoleByCode(ctx context.Context, code string) (*Role, error) {
	return scanRole(r.q.QueryRow(ctx, roleSelect+` WHERE code = $1`, code))
}

func (r Repo) GetRoleByID(ctx context.Context, id uuid.UUID) (*Role, error) {
	return scanRole(r.q.QueryRow(ctx, roleSelect+` WHERE id = $1`, id))
}

func (r Repo) CreateRole(ctx context.Context, code, name, description string) (*Role, error) {
	return scanRole(r.q.QueryRow(ctx, `
		INSERT INTO roles (code, name, description) VALUES ($1, $2, $3)
		RETURNING id, code, name, description, is_system, created_at, updated_at`,
		code, name, description))
}

func (r Repo) UpdateRole(ctx context.Context, id uuid.UUID, name, description *string) (*Role, error) {
	return scanRole(r.q.QueryRow(ctx, `
		UPDATE roles SET name = COALESCE($2, name), description = COALESCE($3, description)
		WHERE id = $1
		RETURNING id, code, name, description, is_system, created_at, updated_at`,
		id, name, description))
}
