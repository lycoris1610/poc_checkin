package user

import (
	"context"
	"log/slog"
	"net/mail"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/yourorg/checkin-api/internal/apperr"
	"github.com/yourorg/checkin-api/internal/audit"
	"github.com/yourorg/checkin-api/internal/db"
)

// SessionRevoker is implemented by the auth service; it lets user changes
// (disable, role change) end the user's sessions without an import cycle.
type SessionRevoker interface {
	RevokeAllForUser(ctx context.Context, q db.Querier, userID uuid.UUID) error
}

type Service struct {
	pool    *pgxpool.Pool
	repo    Repo
	revoker SessionRevoker
}

func NewService(pool *pgxpool.Pool, revoker SessionRevoker) *Service {
	return &Service{pool: pool, repo: NewRepo(pool), revoker: revoker}
}

func (s *Service) Repo() Repo { return s.repo }

var roleCodeRe = regexp.MustCompile(`^[a-z][a-z0-9_]{1,49}$`)

// BootstrapSystemAdmins upserts every email in emails as an active system_admin.
// Run at startup; safe to repeat.
func (s *Service) BootstrapSystemAdmins(ctx context.Context, emails []string) error {
	return db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		repo := s.repo.WithQ(tx)
		role, err := repo.GetRoleByCode(ctx, RoleSystemAdmin)
		if err != nil {
			return err
		}
		for _, email := range emails {
			changed, err := repo.UpsertSystemAdmin(ctx, uuid.Must(uuid.NewV7()), email, role.ID)
			if err != nil {
				return err
			}
			if changed {
				slog.InfoContext(ctx, "system admin bootstrapped", "email", email)
				if err := audit.Log(ctx, tx, nil, "user.bootstrap_admin", "user", email, nil); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func (s *Service) Get(ctx context.Context, id uuid.UUID) (*User, error) {
	u, err := s.repo.GetByID(ctx, id)
	if db.IsNotFound(err) {
		return nil, apperr.ErrNotFound
	}
	return u, err
}

func (s *Service) List(ctx context.Context, f ListFilter) ([]User, int, error) {
	if f.Limit <= 0 || f.Limit > 100 {
		f.Limit = 20
	}
	if f.Offset < 0 {
		f.Offset = 0
	}
	if f.Status != "" && f.Status != StatusActive && f.Status != StatusDisabled {
		return nil, 0, apperr.ErrValidation.WithDetails(map[string]string{"status": "must be active or disabled"})
	}
	return s.repo.List(ctx, f)
}

type CreateInput struct {
	Email    string `json:"email"`
	Name     string `json:"name"`
	Role     string `json:"role"`
	Timezone string `json:"timezone"`
}

func (s *Service) Create(ctx context.Context, actor *User, in CreateInput) (*User, error) {
	fieldErrs := map[string]string{}
	email := normaliseEmail(in.Email)
	if email == "" {
		fieldErrs["email"] = "must be a valid email address"
	}
	if strings.TrimSpace(in.Name) == "" || len(in.Name) > 200 {
		fieldErrs["name"] = "is required (max 200 characters)"
	}
	if in.Timezone == "" {
		in.Timezone = "UTC"
	}
	if !validTimezone(in.Timezone) {
		fieldErrs["timezone"] = "must be an IANA time zone such as Asia/Bangkok"
	}
	if in.Role == RoleSystemAdmin {
		fieldErrs["role"] = "system_admin is assigned only through SYSTEM_ADMIN_EMAILS"
	}
	if len(fieldErrs) > 0 {
		return nil, apperr.ErrValidation.WithDetails(fieldErrs)
	}

	id := uuid.Must(uuid.NewV7())
	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		repo := s.repo.WithQ(tx)
		role, err := repo.GetRoleByCode(ctx, in.Role)
		if db.IsNotFound(err) {
			return apperr.ErrValidation.WithDetails(map[string]string{"role": "unknown role"})
		} else if err != nil {
			return err
		}
		if err := repo.Create(ctx, id, email, strings.TrimSpace(in.Name), role.ID, in.Timezone, &actor.ID); err != nil {
			if db.IsUniqueViolation(err) {
				return apperr.ErrConflict.WithDetails(map[string]string{"email": "already exists"})
			}
			return err
		}
		return audit.Log(ctx, tx, &actor.ID, "user.create", "user", id.String(),
			map[string]any{"email": email, "role": role.Code})
	})
	if err != nil {
		return nil, err
	}
	return s.repo.GetByID(ctx, id)
}

type UpdateInput struct {
	Name     *string `json:"name"`
	Role     *string `json:"role"`
	Status   *string `json:"status"`
	Timezone *string `json:"timezone"`
}

func (s *Service) Update(ctx context.Context, actor *User, id uuid.UUID, in UpdateInput) (*User, error) {
	fieldErrs := map[string]string{}
	if in.Name != nil {
		n := strings.TrimSpace(*in.Name)
		if n == "" || len(n) > 200 {
			fieldErrs["name"] = "is required (max 200 characters)"
		}
		in.Name = &n
	}
	if in.Status != nil && *in.Status != StatusActive && *in.Status != StatusDisabled {
		fieldErrs["status"] = "must be active or disabled"
	}
	if in.Timezone != nil && !validTimezone(*in.Timezone) {
		fieldErrs["timezone"] = "must be an IANA time zone such as Asia/Bangkok"
	}
	if in.Role != nil && *in.Role == RoleSystemAdmin {
		fieldErrs["role"] = "system_admin is assigned only through SYSTEM_ADMIN_EMAILS"
	}
	if len(fieldErrs) > 0 {
		return nil, apperr.ErrValidation.WithDetails(fieldErrs)
	}

	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		repo := s.repo.WithQ(tx)
		target, err := repo.GetByID(ctx, id)
		if db.IsNotFound(err) {
			return apperr.ErrNotFound
		} else if err != nil {
			return err
		}
		if target.IsSystemAdmin() && (in.Role != nil || in.Status != nil) {
			return apperr.New(403, "SYSTEM_ADMIN_MANAGED_BY_ENV",
				"System admins' role and status are managed through SYSTEM_ADMIN_EMAILS.")
		}

		fields := UpdateFields{Name: in.Name, Status: in.Status, Timezone: in.Timezone}
		roleChanged := false
		if in.Role != nil && *in.Role != target.Role.Code {
			role, err := repo.GetRoleByCode(ctx, *in.Role)
			if db.IsNotFound(err) {
				return apperr.ErrValidation.WithDetails(map[string]string{"role": "unknown role"})
			} else if err != nil {
				return err
			}
			fields.RoleID = &role.ID
			roleChanged = true
		}
		if err := repo.Update(ctx, id, fields); err != nil {
			return err
		}
		disabled := in.Status != nil && *in.Status == StatusDisabled && target.IsActive()
		if (disabled || roleChanged) && s.revoker != nil {
			if err := s.revoker.RevokeAllForUser(ctx, tx, id); err != nil {
				return err
			}
		}
		return audit.Log(ctx, tx, &actor.ID, "user.update", "user", id.String(), in)
	})
	if err != nil {
		return nil, err
	}
	return s.repo.GetByID(ctx, id)
}

