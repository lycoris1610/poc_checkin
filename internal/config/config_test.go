package config

import (
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func base() map[string]string {
	return map[string]string{
		"DATABASE_URL":        "postgres://u:p@localhost/db",
		"JWT_SECRET":          strings.Repeat("x", 32),
		"SYSTEM_ADMIN_EMAILS": " Admin@Example.com , ops@example.com ",
	}
}

func TestLoadDefaults(t *testing.T) {
	c, err := LoadFrom(env(base()))
	if err != nil {
		t.Fatal(err)
	}
	if c.AppEnv != EnvDevelopment || c.HTTPAddr != ":8080" || c.AccessTokenTTL != 15*time.Minute {
		t.Fatalf("unexpected defaults: %+v", c)
	}
	if got := c.SystemAdminEmails; len(got) != 2 || got[0] != "admin@example.com" {
		t.Fatalf("admin emails not normalised: %v", got)
	}
}

func TestLoadRejectsShortSecret(t *testing.T) {
	m := base()
	m["JWT_SECRET"] = "short"
	if _, err := LoadFrom(env(m)); err == nil {
		t.Fatal("expected error for short JWT_SECRET")
	}
}

func TestProductionRules(t *testing.T) {
	m := base()
	m["APP_ENV"] = "production"
	m["DEV_LOGIN_ENABLED"] = "true"
	_, err := LoadFrom(env(m))
	if err == nil || !strings.Contains(err.Error(), "DEV_LOGIN_ENABLED") || !strings.Contains(err.Error(), "GOOGLE_CLIENT_IDS") {
		t.Fatalf("expected production validation errors, got %v", err)
	}
}

func TestTrustedPlatform(t *testing.T) {
	m := base()
	m["TRUSTED_PLATFORM"] = "Cloudflare"
	c, err := LoadFrom(env(m))
	if err != nil || c.TrustedPlatform != PlatformCloudflare {
		t.Fatalf("expected cloudflare, got %q (err %v)", c.TrustedPlatform, err)
	}
	m["TRUSTED_PLATFORM"] = "akamai"
	if _, err := LoadFrom(env(m)); err == nil || !strings.Contains(err.Error(), "TRUSTED_PLATFORM") {
		t.Fatalf("expected TRUSTED_PLATFORM error, got %v", err)
	}
}

func TestInvalidValues(t *testing.T) {
	m := base()
	m["ACCESS_TOKEN_TTL"] = "abc"
	m["MIGRATE_ON_START"] = "maybe"
	_, err := LoadFrom(env(m))
	if err == nil || !strings.Contains(err.Error(), "ACCESS_TOKEN_TTL") || !strings.Contains(err.Error(), "MIGRATE_ON_START") {
		t.Fatalf("expected parse errors, got %v", err)
	}
}

func TestCheckinWindows(t *testing.T) {
	c, err := LoadFrom(env(base()))
	if err != nil {
		t.Fatal(err)
	}
	if c.CheckinMaxFuture != 5*time.Minute || c.CheckinLateAfter != 7*24*time.Hour {
		t.Fatalf("unexpected check-in defaults: %v %v", c.CheckinMaxFuture, c.CheckinLateAfter)
	}
	m := base()
	m["CHECKIN_LATE_AFTER"] = "0s"
	if _, err := LoadFrom(env(m)); err == nil {
		t.Fatal("expected error for CHECKIN_LATE_AFTER=0s")
	}
}

func TestStorageSettings(t *testing.T) {
	c, err := LoadFrom(env(base()))
	if err != nil {
		t.Fatal(err)
	}
	if c.StorageDriver != StorageLocal || c.StorageLocalDir != "./data/uploads" || c.MaxUploadBytes != 10<<20 {
		t.Fatalf("unexpected storage defaults: %q %q %d", c.StorageDriver, c.StorageLocalDir, c.MaxUploadBytes)
	}
	for k, v := range map[string]string{"STORAGE_DRIVER": "s3", "MAX_UPLOAD_BYTES": "ten", "MAX_UPLOAD_BYTES ": "1"} {
		m := base()
		m[strings.TrimSpace(k)] = v
		if _, err := LoadFrom(env(m)); err == nil {
			t.Errorf("%s=%s: expected an error", k, v)
		}
	}
}

func TestPushSettings(t *testing.T) {
	c, err := LoadFrom(env(base()))
	if err != nil {
		t.Fatal(err)
	}
	if c.FCMCredentialsFile != "" || c.DeviceStaleAfter != 270*24*time.Hour {
		t.Fatalf("unexpected push defaults: %q %v", c.FCMCredentialsFile, c.DeviceStaleAfter)
	}
	m := base()
	m["DEVICE_STALE_AFTER"] = "1h"
	if _, err := LoadFrom(env(m)); err == nil {
		t.Fatal("expected error for DEVICE_STALE_AFTER=1h")
	}
}
