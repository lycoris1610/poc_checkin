// Package config loads application settings from environment variables.
package config

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	EnvDevelopment = "development"
	EnvProduction  = "production"

	// PlatformCloudflare makes the client IP come from the CF-Connecting-IP header.
	PlatformCloudflare = "cloudflare"

	// StorageLocal keeps uploads on the local disk; StorageS3 in an
	// S3-compatible bucket (AWS S3, Cloudflare R2, MinIO).
	StorageLocal = "local"
	StorageS3    = "s3"
)

type Config struct {
	AppEnv   string
	HTTPAddr string
	LogLevel string
	// LogFormat is "json" (default) or "text".
	LogFormat      string
	TrustedProxies []string
	// TrustedPlatform is "" or "cloudflare". Only set it when the API can be
	// reached solely through Cloudflare (e.g. a Cloudflare Tunnel): otherwise
	// clients could fake their IP with the header.
	TrustedPlatform string

	DatabaseURL    string
	MigrateOnStart bool

	JWTSecret       string
	JWTIssuer       string
	AccessTokenTTL  time.Duration
	RefreshTokenTTL time.Duration

	// GoogleClientIDs are the OAuth client IDs whose ID tokens are accepted
	// (Flutter: the Web/server client ID passed as serverClientId, plus the
	// Android and iOS client IDs).
	GoogleClientIDs []string
	// GoogleHostedDomains optionally restricts login to Google Workspace domains.
	GoogleHostedDomains []string

	// SystemAdminEmails are upserted as active system_admin users at startup.
	SystemAdminEmails []string

	// DevLoginEnabled exposes POST /auth/dev-login (development only).
	DevLoginEnabled bool

	// CheckinMaxFuture is how far ahead of the server clock a device time may be
	// before a check-in is rejected with CHECKIN_TIME_IN_FUTURE.
	CheckinMaxFuture time.Duration
	// CheckinLateAfter flags check-ins that reach the server this long after
	// they were created on the device (accepted, but marked received_late).
	CheckinLateAfter time.Duration

	// StorageDriver is where photos are kept: "local" (files under
	// StorageLocalDir) or "s3" (the S3* settings).
	StorageDriver   string
	StorageLocalDir string

	S3Endpoint         string // host[:port], no scheme
	S3Region           string
	S3Bucket           string
	S3AccessKeyID      string
	S3SecretAccessKey  string
	S3UseSSL           bool
	S3PathStyle        bool
	S3Prefix           string
	S3PresignDownloads bool
	// MaxUploadBytes is the largest photo accepted.
	MaxUploadBytes int64

	// FCMCredentialsFile is a Firebase service account JSON key. Empty: push
	// notifications are logged instead of sent (the inbox still works).
	FCMCredentialsFile string
	// DeviceStaleAfter removes devices that haven't registered for this long
	// (FCM treats tokens as stale after about 270 days).
	DeviceStaleAfter time.Duration

	// AppMinVersion: requests with an older X-App-Version get 426
	// APP_UPDATE_REQUIRED. Empty: no minimum. AppLatestVersion is only reported.
	AppMinVersion       string
	AppLatestVersion    string
	AppUpdateURLAndroid string
	AppUpdateURLIOS     string

	// RateLimitAuthPerMinute limits /auth/* per client IP; RateLimitUploadsPerMinute
	// limits photo uploads per user. 0 turns a limit off.
	RateLimitAuthPerMinute    int
	RateLimitUploadsPerMinute int
}

func (c Config) IsProduction() bool { return c.AppEnv == EnvProduction }

// Load reads the configuration from the process environment.
func Load() (Config, error) {
	return LoadFrom(os.LookupEnv)
}

