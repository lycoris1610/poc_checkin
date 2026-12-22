// Package auth implements Google sign-in, access/refresh tokens and auth middleware.
package auth

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/yourorg/checkin-api/internal/apperr"
	"github.com/yourorg/checkin-api/internal/audit"
	"github.com/yourorg/checkin-api/internal/db"
	"github.com/yourorg/checkin-api/internal/user"
)

var (
	errRefreshReused  = apperr.New(http.StatusUnauthorized, "REFRESH_TOKEN_REUSED", "This session was revoked. Please sign in again.")
	errRefreshExpired = apperr.New(http.StatusUnauthorized, "REFRESH_TOKEN_EXPIRED", "The session has expired. Please sign in again.")
	errSessionEnded   = apperr.New(http.StatusUnauthorized, "SESSION_REVOKED", "This session has ended. Please sign in again.")
	errGoogleToken    = apperr.New(http.StatusUnauthorized, "INVALID_GOOGLE_TOKEN", "The Google sign-in could not be verified.")
)

// TokenPair is returned by every successful login or refresh.
type TokenPair struct {
	TokenType             string     `json:"token_type"`
	AccessToken           string     `json:"access_token"`
	AccessTokenExpiresAt  time.Time  `json:"access_token_expires_at"`
	RefreshToken          string     `json:"refresh_token"`
	RefreshTokenExpiresAt time.Time  `json:"refresh_token_expires_at"`
	User                  *user.User `json:"user"`
}

// Device identifies the client a session belongs to.
type Device struct {
	ID        string
	UserAgent string
}

type Service struct {
	pool       *pgxpool.Pool
	users      user.Repo
	google     GoogleVerifier
	tokens     *Tokens
	refreshTTL time.Duration
	now        func() time.Time
}

func NewService(pool *pgxpool.Pool, google GoogleVerifier, tokens *Tokens, refreshTTL time.Duration) *Service {
	return &Service{
		pool: pool, users: user.NewRepo(pool), google: google,
		tokens: tokens, refreshTTL: refreshTTL, now: time.Now,
	}
}

// LoginWithGoogle exchanges a Google ID token for API tokens. Only users an
// admin has already added (or SYSTEM_ADMIN_EMAILS) can sign in.
func (s *Service) LoginWithGoogle(ctx context.Context, rawIDToken string, dev Device) (*TokenPair, error) {
	id, err := s.google.Verify(ctx, rawIDToken)
	if err != nil {
		slog.WarnContext(ctx, "google token rejected", "err", err)
		return nil, errGoogleToken
	}
	return s.login(ctx, id.Email, id, dev, "auth.login_google")
}

// DevLogin signs in by email without Google. Only mounted when DEV_LOGIN_ENABLED
// is true, which config refuses in production.
func (s *Service) DevLogin(ctx context.Context, email string, dev Device) (*TokenPair, error) {
	return s.login(ctx, email, nil, dev, "auth.login_dev")
}

func (s *Service) login(ctx context.Context, email string, gid *GoogleIdentity, dev Device, action string) (*TokenPair, error) {
	var pair *TokenPair
	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		repo := s.users.WithQ(tx)
		u, err := repo.GetByEmail(ctx, email)
		if db.IsNotFound(err) {
			return apperr.ErrNotProvisioned
		} else if err != nil {
			return err
		}
		if !u.IsActive() {
			return apperr.ErrAccountDisabled
		}
		sub, name, picture := "", "", ""
		if gid != nil {
			if u.GoogleSub != nil && *u.GoogleSub != gid.Subject {
				return apperr.ErrAccountMismatch
			}
			sub, name, picture = gid.Subject, gid.Name, gid.Picture
		}
		if err := repo.RecordLogin(ctx, u.ID, sub, name, picture, s.now()); err != nil {
			return err
		}
		if u, err = repo.GetByID(ctx, u.ID); err != nil {
			return err
		}
		if pair, err = s.issue(ctx, tx, u, uuid.Must(uuid.NewV7()), dev); err != nil {
			return err
		}
		return audit.Log(ctx, tx, &u.ID, action, "user", u.ID.String(), map[string]string{"device_id": dev.ID})
	})
	return pair, err
}

// Refresh rotates a refresh token. Presenting an already-rotated token is
// treated as theft: the whole session family is revoked.
func (s *Service) Refresh(ctx context.Context, raw string, dev Device) (*TokenPair, error) {
	var (
		pair   *TokenPair
		reused bool
	)
	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var (
			id, familyID, userID uuid.UUID
			expiresAt            time.Time
			revokedAt            *time.Time
		)
		err := tx.QueryRow(ctx, `
			SELECT id, family_id, user_id, expires_at, revoked_at
			FROM refresh_tokens WHERE token_hash = $1 FOR UPDATE`,
			hashRefreshToken(raw)).Scan(&id, &familyID, &userID, &expiresAt, &revokedAt)
		if db.IsNotFound(err) {
			return apperr.ErrInvalidToken
		} else if err != nil {
			return err
		}
		if revokedAt != nil {
			reused = true
			_, err := revokeFamilies(ctx, tx, `family_id = $1`, familyID)
			return err // commit the family revocation
		}
		if !s.now().Before(expiresAt) {
			return errRefreshExpired
		}
		u, err := s.users.WithQ(tx).GetByID(ctx, userID)
		if err != nil {
			return err
		}
		if !u.IsActive() {
			return apperr.ErrAccountDisabled
		}
		if _, err := tx.Exec(ctx, `UPDATE refresh_tokens SET revoked_at = now() WHERE id = $1`, id); err != nil {
			return err
		}
		pair, err = s.issue(ctx, tx, u, familyID, dev)
		return err
	})
	if err != nil {
		return nil, err
	}
	if reused {
		slog.WarnContext(ctx, "refresh token reuse detected; session family revoked")
		return nil, errRefreshReused
	}
	return pair, nil
}

// Logout revokes the session family of the given refresh token. Unknown tokens are ignored.
// Its access tokens stop working, and devices registered from it stop getting pushes.
func (s *Service) Logout(ctx context.Context, raw string) error {
	_, err := revokeFamilies(ctx, s.pool,
		`family_id = (SELECT family_id FROM refresh_tokens WHERE token_hash = $1)`, hashRefreshToken(raw))
	return err
}

// RevokeAllForUser ends every session of a user (used when disabling or changing role).
func (s *Service) RevokeAllForUser(ctx context.Context, q db.Querier, userID uuid.UUID) error {
	_, err := revokeFamilies(ctx, q, `user_id = $1`, userID)
	return err
}

func (s *Service) issue(ctx context.Context, q db.Querier, u *user.User, familyID uuid.UUID, dev Device) (*TokenPair, error) {
	access, accessExp, err := s.tokens.Issue(u.ID, familyID, u.Role.Code)
	if err != nil {
		return nil, err
	}
	raw, hash, err := newRefreshToken()
	if err != nil {
		return nil, err
	}
	refreshExp := s.now().Add(s.refreshTTL)
	_, err = q.Exec(ctx, `
		INSERT INTO refresh_tokens (id, family_id, user_id, token_hash, device_id, user_agent, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		uuid.Must(uuid.NewV7()), familyID, u.ID, hash, truncate(dev.ID, 200), truncate(dev.UserAgent, 500), refreshExp)
	if err != nil {
		return nil, err
	}
	return &TokenPair{
		TokenType:             "Bearer",
		AccessToken:           access,
		AccessTokenExpiresAt:  accessExp,
		RefreshToken:          raw,
		RefreshTokenExpiresAt: refreshExp,
		User:                  u,
	}, nil
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
