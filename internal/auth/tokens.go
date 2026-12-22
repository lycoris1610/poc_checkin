package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/yourorg/checkin-api/internal/apperr"
)

// AccessClaims are the claims inside an access token. The role is included for
// clients' convenience only; the server always re-reads the user from the DB.
type AccessClaims struct {
	Role string `json:"role"`
	// Sid is the session (refresh token family) the token was issued for, so
	// ending the session stops its access tokens at once.
	Sid string `json:"sid,omitempty"`
	jwt.RegisteredClaims
}

// Subject is who an access token was issued to.
type Subject struct {
	UserID    uuid.UUID
	SessionID uuid.UUID // uuid.Nil for tokens issued before sessions were recorded
}

// Tokens issues and parses short-lived HS256 access tokens.
type Tokens struct {
	secret []byte
	issuer string
	ttl    time.Duration
	now    func() time.Time
}

func NewTokens(secret, issuer string, ttl time.Duration) *Tokens {
	return &Tokens{secret: []byte(secret), issuer: issuer, ttl: ttl, now: time.Now}
}

func (t *Tokens) Issue(userID, sessionID uuid.UUID, role string) (string, time.Time, error) {
	now := t.now()
	exp := now.Add(t.ttl)
	claims := AccessClaims{
		Role: role,
		Sid:  sessionID.String(),
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    t.issuer,
			Subject:   userID.String(),
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(exp),
			ID:        uuid.NewString(),
		},
	}
	s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(t.secret)
	return s, exp, err
}

// Parse validates an access token and returns who it was issued to.
func (t *Tokens) Parse(raw string) (Subject, error) {
	var claims AccessClaims
	_, err := jwt.ParseWithClaims(raw, &claims,
		func(*jwt.Token) (any, error) { return t.secret, nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithIssuer(t.issuer),
		jwt.WithExpirationRequired(),
		jwt.WithTimeFunc(t.now),
	)
	if errors.Is(err, jwt.ErrTokenExpired) {
		return Subject{}, apperr.ErrTokenExpired
	}
	if err != nil {
		return Subject{}, apperr.ErrInvalidToken
	}
	var sub Subject
	if sub.UserID, err = uuid.Parse(claims.Subject); err != nil {
		return Subject{}, apperr.ErrInvalidToken
	}
	if claims.Sid != "" {
		if sub.SessionID, err = uuid.Parse(claims.Sid); err != nil {
			return Subject{}, apperr.ErrInvalidToken
		}
	}
	return sub, nil
}

// newRefreshToken returns an opaque random token and the hash to store.
func newRefreshToken() (raw string, hash []byte, err error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", nil, err
	}
	raw = base64.RawURLEncoding.EncodeToString(b)
	return raw, hashRefreshToken(raw), nil
}

func hashRefreshToken(raw string) []byte {
	sum := sha256.Sum256([]byte(raw))
	return sum[:]
}
