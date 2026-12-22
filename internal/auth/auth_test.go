package auth

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/yourorg/checkin-api/internal/apperr"
)

const secret = "test-secret-test-secret-test-secret!"

func TestTokensRoundTrip(t *testing.T) {
	tk := NewTokens(secret, "test", time.Minute)
	id := uuid.New()
	sid := uuid.New()
	raw, exp, err := tk.Issue(id, sid, "driver")
	if err != nil {
		t.Fatal(err)
	}
	if time.Until(exp) > time.Minute || time.Until(exp) < 50*time.Second {
		t.Fatalf("unexpected expiry %v", exp)
	}
	got, err := tk.Parse(raw)
	if err != nil || got.UserID != id || got.SessionID != sid {
		t.Fatalf("Parse = %+v, %v; want %v / %v", got, err, id, sid)
	}
}

func TestTokensExpired(t *testing.T) {
	tk := NewTokens(secret, "test", time.Minute)
	tk.now = func() time.Time { return time.Now().Add(-2 * time.Minute) }
	raw, _, _ := tk.Issue(uuid.New(), uuid.New(), "driver")
	tk.now = time.Now
	if _, err := tk.Parse(raw); !errors.Is(err, apperr.ErrTokenExpired) {
		t.Fatalf("want ErrTokenExpired, got %v", err)
	}
}

func TestTokensWrongSecretOrIssuer(t *testing.T) {
	raw, _, _ := NewTokens(secret, "test", time.Minute).Issue(uuid.New(), uuid.New(), "driver")
	if _, err := NewTokens(strings.Repeat("y", 40), "test", time.Minute).Parse(raw); !errors.Is(err, apperr.ErrInvalidToken) {
		t.Fatalf("wrong secret: got %v", err)
	}
	if _, err := NewTokens(secret, "other", time.Minute).Parse(raw); !errors.Is(err, apperr.ErrInvalidToken) {
		t.Fatalf("wrong issuer: got %v", err)
	}
}

func TestRefreshTokenHash(t *testing.T) {
	raw, hash, err := newRefreshToken()
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) < 40 || !bytes.Equal(hash, hashRefreshToken(raw)) {
		t.Fatal("refresh token hash mismatch")
	}
	raw2, _, _ := newRefreshToken()
	if raw == raw2 {
		t.Fatal("refresh tokens must be random")
	}
}

func TestGoogleClaims(t *testing.T) {
	v := NewGoogleVerifier([]string{"web-client"}, []string{"example.com"}).(*googleVerifier)
	ok := map[string]any{"email": "A@Example.com", "email_verified": true, "hd": "example.com", "name": "A"}

	id, err := v.checkClaims("https://accounts.google.com", "web-client", "sub1", ok)
	if err != nil || id.Email != "a@example.com" || id.Subject != "sub1" {
		t.Fatalf("valid claims rejected: %v %+v", err, id)
	}
	cases := map[string]func() (string, string, map[string]any){
		"issuer":   func() (string, string, map[string]any) { return "evil.com", "web-client", ok },
		"audience": func() (string, string, map[string]any) { return "accounts.google.com", "other", ok },
		"unverified": func() (string, string, map[string]any) {
			return "accounts.google.com", "web-client", map[string]any{"email": "a@example.com", "email_verified": false, "hd": "example.com"}
		},
		"domain": func() (string, string, map[string]any) {
			return "accounts.google.com", "web-client", map[string]any{"email": "a@gmail.com", "email_verified": true}
		},
	}
	for name, f := range cases {
		iss, aud, claims := f()
		if _, err := v.checkClaims(iss, aud, "sub1", claims); err == nil {
			t.Errorf("%s: expected rejection", name)
		}
	}
}
