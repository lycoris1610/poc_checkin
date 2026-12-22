package auth

import (
	"context"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/yourorg/checkin-api/internal/apperr"
	"github.com/yourorg/checkin-api/internal/db"
	"github.com/yourorg/checkin-api/internal/user"
)

type Handler struct {
	svc             *Service
	devLoginEnabled bool
}

func NewHandler(svc *Service, devLoginEnabled bool) *Handler {
	return &Handler{svc: svc, devLoginEnabled: devLoginEnabled}
}

// Register mounts the public auth routes.
func (h *Handler) Register(g *gin.RouterGroup) {
	g.POST("/auth/google", h.google)
	g.POST("/auth/refresh", h.refresh)
	g.POST("/auth/logout", h.logout)
	if h.devLoginEnabled {
		g.POST("/auth/dev-login", h.devLogin)
	}
}

type googleReq struct {
	IDToken  string `json:"id_token" binding:"required"`
	DeviceID string `json:"device_id"`
}

type refreshReq struct {
	RefreshToken string `json:"refresh_token" binding:"required"`
	DeviceID     string `json:"device_id"`
}

type devLoginReq struct {
	Email    string `json:"email" binding:"required"`
	DeviceID string `json:"device_id"`
}

// tokenPairResponse documents the success body of the login and refresh endpoints.
type tokenPairResponse struct {
	Data TokenPair `json:"data"`
}

func device(c *gin.Context, id string) Device {
	return Device{ID: id, UserAgent: c.Request.UserAgent()}
}

// google godoc
//
//	@Summary		Sign in with Google
//	@Description	Exchanges a Google ID token for an access/refresh token pair. The account must already be provisioned by an administrator.
//	@Tags			auth
//	@Accept			json
//	@Produce		json
//	@Param			body	body		googleReq	true	"Google ID token"
//	@Success		200		{object}	tokenPairResponse
//	@Failure		400		{object}	apperr.Response	"BAD_REQUEST"
//	@Failure		401		{object}	apperr.Response	"INVALID_GOOGLE_TOKEN"
//	@Failure		403		{object}	apperr.Response	"NOT_PROVISIONED, ACCOUNT_DISABLED or ACCOUNT_MISMATCH"
//	@Failure		429		{object}	apperr.Response	"RATE_LIMITED (see Retry-After)"
//	@Router			/auth/google [post]
func (h *Handler) google(c *gin.Context) {
	var req googleReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apperr.Respond(c, apperr.ErrBadRequest)
		return
	}
	pair, err := h.svc.LoginWithGoogle(c.Request.Context(), req.IDToken, device(c, req.DeviceID))
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": pair})
}

// devLogin godoc
//
//	@Summary		Dev login (no Google)
//	@Description	Signs in as any provisioned user by email. Only mounted when DEV_LOGIN_ENABLED=true; refused in production.
//	@Tags			auth
//	@Accept			json
//	@Produce		json
//	@Param			body	body		devLoginReq	true	"Email of a provisioned user"
//	@Success		200		{object}	tokenPairResponse
//	@Failure		400		{object}	apperr.Response	"BAD_REQUEST"
//	@Failure		403		{object}	apperr.Response	"NOT_PROVISIONED or ACCOUNT_DISABLED"
//	@Failure		429		{object}	apperr.Response	"RATE_LIMITED (see Retry-After)"
//	@Router			/auth/dev-login [post]
func (h *Handler) devLogin(c *gin.Context) {
	var req devLoginReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apperr.Respond(c, apperr.ErrBadRequest)
		return
	}
	pair, err := h.svc.DevLogin(c.Request.Context(), strings.ToLower(strings.TrimSpace(req.Email)), device(c, req.DeviceID))
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": pair})
}