// LoadFrom reads the configuration using the given lookup function (useful in tests).
func LoadFrom(lookup func(string) (string, bool)) (Config, error) {
	l := loader{lookup: lookup}
	c := Config{
		AppEnv:              l.str("APP_ENV", EnvDevelopment),
		HTTPAddr:            l.str("HTTP_ADDR", ":8080"),
		LogLevel:            l.str("LOG_LEVEL", "info"),
		LogFormat:           l.str("LOG_FORMAT", "json"),
		TrustedProxies:      l.list("TRUSTED_PROXIES"),
		TrustedPlatform:     strings.ToLower(l.str("TRUSTED_PLATFORM", "")),
		DatabaseURL:         l.str("DATABASE_URL", ""),
		MigrateOnStart:      l.boolean("MIGRATE_ON_START", false),
		JWTSecret:           l.str("JWT_SECRET", ""),
		JWTIssuer:           l.str("JWT_ISSUER", "checkin-api"),
		AccessTokenTTL:      l.duration("ACCESS_TOKEN_TTL", 15*time.Minute),
		RefreshTokenTTL:     l.duration("REFRESH_TOKEN_TTL", 30*24*time.Hour),
		GoogleClientIDs:     l.list("GOOGLE_CLIENT_IDS"),
		GoogleHostedDomains: lower(l.list("GOOGLE_HOSTED_DOMAINS")),
		SystemAdminEmails:   lower(l.list("SYSTEM_ADMIN_EMAILS")),
		DevLoginEnabled:     l.boolean("DEV_LOGIN_ENABLED", false),
		CheckinMaxFuture:    l.duration("CHECKIN_MAX_FUTURE", 5*time.Minute),
		CheckinLateAfter:    l.duration("CHECKIN_LATE_AFTER", 7*24*time.Hour),
		StorageDriver:       strings.ToLower(l.str("STORAGE_DRIVER", StorageLocal)),
		StorageLocalDir:     l.str("STORAGE_LOCAL_DIR", "./data/uploads"),
		S3Endpoint:          l.str("S3_ENDPOINT", ""),
		S3Region:            l.str("S3_REGION", "us-east-1"),
		S3Bucket:            l.str("S3_BUCKET", ""),
		S3AccessKeyID:       l.str("S3_ACCESS_KEY_ID", ""),
		S3SecretAccessKey:   l.str("S3_SECRET_ACCESS_KEY", ""),
		S3UseSSL:            l.boolean("S3_USE_SSL", true),
		S3PathStyle:         l.boolean("S3_PATH_STYLE", false),
		S3Prefix:            l.str("S3_PREFIX", ""),
		S3PresignDownloads:  l.boolean("S3_PRESIGNED_DOWNLOADS", false),
		MaxUploadBytes:      l.integer("MAX_UPLOAD_BYTES", 10<<20),
		FCMCredentialsFile:  l.str("FCM_CREDENTIALS_FILE", ""),
		DeviceStaleAfter:    l.duration("DEVICE_STALE_AFTER", 270*24*time.Hour),
		AppMinVersion:       l.str("APP_MIN_VERSION", ""),
		AppLatestVersion:    l.str("APP_LATEST_VERSION", ""),
		AppUpdateURLAndroid: l.str("APP_UPDATE_URL_ANDROID", ""),
		AppUpdateURLIOS:     l.str("APP_UPDATE_URL_IOS", ""),

		RateLimitAuthPerMinute:    int(l.integer("RATE_LIMIT_AUTH_PER_MINUTE", 20)),
		RateLimitUploadsPerMinute: int(l.integer("RATE_LIMIT_UPLOADS_PER_MINUTE", 120)),
	}
	if len(l.errs) > 0 {
		return Config{}, errors.Join(l.errs...)
	}
	return c, c.validate()
}

