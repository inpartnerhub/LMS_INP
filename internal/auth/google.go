package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const (
	googleProvider     = "google"
	googleCallbackPath = "/login/google/callback"
	// googleFlowTTL bounds both the round trip to Google and the time to enter
	// the LMS password on the linking page.
	googleFlowTTL     = 10 * time.Minute
	googleHTTPTimeout = 10 * time.Second
)

// GoogleIdentity is a Google account proven by a verified ID token.
type GoogleIdentity struct {
	// Subject is Google's stable account ID, the only key used to find a user.
	Subject string `json:"sub"`
	// Email is for display only: the LMS does not verify who owns an email.
	Email string `json:"email"`
}

// googleFlow is the browser-bound state of one round trip to Google.
type googleFlow struct {
	State    string    `json:"state"`
	Nonce    string    `json:"nonce"`
	Verifier string    `json:"verifier"`
	NextPath string    `json:"next"`
	Expires  time.Time `json:"exp"`
}

func (f googleFlow) expiresAt() time.Time { return f.Expires }

// pendingGoogleLink is a proven Google account waiting for the LMS password.
type pendingGoogleLink struct {
	Identity GoogleIdentity `json:"identity"`
	NextPath string         `json:"next"`
	Expires  time.Time      `json:"exp"`
	// ChallengeHash is set once the password was accepted and only the MFA code
	// is missing. It ties the link to that one sign-in: on a shared computer a
	// leftover cookie must not attach its Google account to whoever signs in next.
	ChallengeHash string `json:"challenge"`
}

func (l pendingGoogleLink) expiresAt() time.Time { return l.Expires }

// GoogleAuth talks to Google and seals the short-lived sign-in cookies.
type GoogleAuth struct {
	oauth    oauth2.Config
	verifier *oidc.IDTokenVerifier
	client   *http.Client
	flowKey  []byte
	linkKey  []byte
}

// NewGoogleAuth returns nil when Google sign-in is not configured. It makes no
// network call, so an outage at Google never keeps the LMS from starting.
func NewGoogleAuth(clientID, clientSecret, baseURL string) *GoogleAuth {
	if clientID == "" || clientSecret == "" {
		return nil
	}
	return newGoogleAuth(clientID, clientSecret, baseURL, "https://accounts.google.com", oauth2.Endpoint{
		AuthURL:   "https://accounts.google.com/o/oauth2/v2/auth",
		TokenURL:  "https://oauth2.googleapis.com/token",
		AuthStyle: oauth2.AuthStyleInParams,
	}, "https://www.googleapis.com/oauth2/v3/certs")
}

func newGoogleAuth(clientID, clientSecret, baseURL, issuer string, endpoint oauth2.Endpoint, jwksURL string) *GoogleAuth {
	client := &http.Client{Timeout: googleHTTPTimeout}
	keySet := oidc.NewRemoteKeySet(oidc.ClientContext(context.Background(), client), jwksURL)
	return &GoogleAuth{
		oauth: oauth2.Config{
			ClientID:     clientID,
			ClientSecret: clientSecret,
			Endpoint:     endpoint,
			RedirectURL:  strings.TrimRight(baseURL, "/") + googleCallbackPath,
			Scopes:       []string{oidc.ScopeOpenID, "email"},
		},
		verifier: oidc.NewVerifier(issuer, keySet, &oidc.Config{ClientID: clientID}),
		client:   client,
		flowKey:  deriveGoogleKey(clientSecret, "flow"),
		linkKey:  deriveGoogleKey(clientSecret, "link"),
	}
}

// deriveGoogleKey gives each cookie its own key, so one kind can never be
// replayed as the other.
func deriveGoogleKey(clientSecret, purpose string) []byte {
	mac := hmac.New(sha256.New, []byte(clientSecret))
	mac.Write([]byte("inpartner-google-" + purpose + "-v1"))
	return mac.Sum(nil)
}

// begin creates a fresh flow and the Google URL that starts it.
func (g *GoogleAuth) begin(nextPath string) (googleFlow, string) {
	flow := googleFlow{
		State:    oauth2.GenerateVerifier(),
		Nonce:    oauth2.GenerateVerifier(),
		Verifier: oauth2.GenerateVerifier(),
		NextPath: nextPath,
		Expires:  time.Now().Add(googleFlowTTL),
	}
	return flow, g.oauth.AuthCodeURL(flow.State,
		oidc.Nonce(flow.Nonce),
		oauth2.S256ChallengeOption(flow.Verifier),
		// Always show the account chooser: computers here are often shared.
		oauth2.SetAuthURLParam("prompt", "select_account"),
	)
}

// exchange trades the one-time code for a verified Google identity.
func (g *GoogleAuth) exchange(ctx context.Context, code string, flow googleFlow) (GoogleIdentity, error) {
	ctx, cancel := context.WithTimeout(oidc.ClientContext(ctx, g.client), googleHTTPTimeout)
	defer cancel()

	token, err := g.oauth.Exchange(ctx, code, oauth2.VerifierOption(flow.Verifier))
	if err != nil {
		return GoogleIdentity{}, fmt.Errorf("exchange google code: %w", err)
	}
	rawIDToken, ok := token.Extra("id_token").(string)
	if !ok || rawIDToken == "" {
		return GoogleIdentity{}, errors.New("google response has no id_token")
	}
	idToken, err := g.verifier.Verify(ctx, rawIDToken)
	if err != nil {
		return GoogleIdentity{}, fmt.Errorf("verify google id_token: %w", err)
	}
	if subtle.ConstantTimeCompare([]byte(idToken.Nonce), []byte(flow.Nonce)) != 1 {
		return GoogleIdentity{}, errors.New("google id_token nonce mismatch")
	}
	if strings.TrimSpace(idToken.Subject) == "" || len(idToken.Subject) > 255 {
		return GoogleIdentity{}, errors.New("google id_token has no usable subject")
	}
	var claims struct {
		Email string `json:"email"`
	}
	if err := idToken.Claims(&claims); err != nil {
		return GoogleIdentity{}, fmt.Errorf("read google id_token claims: %w", err)
	}
	if len(claims.Email) > 254 {
		claims.Email = ""
	}
	return GoogleIdentity{Subject: idToken.Subject, Email: claims.Email}, nil
}

// sealGoogleCookie encrypts a cookie payload, so the browser can neither read
// nor change which Google account is being linked.
func sealGoogleCookie(key []byte, payload any) (string, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	sealed, err := encryptMFASecret(key, string(raw))
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(sealed), nil
}

// openGoogleCookie reports false for a forged, damaged or expired cookie.
func openGoogleCookie[T interface{ expiresAt() time.Time }](key []byte, value string) (T, bool) {
	var payload, none T
	sealed, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return none, false
	}
	raw, err := decryptMFASecret(key, sealed)
	if err != nil || json.Unmarshal([]byte(raw), &payload) != nil {
		return none, false
	}
	if !payload.expiresAt().After(time.Now()) {
		return none, false
	}
	return payload, true
}
