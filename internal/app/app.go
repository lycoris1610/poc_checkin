// Package app serves what the mobile app reads before anything else: the
// supported versions (force update), feature flags, limits and the server
// time. It also refuses requests from app versions that are too old.
package app

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/yourorg/checkin-api/internal/apperr"
)

// ErrUpdateRequired is returned to apps older than the minimum version.
var ErrUpdateRequired = apperr.New(http.StatusUpgradeRequired, "APP_UPDATE_REQUIRED",
	"This version of the app is no longer supported. Please update.")

// VersionHeader is the header the app sends its version in, e.g. "1.4.2+57".
const VersionHeader = "X-App-Version"

// Settings come from the configuration.
type Settings struct {
	MinVersion       string
	LatestVersion    string
	UpdateURLAndroid string
	UpdateURLIOS     string
	PushEnabled      bool
	MaxUploadBytes   int64
	SyncBatchMax     int
}

// Config is the body of GET /app/config.
type Config struct {
	MinSupportedVersion string     `json:"min_supported_version"` // "" when there is no minimum
	LatestVersion       string     `json:"latest_version"`
	UpdateURLs          UpdateURLs `json:"update_urls"`
	ServerTime          time.Time  `json:"server_time"`
	Features            Features   `json:"features"`
	Limits              Limits     `json:"limits"`
}

type UpdateURLs struct {
	Android string `json:"android"`
	IOS     string `json:"ios"`
}

type Features struct {
	Push bool `json:"push"` // false: pushes are only logged; rely on the inbox
}

type Limits struct {
	MaxUploadBytes int64 `json:"max_upload_bytes"`
	SyncBatchMax   int   `json:"sync_batch_max"`
}

type configResponse struct {
	Data Config `json:"data"`
}

type Handler struct {
	s   Settings
	min version
	now func() time.Time
}

func NewHandler(s Settings) *Handler {
	h := &Handler{s: s, now: time.Now}
	h.min, _ = parseVersion(s.MinVersion) // validated by config
	return h
}

// Register mounts GET /app/config. It needs no login, and is never refused
// for being too old, so an old app can still find out it must update.
func (h *Handler) Register(g *gin.RouterGroup) {
	g.GET("/app/config", h.config)
}

// config godoc
//
//	@Summary		App configuration
//	@Description	Call on every app start, before login. Compare min_supported_version with the app's own version and block the app with an update screen when it is older. server_time lets the app warn about a wrong device clock.
//	@Tags			app
//	@Produce		json
//	@Success		200	{object}	configResponse
//	@Router			/app/config [get]
func (h *Handler) config(c *gin.Context) {
	c.JSON(http.StatusOK, configResponse{Data: Config{
		MinSupportedVersion: h.s.MinVersion,
		LatestVersion:       h.s.LatestVersion,
		UpdateURLs:          UpdateURLs{Android: h.s.UpdateURLAndroid, IOS: h.s.UpdateURLIOS},
		ServerTime:          h.now().UTC().Truncate(time.Millisecond),
		Features:            Features{Push: h.s.PushEnabled},
		Limits:              Limits{MaxUploadBytes: h.s.MaxUploadBytes, SyncBatchMax: h.s.SyncBatchMax},
	}})
}

// RequireVersion answers 426 APP_UPDATE_REQUIRED when X-App-Version is older
// than the minimum. Requests without the header (admin tools, scripts) or with
// one that isn't a version pass, as does GET /app/config.
func (h *Handler) RequireVersion() gin.HandlerFunc {
	return func(c *gin.Context) {
		if h.min == nil || strings.HasSuffix(c.FullPath(), "/app/config") {
			c.Next()
			return
		}
		if v, ok := parseVersion(c.GetHeader(VersionHeader)); ok && v.less(h.min) {
			apperr.Respond(c, ErrUpdateRequired.WithDetails(map[string]any{
				"min_supported_version": h.s.MinVersion,
				"update_urls":           UpdateURLs{Android: h.s.UpdateURLAndroid, IOS: h.s.UpdateURLIOS},
			}))
			return
		}
		c.Next()
	}
}

// version is major.minor.patch; missing parts are 0.
type version []int

// parseVersion reads "1.4.2", "1.4", "v1.4.2" or "1.4.2+57" (the build
// number and any "-beta" suffix are ignored).
func parseVersion(s string) (version, bool) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	if i := strings.IndexAny(s, "+- "); i >= 0 {
		s = s[:i]
	}
	if s == "" {
		return nil, false
	}
	parts := strings.Split(s, ".")
	if len(parts) > 3 {
		return nil, false
	}
	v := version{0, 0, 0}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || len(p) > 6 {
			return nil, false
		}
		v[i] = n
	}
	return v, true
}

func (v version) less(o version) bool {
	for i := range 3 {
		if v[i] != o[i] {
			return v[i] < o[i]
		}
	}
	return false
}
