// Package notify registers devices for push, keeps each user's notification
// inbox, and sends pushes through FCM from River jobs. A notification is
// written to the inbox and its pushes are queued in the same transaction, so
// a push is never sent for a notification that wasn't saved, and none is lost.
package notify

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	PlatformAndroid = "android"
	PlatformIOS     = "ios"
	PlatformWeb     = "web"

	// TypeAnnouncement is the default type of an admin broadcast.
	TypeAnnouncement = "announcement"
)

const (
	maxTokenLen      = 4096
	maxTitleLen      = 200
	maxBodyLen       = 2000
	maxDataKeys      = 20
	maxDataBytes     = 2048 // FCM allows 4 KB per message in all; leave room for title and body
	maxRecipients    = 10000
	defaultPageLimit = 30
	maxPageLimit     = 100
)

var typeRe = regexp.MustCompile(`^[a-z][a-z0-9_]{1,49}$`)

type Device struct {
	ID         uuid.UUID `json:"id"`
	Platform   string    `json:"platform" enums:"android,ios,web"`
	AppVersion string    `json:"app_version"`
	Locale     string    `json:"locale"`
	LastSeenAt time.Time `json:"last_seen_at"`
	CreatedAt  time.Time `json:"created_at"`
}

type Notification struct {
	ID        uuid.UUID         `json:"id"`
	Type      string            `json:"type"`
	Title     string            `json:"title"`
	Body      string            `json:"body"`
	Data      map[string]string `json:"data"`
	ReadAt    *time.Time        `json:"read_at"`
	CreatedAt time.Time         `json:"created_at"`
}

// DeviceInput is the body of POST /devices.
type DeviceInput struct {
	Platform   string `json:"platform" enums:"android,ios,web"`
	FCMToken   string `json:"fcm_token"`
	AppVersion string `json:"app_version"`
	Locale     string `json:"locale"`
}

func (in *DeviceInput) normalise() map[string]string {
	errs := map[string]string{}
	in.Platform = strings.ToLower(strings.TrimSpace(in.Platform))
	in.FCMToken = strings.TrimSpace(in.FCMToken)
	in.AppVersion = truncate(strings.TrimSpace(in.AppVersion), 50)
	in.Locale = truncate(strings.TrimSpace(in.Locale), 35)
	switch in.Platform {
	case PlatformAndroid, PlatformIOS, PlatformWeb:
	default:
		errs["platform"] = "must be android, ios or web"
	}
	if in.FCMToken == "" || len(in.FCMToken) > maxTokenLen {
		errs["fcm_token"] = fmt.Sprintf("is required (max %d characters)", maxTokenLen)
	}
	return errs
}

// SendInput is the body of POST /admin/notifications: send to every active
// user of a role, or to the listed users.
type SendInput struct {
	Role    string            `json:"role"`     // role code; or
	UserIDs []uuid.UUID       `json:"user_ids"` // these users
	Type    string            `json:"type"`     // default "announcement"; for deep links
	Title   string            `json:"title"`
	Body    string            `json:"body"`
	Data    map[string]string `json:"data"` // extra deep-link fields, e.g. template_id
}

// Data keys the API sets itself, or that FCM reserves.
func reservedKey(k string) bool {
	switch k {
	case "notification_id", "type", "from", "message_type", "collapse_key", "notification":
		return true
	}
	return strings.HasPrefix(k, "google.") || strings.HasPrefix(k, "gcm.")
}

func (in *SendInput) normalise() map[string]string {
	errs := map[string]string{}
	in.Role = strings.TrimSpace(in.Role)
	in.Title = strings.TrimSpace(in.Title)
	in.Body = strings.TrimSpace(in.Body)
	if in.Type == "" {
		in.Type = TypeAnnouncement
	}
	switch {
	case in.Role == "" && len(in.UserIDs) == 0:
		errs["role"] = "send either role or user_ids"
	case in.Role != "" && len(in.UserIDs) > 0:
		errs["role"] = "send either role or user_ids, not both"
	case len(in.UserIDs) > maxRecipients:
		errs["user_ids"] = fmt.Sprintf("at most %d users", maxRecipients)
	}
	if !typeRe.MatchString(in.Type) {
		errs["type"] = "must match ^[a-z][a-z0-9_]{1,49}$"
	}
	if in.Title == "" || len(in.Title) > maxTitleLen {
		errs["title"] = fmt.Sprintf("is required (max %d characters)", maxTitleLen)
	}
	if len(in.Body) > maxBodyLen {
		errs["body"] = fmt.Sprintf("max %d characters", maxBodyLen)
	}
	size := 0
	for k, v := range in.Data {
		size += len(k) + len(v)
		if k == "" || reservedKey(k) {
			errs["data"] = fmt.Sprintf("key %q is reserved", k)
		}
	}
	if len(in.Data) > maxDataKeys || size > maxDataBytes {
		errs["data"] = fmt.Sprintf("at most %d keys and %d bytes", maxDataKeys, maxDataBytes)
	}
	if in.Data == nil {
		in.Data = map[string]string{}
	}
	return errs
}

// SendResult reports what a broadcast did.
type SendResult struct {
	Recipients   int `json:"recipients"`    // inbox notifications written
	PushesQueued int `json:"pushes_queued"` // one per registered device
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
