// Package httpserver wires middleware and routes into a Gin engine.
package httpserver

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/yourorg/checkin-api/internal/app"
	"github.com/yourorg/checkin-api/internal/apperr"
	"github.com/yourorg/checkin-api/internal/audit"
	"github.com/yourorg/checkin-api/internal/auth"
	"github.com/yourorg/checkin-api/internal/checkin"
	"github.com/yourorg/checkin-api/internal/checklist"
	"github.com/yourorg/checkin-api/internal/config"
	"github.com/yourorg/checkin-api/internal/notify"
	"github.com/yourorg/checkin-api/internal/schedule"
	"github.com/yourorg/checkin-api/internal/site"
	"github.com/yourorg/checkin-api/internal/user"
)

type Deps struct {
	Config           config.Config
	Pool             *pgxpool.Pool
	Tokens           *auth.Tokens
	AuthHandler      *auth.Handler
	UserHandler      *user.Handler
	ChecklistHandler *checklist.Handler
	CheckinHandler   *checkin.Handler
	NotifyHandler    *notify.Handler
	SiteHandler      *site.Handler
	ScheduleHandler  *schedule.Handler
	AuditHandler     *audit.Handler
	AppHandler       *app.Handler
	Sessions         auth.SessionChecker
	UserRepo         user.Repo
}

func NewRouter(d Deps) (*gin.Engine, error) {
	if d.Config.IsProduction() {
		gin.SetMode(gin.ReleaseMode)
	}
	r := gin.New()
	if err := r.SetTrustedProxies(d.Config.TrustedProxies); err != nil {
		return nil, err
	}
	if d.Config.TrustedPlatform == config.PlatformCloudflare {
		r.TrustedPlatform = gin.PlatformCloudflare // client IP from CF-Connecting-IP
	}
	r.MaxMultipartMemory = 8 << 20
	r.Use(RequestID(), AccessLog(), Recover())

	r.NoRoute(func(c *gin.Context) { apperr.Respond(c, apperr.ErrNotFound) })

	r.GET("/healthz", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"status": "ok"}) })
	r.GET("/readyz", func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
		defer cancel()
		if err := d.Pool.Ping(ctx); err != nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"status": "db_unavailable"})
			return
		}
		c.JSON(http.StatusOK, gin.H{"status": "ready"})
	})

	// Swagger UI at /swagger/index.html, only in binaries built with -tags swagger
	// and only when APP_ENV=development. Regenerate the spec with "make swagger".
	switch {
	case !swaggerCompiled:
		// production build: nothing to serve
	case d.Config.AppEnv == config.EnvDevelopment:
		mountSwagger(r)
		slog.Info("swagger UI enabled", "path", "/swagger/index.html")
	default:
		slog.Warn("binary built with -tags swagger; swagger UI not served because APP_ENV is not development")
	}

	v1 := r.Group("/api/v1", d.AppHandler.RequireVersion())
	d.AppHandler.Register(v1)

	authLimit := NewLimiter(d.Config.RateLimitAuthPerMinute).Middleware(func(c *gin.Context) string { return c.ClientIP() })
	d.AuthHandler.Register(v1.Group("", authLimit))

	authed := v1.Group("", auth.RequireAuth(d.Tokens, d.UserRepo, d.Sessions))
	uploadLimit := NewLimiter(d.Config.RateLimitUploadsPerMinute).Middleware(func(c *gin.Context) string {
		if u := user.Current(c); u != nil {
			return u.ID.String()
		}
		return ""
	})
	d.UserHandler.RegisterMe(authed)
	d.AuthHandler.RegisterMe(authed)
	d.ChecklistHandler.RegisterMe(authed)
	d.SiteHandler.RegisterMe(authed)
	d.ScheduleHandler.RegisterMe(authed)
	d.CheckinHandler.Register(authed, uploadLimit)
	d.NotifyHandler.Register(authed)

	admin := authed.Group("/admin", auth.RequireRole(user.RoleSystemAdmin))
	d.UserHandler.RegisterAdmin(admin)
	d.ChecklistHandler.RegisterAdmin(admin)
	d.CheckinHandler.RegisterAdmin(admin)
	d.NotifyHandler.RegisterAdmin(admin)
	d.SiteHandler.RegisterAdmin(admin)
	d.ScheduleHandler.RegisterAdmin(admin)
	d.AuditHandler.RegisterAdmin(admin)

	return r, nil
}