// --- roles ---

func (s *Service) ListRoles(ctx context.Context) ([]Role, error) { return s.repo.ListRoles(ctx) }

type RoleInput struct {
	Code        string  `json:"code"`
	Name        *string `json:"name"`
	Description *string `json:"description"`
}

func (s *Service) CreateRole(ctx context.Context, actor *User, in RoleInput) (*Role, error) {
	fieldErrs := map[string]string{}
	code := strings.TrimSpace(in.Code)
	if !roleCodeRe.MatchString(code) {
		fieldErrs["code"] = "must match ^[a-z][a-z0-9_]{1,49}$"
	}
	if in.Name == nil || strings.TrimSpace(*in.Name) == "" {
		fieldErrs["name"] = "is required"
	}
	if len(fieldErrs) > 0 {
		return nil, apperr.ErrValidation.WithDetails(fieldErrs)
	}
	desc := ""
	if in.Description != nil {
		desc = *in.Description
	}
	var role *Role
	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		role, err = s.repo.WithQ(tx).CreateRole(ctx, code, strings.TrimSpace(*in.Name), desc)
		if db.IsUniqueViolation(err) {
			return apperr.ErrConflict.WithDetails(map[string]string{"code": "already exists"})
		} else if err != nil {
			return err
		}
		return audit.Log(ctx, tx, &actor.ID, "role.create", "role", role.ID.String(), in)
	})
	return role, err
}

func (s *Service) UpdateRole(ctx context.Context, actor *User, id uuid.UUID, in RoleInput) (*Role, error) {
	if in.Name != nil && strings.TrimSpace(*in.Name) == "" {
		return nil, apperr.ErrValidation.WithDetails(map[string]string{"name": "cannot be empty"})
	}
	var role *Role
	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		role, err = s.repo.WithQ(tx).UpdateRole(ctx, id, in.Name, in.Description)
		if db.IsNotFound(err) {
			return apperr.ErrNotFound
		} else if err != nil {
			return err
		}
		return audit.Log(ctx, tx, &actor.ID, "role.update", "role", id.String(), in)
	})
	return role, err
}

func normaliseEmail(s string) string {
	addr, err := mail.ParseAddress(strings.TrimSpace(s))
	if err != nil || addr.Name != "" || !strings.Contains(addr.Address, "@") {
		return ""
	}
	return strings.ToLower(addr.Address)
}

func validTimezone(tz string) bool {
	if tz == "" || tz == "Local" {
		return false
	}
	_, err := time.LoadLocation(tz)
	return err == nil
}
