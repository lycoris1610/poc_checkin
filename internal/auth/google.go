package auth

import (
	"context"
	"fmt"
	"strings"

	"google.golang.org/api/idtoken"
)

// GoogleIdentity is the verified subset of a Google ID token.
type GoogleIdentity struct {
	Subject string
	Email   string
	Name    string
	Picture string
}

// GoogleVerifier checks a Google ID token sent by the mobile app.
type GoogleVerifier interface {
	Verify(ctx context.Context, rawIDToken string) (*GoogleIdentity, error)
}

type googleVerifier struct {
	clientIDs     map[string]bool
	hostedDomains map[string]bool
}

// NewGoogleVerifier accepts tokens whose audience is one of clientIDs and,
// if hostedDomains is non-empty, whose "hd" claim is one of them.
func NewGoogleVerifier(clientIDs, hostedDomains []string) GoogleVerifier {
	v := &googleVerifier{clientIDs: map[string]bool{}, hostedDomains: map[string]bool{}}
	for _, id := range clientIDs {
		v.clientIDs[id] = true
	}
	for _, d := range hostedDomains {
		v.hostedDomains[strings.ToLower(d)] = true
	}
	return v
}

func (v *googleVerifier) Verify(ctx context.Context, raw string) (*GoogleIdentity, error) {
	if len(v.clientIDs) == 0 {
		return nil, fmt.Errorf("google login is not configured (GOOGLE_CLIENT_IDS is empty)")
	}
	// Audience is checked below against several client IDs, so pass "" here.
	// idtoken.Validate checks the signature (Google's public keys) and expiry.
	p, err := idtoken.Validate(ctx, raw, "")
	if err != nil {
		return nil, err
	}
	return v.checkClaims(p.Issuer, p.Audience, p.Subject, p.Claims)
}

func (v *googleVerifier) checkClaims(iss, aud, sub string, claims map[string]any) (*GoogleIdentity, error) {
	if iss != "accounts.google.com" && iss != "https://accounts.google.com" {
		return nil, fmt.Errorf("unexpected issuer %q", iss)
	}
	if !v.clientIDs[aud] {
		return nil, fmt.Errorf("audience %q is not an allowed client ID", aud)
	}
	if sub == "" {
		return nil, fmt.Errorf("missing subject")
	}
	email, _ := claims["email"].(string)
	if email == "" {
		return nil, fmt.Errorf("token has no email (request the email scope)")
	}
	if verified, _ := claims["email_verified"].(bool); !verified {
		return nil, fmt.Errorf("email is not verified")
	}
	if len(v.hostedDomains) > 0 {
		hd, _ := claims["hd"].(string)
		if !v.hostedDomains[strings.ToLower(hd)] {
			return nil, fmt.Errorf("hosted domain %q is not allowed", hd)
		}
	}
	name, _ := claims["name"].(string)
	picture, _ := claims["picture"].(string)
	return &GoogleIdentity{Subject: sub, Email: strings.ToLower(email), Name: name, Picture: picture}, nil
}
