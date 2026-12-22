package auth

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/yourorg/checkin-api/internal/apperr"
	"github.com/yourorg/checkin-api/internal/audit"
	"github.com/yourorg/checkin-api/internal/db"
	"github.com/yourorg/checkin-api/internal/user"
)

// Session is one signed-in app: a refresh token family. Its id is the family
// id, which access tokens carry as "sid".
type Session struct {
	ID           uuid.UUID `json:"id"`
	DeviceID     string    `json:"device_id"`
	UserAgent    string    `json:"user_agent"`
	CreatedAt    time.Time `json:"created_at"`     // sign-in time
	LastActiveAt time.Time `json:"last_active_at"` // last token refresh
	ExpiresAt    time.Time `json:"expires_at"`
	Current      bool      `json:"current"` // the session making this request
}

const sessionKey = "auth.session_id"

// CurrentSession is the session of the request's access token, or uuid.Nil.
func CurrentSession(c *gin.Context) uuid.UUID {
	if v, ok := c.Get(sessionKey); ok {
		return v.(uuid.UUID)
	}
	return uuid.Nil
}

// SessionActive reports whether a session still has a usable refresh token.
// RequireAuth calls it on every request, so revoking a session (logout,
// revoke, refresh token reuse, account disabled) ends its access tokens at
// once instead of when they expire.
func (s *Service) SessionActive(ctx context.Context, id uuid.UUID) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM refresh_tokens
		               WHERE family_id = $1 AND revoked_at IS NULL AND expires_at > now())`, id).Scan(&ok)
	return ok, err
}

// Sessions lists a user's active sessions, most recently used first.
func (s *Service) Sessions(ctx context.Context, userID, current uuid.UUID) ([]Session, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT family_id,
		       (array_agg(device_id ORDER BY created_at DESC))[1],
		       (array_agg(user_agent ORDER BY created_at DESC))[1],
		       min(created_at), max(created_at),
		       max(expires_at) FILTER (WHERE revoked_at IS NULL)
		FROM refresh_tokens
		WHERE user_id = $1
		GROUP BY family_id
		HAVING bool_or(revoked_at IS NULL AND expires_at > now())
		ORDER BY max(created_at) DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Session{}
	for rows.Next() {
		var ss Session
		if err := rows.Scan(&ss.ID, &ss.DeviceID, &ss.UserAgent, &ss.CreatedAt, &ss.LastActiveAt, &ss.ExpiresAt); err != nil {
			return nil, err
		}
		ss.CreatedAt, ss.LastActiveAt, ss.ExpiresAt = ss.CreatedAt.UTC(), ss.LastActiveAt.UTC(), ss.ExpiresAt.UTC()
		ss.Current = ss.ID == current
		out = append(out, ss)
	}
	return out, rows.Err()
}

// RevokeSession ends one of actor's sessions. Ending another user's session,
// or one already ended, is NOT_FOUND.
func (s *Service) RevokeSession(ctx context.Context, actor *user.User, id uuid.UUID) error {
	return db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		n, err := revokeFamilies(ctx, tx, `user_id = $1 AND family_id = $2`, actor.ID, id)
		if err != nil {
			return err
		}
		if n == 0 {
			return apperr.ErrNotFound
		}
		return audit.Log(ctx, tx, &actor.ID, "session.revoke", "session", id.String(), nil)
	})
}

// RevokeOtherSessions ends all of actor's sessions except current ("sign out
// everywhere else") and returns how many were ended.
func (s *Service) RevokeOtherSessions(ctx context.Context, actor *user.User, current uuid.UUID) (int, error) {
	var n int
	err := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		if n, err = revokeFamilies(ctx, tx, `user_id = $1 AND family_id <> $2`, actor.ID, current); err != nil || n == 0 {
			return err
		}
		return audit.Log(ctx, tx, &actor.ID, "session.revoke_others", "user", actor.ID.String(), map[string]int{"sessions": n})
	})
	return n, err
}

// revokeFamilies revokes the active refresh tokens matching where, and removes
// the push devices registered from those sessions, so a lost or handed-over
// phone stops receiving notifications. It returns the number of sessions ended.
func revokeFamilies(ctx context.Context, q db.Querier, where string, args ...any) (int, error) {
	rows, err := q.Query(ctx, `
		UPDATE refresh_tokens SET revoked_at = now()
		WHERE revoked_at IS NULL AND expires_at > now() AND `+where+`
		RETURNING family_id`, args...)
	if err != nil {
		return 0, err
	}
	families, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return 0, err
	}
	if len(families) == 0 {
		return 0, nil
	}
	if _, err := q.Exec(ctx, `DELETE FROM devices WHERE session_id = ANY($1)`, families); err != nil {
		return 0, err
	}
	seen := map[uuid.UUID]bool{}
	for _, f := range families {
		seen[f] = true
	}
	return len(seen), nil
}

type sessionsResponse struct {
	Data []Session `json:"data"`
}

type revokedResponse struct {
	Data struct {
		Revoked int `json:"revoked"`
	} `json:"data"`
}

// RegisterMe mounts the signed-in user's session routes.
func (h *Handler) RegisterMe(g *gin.RouterGroup) {
	g.GET("/me/sessions", h.sessions)
	g.DELETE("/me/sessions", h.revokeOthers)
	g.DELETE("/me/sessions/:id", h.revokeSession)
}

// sessions godoc
//
//	@Summary		My sessions
//	@Description	Apps signed in to this account, most recently used first. current marks the one making the request.
//	@Tags			me
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	sessionsResponse
//	@Failure		401	{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Router			/me/sessions [get]
func (h *Handler) sessions(c *gin.Context) {
	ss, err := h.svc.Sessions(c.Request.Context(), user.Current(c).ID, CurrentSession(c))
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	c.JSON(http.StatusOK, sessionsResponse{Data: ss})
}

// revokeSession godoc
//
//	@Summary		End a session
//	@Description	Signs that app out: its refresh token and access tokens stop working at once, and its push registration is removed. Ending the current session is the same as logging out.
//	@Tags			me
//	@Security		BearerAuth
//	@Param			id	path	string	true	"Session id"
//	@Success		204
//	@Failure		401	{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Failure		404	{object}	apperr.Response	"NOT_FOUND: not one of your active sessions"
//	@Router			/me/sessions/{id} [delete]
func (h *Handler) revokeSession(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		apperr.Respond(c, apperr.ErrNotFound)
		return
	}
	if err := h.svc.RevokeSession(c.Request.Context(), user.Current(c), id); err != nil {
		apperr.Respond(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// revokeOthers godoc
//
//	@Summary		Sign out everywhere else
//	@Description	Ends every session of this account except the one making the request.
//	@Tags			me
//	@Produce		json
//	@Security		BearerAuth
//	@Success		200	{object}	revokedResponse
//	@Failure		401	{object}	apperr.Response	"UNAUTHENTICATED, INVALID_TOKEN or TOKEN_EXPIRED"
//	@Router			/me/sessions [delete]
func (h *Handler) revokeOthers(c *gin.Context) {
	n, err := h.svc.RevokeOtherSessions(c.Request.Context(), user.Current(c), CurrentSession(c))
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	var res revokedResponse
	res.Data.Revoked = n
	c.JSON(http.StatusOK, res)
}