// refresh godoc
//
//	@Summary		Refresh tokens
//	@Description	Rotates the refresh token: returns a new pair and revokes the old refresh token.
//	@Tags			auth
//	@Accept			json
//	@Produce		json
//	@Param			body	body		refreshReq	true	"Current refresh token"
//	@Success		200		{object}	tokenPairResponse
//	@Failure		400		{object}	apperr.Response	"BAD_REQUEST"
//	@Failure		401		{object}	apperr.Response	"INVALID_TOKEN, REFRESH_TOKEN_EXPIRED or REFRESH_TOKEN_REUSED (whole session family revoked)"
//	@Failure		403		{object}	apperr.Response	"ACCOUNT_DISABLED"
//	@Failure		429		{object}	apperr.Response	"RATE_LIMITED (see Retry-After)"
//	@Router			/auth/refresh [post]
func (h *Handler) refresh(c *gin.Context) {
	var req refreshReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apperr.Respond(c, apperr.ErrBadRequest)
		return
	}
	pair, err := h.svc.Refresh(c.Request.Context(), req.RefreshToken, device(c, req.DeviceID))
	if err != nil {
		apperr.Respond(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": pair})
}

// logout godoc
//
//	@Summary		Log out
//	@Description	Revokes every token in the session family of this refresh token.
//	@Tags			auth
//	@Accept			json
//	@Param			body	body	refreshReq	true	"Refresh token whose session to end (device_id is ignored). Unknown tokens are ignored."
//	@Success		204
//	@Failure		400	{object}	apperr.Response	"BAD_REQUEST"
//	@Failure		429	{object}	apperr.Response	"RATE_LIMITED (see Retry-After)"
//	@Router			/auth/logout [post]
func (h *Handler) logout(c *gin.Context) {
	var req refreshReq
	if err := c.ShouldBindJSON(&req); err != nil {
		apperr.Respond(c, apperr.ErrBadRequest)
		return
	}
	if err := h.svc.Logout(c.Request.Context(), req.RefreshToken); err != nil {
		apperr.Respond(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// SessionChecker tells whether a session is still active (*Service does).
type SessionChecker interface {
	SessionActive(ctx context.Context, id uuid.UUID) (bool, error)
}

// RequireAuth validates the Bearer access token, checks its session hasn't
// ended, and loads the current user from the database on every request, so
// logging out, disabling a user or changing their role takes effect immediately.

func RequireAuth(tokens *Tokens, users user.Repo, sessions SessionChecker) gin.HandlerFunc {
	return func(c *gin.Context) {
		h := c.GetHeader("Authorization")
		raw, ok := strings.CutPrefix(h, "Bearer ")
		if !ok || raw == "" {
			apperr.Respond(c, apperr.ErrUnauthenticated)
			return
		}
		sub, err := tokens.Parse(raw)
		if err != nil {
			apperr.Respond(c, err)
			return
		}
		if sub.SessionID != uuid.Nil {
			ok, err := sessions.SessionActive(c.Request.Context(), sub.SessionID)
			if err != nil {
				apperr.Respond(c, err)
				return
			}
			if !ok {
				apperr.Respond(c, errSessionEnded)
				return
			}
			c.Set(sessionKey, sub.SessionID)
		}
		u, err := users.GetByID(c.Request.Context(), sub.UserID)
		if db.IsNotFound(err) {
			apperr.Respond(c, apperr.ErrInvalidToken)
			return
		} else if err != nil {
			apperr.Respond(c, err)
			return
		}
		if !u.IsActive() {
			apperr.Respond(c, apperr.ErrAccountDisabled)
			return
		}
		user.SetCurrent(c, u)
		c.Next()
	}
}

// RequireRole allows the request only if the current user has one of the role codes.
func RequireRole(codes ...string) gin.HandlerFunc {
	allowed := map[string]bool{}
	for _, code := range codes {
		allowed[code] = true
	}
	return func(c *gin.Context) {
		u := user.Current(c)
		if u == nil {
			apperr.Respond(c, apperr.ErrUnauthenticated)
			return
		}
		if !allowed[u.Role.Code] {
			apperr.Respond(c, apperr.ErrForbidden)
			return
		}
		c.Next()
	}
}
