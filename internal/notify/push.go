package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

// Message is one push to one device.
type Message struct {
	Token string
	Title string
	Body  string
	Data  map[string]string // FCM data values must be strings
}

// Sender delivers a push to a device.
type Sender interface {
	Send(ctx context.Context, m Message) error
}

// ErrTokenGone means the device token is no longer valid (app uninstalled,
// token rotated): delete the device and don't retry.
var ErrTokenGone = errors.New("push: device token is no longer registered")

// SendError is a failed push other than ErrTokenGone.
type SendError struct {
	Status     int
	Code       string // FCM errorCode or status, e.g. QUOTA_EXCEEDED
	Message    string
	Permanent  bool          // retrying won't help (a malformed message)
	RetryAfter time.Duration // from the Retry-After header, when sent
}

func (e *SendError) Error() string {
	return fmt.Sprintf("push: FCM %d %s: %s", e.Status, e.Code, e.Message)
}

// LogSender stands in when FCM isn't configured: it logs each push and
// reports success, so the inbox and job flow work in development.
type LogSender struct{}

func (LogSender) Send(ctx context.Context, m Message) error {
	slog.InfoContext(ctx, "push not sent (FCM_CREDENTIALS_FILE not set)",
		"title", m.Title, "token_suffix", tokenSuffix(m.Token), "data", m.Data)
	return nil
}

func tokenSuffix(t string) string {
	if len(t) > 8 {
		return "…" + t[len(t)-8:]
	}
	return t
}

const fcmScope = "https://www.googleapis.com/auth/firebase.messaging"

// FCM sends through the Firebase Cloud Messaging HTTP v1 API.
type FCM struct {
	client *http.Client // adds the OAuth2 bearer token
	url    string       // https://fcm.googleapis.com/v1/projects/{project}/messages:send
}

// NewFCM builds a sender from a service account JSON key.
func NewFCM(ctx context.Context, serviceAccountJSON []byte) (*FCM, error) {
	creds, err := google.CredentialsFromJSONWithType(ctx, serviceAccountJSON, google.ServiceAccount, fcmScope)
	if err != nil {
		return nil, fmt.Errorf("FCM credentials: %w", err)
	}
	if creds.ProjectID == "" {
		return nil, errors.New("FCM credentials: the key has no project_id")
	}
	hc := oauth2.NewClient(ctx, creds.TokenSource)
	hc.Timeout = 15 * time.Second
	return &FCM{
		client: hc,
		url:    "https://fcm.googleapis.com/v1/projects/" + creds.ProjectID + "/messages:send",
	}, nil
}

func (f *FCM) Send(ctx context.Context, m Message) error {
	body, err := json.Marshal(map[string]any{"message": map[string]any{
		"token":        m.Token,
		"notification": map[string]string{"title": m.Title, "body": m.Body},
		"data":         m.Data,
		"android":      map[string]any{"priority": "high"},
		"apns": map[string]any{
			"headers": map[string]string{"apns-priority": "10"},
			"payload": map[string]any{"aps": map[string]any{"sound": "default"}},
		},
	}})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := f.client.Do(req)
	if err != nil {
		return fmt.Errorf("push: %w", err) // network or OAuth trouble: retry
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	return classify(resp.StatusCode, resp.Header.Get("Retry-After"), b)
}

// classify turns an FCM error response into ErrTokenGone or a *SendError.
// See https://firebase.google.com/docs/reference/fcm/rest/v1/ErrorCode.
func classify(status int, retryAfter string, body []byte) error {
	var parsed struct {
		Error struct {
			Message string `json:"message"`
			Status  string `json:"status"`
			Details []struct {
				Type      string `json:"@type"`
				ErrorCode string `json:"errorCode"`
			} `json:"details"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &parsed)
	code := parsed.Error.Status
	for _, d := range parsed.Error.Details {
		if d.ErrorCode != "" {
			code = d.ErrorCode
		}
	}
	msg := parsed.Error.Message
	switch {
	case code == "UNREGISTERED", code == "SENDER_ID_MISMATCH":
		return ErrTokenGone
	case code == "INVALID_ARGUMENT" && strings.Contains(strings.ToLower(msg), "registration token"):
		return ErrTokenGone // a token that was never valid
	}
	e := &SendError{Status: status, Code: code, Message: msg}
	if s, err := strconv.Atoi(strings.TrimSpace(retryAfter)); err == nil && s > 0 {
		e.RetryAfter = time.Duration(s) * time.Second
	}
	// 429 and 5xx are temporary. 401/403 usually mean wrong credentials, which
	// an operator can fix, so those retry too. Any other 4xx is our message.
	e.Permanent = status >= 400 && status < 500 &&
		status != http.StatusTooManyRequests && status != http.StatusUnauthorized && status != http.StatusForbidden
	return e
}