func (c Config) validate() error {
	var errs []error
	if c.AppEnv != EnvDevelopment && c.AppEnv != EnvProduction {
		errs = append(errs, fmt.Errorf("APP_ENV must be %q or %q", EnvDevelopment, EnvProduction))
	}
	if c.TrustedPlatform != "" && c.TrustedPlatform != PlatformCloudflare {
		errs = append(errs, fmt.Errorf("TRUSTED_PLATFORM must be empty or %q", PlatformCloudflare))
	}
	if c.DatabaseURL == "" {
		errs = append(errs, errors.New("DATABASE_URL is required"))
	}
	if len(c.JWTSecret) < 32 {
		errs = append(errs, errors.New("JWT_SECRET must be at least 32 characters"))
	}
	if c.AccessTokenTTL <= 0 || c.RefreshTokenTTL <= c.AccessTokenTTL {
		errs = append(errs, errors.New("token TTLs must be positive and REFRESH_TOKEN_TTL > ACCESS_TOKEN_TTL"))
	}
	if len(c.SystemAdminEmails) == 0 {
		errs = append(errs, errors.New("SYSTEM_ADMIN_EMAILS must contain at least one email"))
	}
	for _, e := range c.SystemAdminEmails {
		if !strings.Contains(e, "@") {
			errs = append(errs, fmt.Errorf("SYSTEM_ADMIN_EMAILS: %q is not an email", e))
		}
	}
	if c.IsProduction() {
		if c.DevLoginEnabled {
			errs = append(errs, errors.New("DEV_LOGIN_ENABLED must be false in production"))
		}
		if len(c.GoogleClientIDs) == 0 {
			errs = append(errs, errors.New("GOOGLE_CLIENT_IDS is required in production"))
		}
	}
	if c.CheckinMaxFuture < 0 || c.CheckinLateAfter <= 0 {
		errs = append(errs, errors.New("CHECKIN_MAX_FUTURE must be 0 or more and CHECKIN_LATE_AFTER positive"))
	}
	switch c.StorageDriver {
	case StorageLocal:
	case StorageS3:
		for key, v := range map[string]string{
			"S3_ENDPOINT": c.S3Endpoint, "S3_BUCKET": c.S3Bucket,
			"S3_ACCESS_KEY_ID": c.S3AccessKeyID, "S3_SECRET_ACCESS_KEY": c.S3SecretAccessKey,
		} {
			if v == "" {
				errs = append(errs, fmt.Errorf("%s is required when STORAGE_DRIVER=s3", key))
			}
		}
		if strings.Contains(c.S3Endpoint, "://") || strings.Contains(c.S3Endpoint, "/") {
			errs = append(errs, errors.New("S3_ENDPOINT is host[:port] only, without https:// or a path (use S3_USE_SSL)"))
		}
	default:
		errs = append(errs, fmt.Errorf("STORAGE_DRIVER must be %q or %q", StorageLocal, StorageS3))
	}
	if c.MaxUploadBytes < 1<<10 || c.MaxUploadBytes > 100<<20 {
		errs = append(errs, errors.New("MAX_UPLOAD_BYTES must be between 1 KiB and 100 MiB"))
	}
	if c.DeviceStaleAfter < 24*time.Hour {
		errs = append(errs, errors.New("DEVICE_STALE_AFTER must be at least 24h"))
	}
	for key, v := range map[string]string{"APP_MIN_VERSION": c.AppMinVersion, "APP_LATEST_VERSION": c.AppLatestVersion} {
		if v != "" && !versionRe.MatchString(v) {
			errs = append(errs, fmt.Errorf("%s: %q is not a version like 1.4.2", key, v))
		}
	}
	if c.RateLimitAuthPerMinute < 0 || c.RateLimitUploadsPerMinute < 0 {
		errs = append(errs, errors.New("RATE_LIMIT_* must be 0 (off) or more"))
	}
	if c.LogFormat != "json" && c.LogFormat != "text" {
		errs = append(errs, errors.New(`LOG_FORMAT must be "json" or "text"`))
	}
	return errors.Join(errs...)
}

// versionRe matches the versions APP_MIN_VERSION accepts: 1, 1.4 or 1.4.2.
var versionRe = regexp.MustCompile(`^\d{1,6}(\.\d{1,6}){0,2}$`)

type loader struct {
	lookup func(string) (string, bool)
	errs   []error
}

func (l *loader) str(key, def string) string {
	if v, ok := l.lookup(key); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return def
}

func (l *loader) boolean(key string, def bool) bool {
	v := l.str(key, "")
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		l.errs = append(l.errs, fmt.Errorf("%s: invalid boolean %q", key, v))
		return def
	}
	return b
}

func (l *loader) integer(key string, def int64) int64 {
	v := l.str(key, "")
	if v == "" {
		return def
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		l.errs = append(l.errs, fmt.Errorf("%s: invalid integer %q", key, v))
		return def
	}
	return n
}

func (l *loader) duration(key string, def time.Duration) time.Duration {
	v := l.str(key, "")
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		l.errs = append(l.errs, fmt.Errorf("%s: invalid duration %q", key, v))
		return def
	}
	return d
}

func (l *loader) list(key string) []string {
	v := l.str(key, "")
	if v == "" {
		return nil
	}
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func lower(in []string) []string {
	for i := range in {
		in[i] = strings.ToLower(in[i])
	}
	return in
}
