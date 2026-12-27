package auth

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"inpartner-lms/internal/web"

	"github.com/go-chi/chi/v5"
	"github.com/pquerna/otp/totp"
	"golang.org/x/oauth2"
)

const googleTestPassword = "SandiPeserta#2026" // gitleaks:allow (fake)

// fakeGoogle is a minimal OpenID provider: it checks PKCE, hands every code
// out once and signs real RS256 ID tokens.
type fakeGoogle struct {
	*httptest.Server
	key *rsa.PrivateKey

	mu     sync.Mutex
	codes  map[string]url.Values
	claims map[string]any // overrides for the next ID tokens
	down   bool
}

func newFakeGoogle(t *testing.T) *fakeGoogle {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeGoogle{key: key, codes: map[string]url.Values{}, claims: map[string]any{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/certs", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "alg": "RS256", "use": "sig", "kid": "test",
			"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		}}})
	})
	mux.HandleFunc("/token", f.token)
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	return f
}

func (f *fakeGoogle) set(claims map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.claims = claims
}

func (f *fakeGoogle) token(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	f.mu.Lock()
	defer f.mu.Unlock()
	auth, ok := f.codes[r.PostForm.Get("code")]
	delete(f.codes, r.PostForm.Get("code"))
	sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
	if f.down || !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != auth.Get("code_challenge") ||
		r.PostForm.Get("client_secret") != "test-secret" || r.PostForm.Get("redirect_uri") != auth.Get("redirect_uri") {
		http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
		return
	}
	claims := map[string]any{
		"iss": f.URL, "aud": "test-client", "nonce": auth.Get("nonce"),
		"iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(),
	}
	for k, v := range f.claims {
		claims[k] = v
	}
	payload, _ := json.Marshal(claims)
	signing := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","kid":"test"}`)) + "." + base64.RawURLEncoding.EncodeToString(payload)
	digest := sha256.Sum256([]byte(signing))
	sig, _ := rsa.SignPKCS1v15(rand.Reader, f.key, crypto.SHA256, digest[:])
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token": "x", "token_type": "Bearer", "id_token": signing + "." + base64.RawURLEncoding.EncodeToString(sig),
	})
}

type googleTestEnv struct {
	*mfaTestEnv
	google *fakeGoogle
	lms    *httptest.Server
}

func setupGoogleTestEnv(t *testing.T) *googleTestEnv {
	t.Helper()
	base := setupMFATestEnv(t, true)
	fake := newFakeGoogle(t)
	handler := NewHandler(base.svc, web.NewLoginRateLimiter(5, 5*time.Minute), "inpartner_session", 24*time.Hour, false)

	var router http.Handler
	lms := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { router.ServeHTTP(w, r) }))
	t.Cleanup(lms.Close)
	handler.SetGoogleAuth(newGoogleAuth("test-client", "test-secret", lms.URL, fake.URL, oauth2.Endpoint{
		AuthURL: fake.URL + "/auth", TokenURL: fake.URL + "/token", AuthStyle: oauth2.AuthStyleInParams,
	}, fake.URL+"/certs"))
	router = web.NewRouter(web.Dependencies{
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		SessionCookieName: "inpartner_session",
		DB:                base.pool,
		SessionResolver:   base.svc,
		RegisterRoutes:    func(r chi.Router) { handler.RegisterRoutes(r) },
	})
	return &googleTestEnv{mfaTestEnv: base, google: fake, lms: lms}
}

// start opens /login/google and returns the parameters sent to Google.
func (e *googleTestEnv) start(t *testing.T, client *http.Client, query string) url.Values {
	t.Helper()
	resp, _ := doGET(t, client, e.lms.URL+"/login/google"+query)
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(loc.String(), e.google.URL+"/auth?") {
		t.Fatalf("GET /login/google = (%d, %q)", resp.StatusCode, resp.Header.Get("Location"))
	}
	return loc.Query()
}

// approve plays the user choosing an account at Google.
func (e *googleTestEnv) approve(auth url.Values) string {
	code := oauth2.GenerateVerifier()
	e.google.mu.Lock()
	e.google.codes[code] = auth
	e.google.mu.Unlock()
	return e.lms.URL + googleCallbackPath + "?" + url.Values{"code": {code}, "state": {auth.Get("state")}}.Encode()
}

// signIn runs the whole round trip and returns where the LMS sends the browser.
func (e *googleTestEnv) signIn(t *testing.T, client *http.Client, subject, query string) (string, string) {
	t.Helper()
	e.google.set(map[string]any{"sub": subject, "email": "orang@gmail.test"})
	resp, body := doGET(t, client, e.approve(e.start(t, client, query)))
	return resp.Header.Get("Location"), body
}

func (e *googleTestEnv) submitLink(t *testing.T, client *http.Client, email, password string) (*http.Response, string) {
	t.Helper()
	resp, page := doGET(t, client, e.lms.URL+"/login/google/link")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET link page = %d, location %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	return doPOST(t, client, e.lms.URL+"/login/google/link", url.Values{
		"csrf_token": {extractCSRF(t, page)}, "email": {email}, "password": {password},
	})
}

func (e *googleTestEnv) linkedSubject(t *testing.T, userID int64) string {
	t.Helper()
	var subject string
	if err := e.pool.QueryRow(context.Background(), `
		SELECT COALESCE((SELECT subject FROM user_identities WHERE user_id = $1), '')
	`, userID).Scan(&subject); err != nil {
		t.Fatal(err)
	}
	return subject
}

func (e *googleTestEnv) audited(t *testing.T, userID int64, action string) int {
	t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), `
		SELECT COUNT(*) FROM audit_logs WHERE actor_user_id = $1 AND action = $2
	`, userID, action).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (e *googleTestEnv) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := e.pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func signedIn(t *testing.T, client *http.Client, base string) bool {
	t.Helper()
	resp, _ := doGET(t, client, base+"/profile/google")
	return resp.StatusCode == http.StatusOK
}

func TestGoogleLinkThenSignInIntegration(t *testing.T) {
	env := setupGoogleTestEnv(t)
	userID, email := env.createUser(t, "g_basic", googleTestPassword)
	subject := env.prefix + "sub"
	client := newMFAClient(t)

	auth := env.start(t, client, "")
	for key, want := range map[string]string{
		"prompt": "select_account", "code_challenge_method": "S256", "response_type": "code",
		"redirect_uri": env.lms.URL + googleCallbackPath, "scope": "openid email",
	} {
		if auth.Get(key) != want {
			t.Errorf("auth param %s = %q, want %q", key, auth.Get(key), want)
		}
	}
	if auth.Get("nonce") == "" || auth.Get("state") == "" || auth.Get("code_challenge") == "" {
		t.Errorf("missing nonce, state or PKCE challenge: %v", auth)
	}

	// Even with a matching email the account is never linked on its own.
	env.google.set(map[string]any{"sub": subject, "email": email, "email_verified": true})
	resp, _ := doGET(t, client, env.approve(auth))
	if resp.Header.Get("Location") != "/login/google/link" || env.linkedSubject(t, userID) != "" || signedIn(t, client, env.lms.URL) {
		t.Fatalf("unlinked identity must stop at the link page, got %q", resp.Header.Get("Location"))
	}

	if resp, body := env.submitLink(t, client, email, "salah"); resp.StatusCode != http.StatusUnauthorized || !strings.Contains(body, "tidak valid") {
		t.Fatalf("wrong password = %d", resp.StatusCode)
	}
	if env.linkedSubject(t, userID) != "" {
		t.Fatal("wrong password must not link")
	}
	if resp, _ := env.submitLink(t, client, email, googleTestPassword); resp.Header.Get("Location") != "/dashboard" {
		t.Fatalf("link = (%d, %q)", resp.StatusCode, resp.Header.Get("Location"))
	}
	if env.linkedSubject(t, userID) != subject || !signedIn(t, client, env.lms.URL) || env.audited(t, userID, "auth.google_linked") != 1 {
		t.Fatal("link must be stored, audited and signed in")
	}

	// Next time, on another browser: straight in, to the page asked for.
	other := newMFAClient(t)
	if loc, _ := env.signIn(t, other, subject, "?next=/courses"); loc != "/courses" || !signedIn(t, other, env.lms.URL) {
		t.Fatalf("second sign-in went to %q", loc)
	}
	if loc, _ := env.signIn(t, newMFAClient(t), subject, "?next=https://evil.test"); loc != "/dashboard" {
		t.Fatalf("open redirect to %q", loc)
	}
}

func TestGoogleCallbackRejectsBadProofIntegration(t *testing.T) {
	env := setupGoogleTestEnv(t)
	userID, _ := env.createUser(t, "g_proof", googleTestPassword)
	subject := env.prefix + "sub"
	env.exec(t, `INSERT INTO user_identities (user_id, provider, subject) VALUES ($1, 'google', $2)`, userID, subject)

	expect := func(t *testing.T, client *http.Client, target, notice string) {
		t.Helper()
		resp, _ := doGET(t, client, target)
		if resp.Header.Get("Location") != "/login?notice="+notice {
			t.Fatalf("got %q, want notice %s", resp.Header.Get("Location"), notice)
		}
		if signedIn(t, client, env.lms.URL) {
			t.Fatal("must not be signed in")
		}
	}

	t.Run("callback of another browser", func(t *testing.T) {
		env.google.set(map[string]any{"sub": subject})
		expect(t, newMFAClient(t), env.approve(env.start(t, newMFAClient(t), "")), "google_expired")
	})
	t.Run("wrong state", func(t *testing.T) {
		client := newMFAClient(t)
		auth := env.start(t, client, "")
		auth.Set("state", "lain")
		expect(t, client, env.approve(auth), "google_expired")
	})
	t.Run("replayed callback", func(t *testing.T) {
		env.google.set(map[string]any{"sub": subject})
		client := newMFAClient(t)
		callback := env.approve(env.start(t, client, ""))
		if resp, _ := doGET(t, client, callback); resp.Header.Get("Location") != "/dashboard" {
			t.Fatalf("first use went to %q", resp.Header.Get("Location"))
		}
		resp, _ := doGET(t, client, callback)
		if resp.Header.Get("Location") != "/profile/google?notice=google_expired" {
			t.Fatalf("replay went to %q", resp.Header.Get("Location"))
		}
	})
	t.Run("PKCE of another flow", func(t *testing.T) {
		client := newMFAClient(t)
		auth := env.start(t, client, "")
		auth.Set("code_challenge", "lain")
		expect(t, client, env.approve(auth), "google_failed")
	})
	t.Run("cancelled at Google", func(t *testing.T) {
		client := newMFAClient(t)
		auth := env.start(t, client, "")
		expect(t, client, env.lms.URL+googleCallbackPath+"?error=access_denied&state="+auth.Get("state"), "google_cancelled")
	})
	for name, claims := range map[string]map[string]any{
		"wrong nonce":    {"sub": subject, "nonce": "lain"},
		"wrong audience": {"sub": subject, "aud": "aplikasi-lain"},
		"wrong issuer":   {"sub": subject, "iss": "https://evil.test"},
		"expired token":  {"sub": subject, "exp": time.Now().Add(-time.Hour).Unix()},
		"no subject":     {},
	} {
		t.Run(name, func(t *testing.T) {
			env.google.set(claims)
			client := newMFAClient(t)
			expect(t, client, env.approve(env.start(t, client, "")), "google_failed")
		})
	}
}

func TestGoogleRefusesAccountsIntegration(t *testing.T) {
	env := setupGoogleTestEnv(t)

	t.Run("status and role are checked at every sign-in", func(t *testing.T) {
		userID, _ := env.createUser(t, "g_status", googleTestPassword)
		subject := env.prefix + "status"
		env.exec(t, `INSERT INTO user_identities (user_id, provider, subject) VALUES ($1, 'google', $2)`, userID, subject)
		for status, want := range map[string]string{"suspended": "ditangguhkan", "inactive": "belum aktif"} {
			env.exec(t, `UPDATE users SET status = $2 WHERE id = $1`, userID, status)
			client := newMFAClient(t)
			if loc, body := env.signIn(t, client, subject, ""); loc != "" || !strings.Contains(body, want) || signedIn(t, client, env.lms.URL) {
				t.Errorf("%s account: location %q", status, loc)
			}
		}
		env.exec(t, `UPDATE users SET status = 'active' WHERE id = $1`, userID)
		env.exec(t, `INSERT INTO user_roles (user_id, role_id) SELECT $1, id FROM roles WHERE code = 'learning_admin'`, userID)
		client := newMFAClient(t)
		if loc, _ := env.signIn(t, client, subject, ""); loc != "/login?notice=google_admin" || signedIn(t, client, env.lms.URL) {
			t.Errorf("promoted admin went to %q", loc)
		}
		if env.audited(t, userID, "auth.google_rejected") != 1 {
			t.Error("refusal must be audited")
		}
	})

	t.Run("linking", func(t *testing.T) {
		admin, adminEmail := env.createUser(t, "g_admin", googleTestPassword)
		env.exec(t, `INSERT INTO user_roles (user_id, role_id) SELECT $1, id FROM roles WHERE code = 'super_admin'`, admin)
		temp, tempEmail := env.createUser(t, "g_temp", googleTestPassword)
		env.exec(t, `UPDATE users SET must_change_password = TRUE WHERE id = $1`, temp)
		taken, takenEmail := env.createUser(t, "g_taken", googleTestPassword)
		env.exec(t, `INSERT INTO user_identities (user_id, provider, subject) VALUES ($1, 'google', $2)`, taken, env.prefix+"old")

		for email, want := range map[string]string{
			adminEmail: "Akun administrator", tempEmail: "kata sandi sementara", takenEmail: "akun Google lain",
		} {
			client := newMFAClient(t)
			env.signIn(t, client, env.prefix+"new", "")
			resp, body := env.submitLink(t, client, email, googleTestPassword)
			if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, want) || signedIn(t, client, env.lms.URL) {
				t.Errorf("link %s = %d, want refusal %q", email, resp.StatusCode, want)
			}
		}
		if env.linkedSubject(t, admin) != "" || env.linkedSubject(t, temp) != "" || env.linkedSubject(t, taken) != env.prefix+"old" {
			t.Error("a refused link must change nothing")
		}
	})
}

func TestGoogleWithMFAIntegration(t *testing.T) {
	env := setupGoogleTestEnv(t)
	ctx := context.Background()
	userID, email := env.createUser(t, "g_mfa", googleTestPassword)
	setup, err := env.svc.BeginMFASetup(ctx, userID, email)
	if err != nil {
		t.Fatal(err)
	}
	code, _ := totp.GenerateCode(setup.Secret, time.Now())
	recovery, err := env.svc.ConfirmMFASetup(ctx, userID, 0, googleTestPassword, code, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	subject := env.prefix + "sub"
	enter := func(client *http.Client, code string) *http.Response {
		_, page := doGET(t, client, env.lms.URL+"/login/mfa")
		resp, _ := doPOST(t, client, env.lms.URL+"/login/mfa", url.Values{"csrf_token": {extractCSRF(t, page)}, "code": {code}})
		return resp
	}

	client := newMFAClient(t)
	env.signIn(t, client, subject, "?next=/courses")
	if resp, _ := env.submitLink(t, client, email, googleTestPassword); resp.Header.Get("Location") != "/login/mfa" {
		t.Fatalf("link went to %q", resp.Header.Get("Location"))
	}
	if resp := enter(client, "000000"); resp.StatusCode != http.StatusUnauthorized || env.linkedSubject(t, userID) != "" {
		t.Fatalf("wrong code = %d; the link must wait for the second factor", resp.StatusCode)
	}
	if resp := enter(client, recovery[0]); resp.Header.Get("Location") != "/courses" || env.linkedSubject(t, userID) != subject {
		t.Fatalf("right code went to %q", resp.Header.Get("Location"))
	}

	// A linked account still needs its code.
	other := newMFAClient(t)
	if loc, _ := env.signIn(t, other, subject, ""); loc != "/login/mfa" || signedIn(t, other, env.lms.URL) {
		t.Fatalf("MFA skipped, went to %q", loc)
	}
	if resp := enter(other, recovery[1]); resp.Header.Get("Location") != "/dashboard" {
		t.Fatalf("MFA sign-in went to %q", resp.Header.Get("Location"))
	}

	// Shared computer: someone leaves the link page open, then the owner signs
	// in with password and code. The leftover Google account must not stick.
	env.exec(t, `DELETE FROM user_identities WHERE user_id = $1`, userID)
	shared := newMFAClient(t)
	env.signIn(t, shared, env.prefix+"stranger", "")
	_, login := doGET(t, shared, env.lms.URL+"/login")
	doPOST(t, shared, env.lms.URL+"/login", url.Values{"csrf_token": {extractCSRF(t, login)}, "email": {email}, "password": {googleTestPassword}})
	if resp := enter(shared, recovery[2]); resp.Header.Get("Location") != "/dashboard" || env.linkedSubject(t, userID) != "" {
		t.Fatalf("leftover link attached to %q", env.linkedSubject(t, userID))
	}
}

func TestGoogleProfileIntegration(t *testing.T) {
	env := setupGoogleTestEnv(t)
	userID, email := env.createUser(t, "g_profile", googleTestPassword)
	_, otherEmail := env.createUser(t, "g_other", googleTestPassword)
	subject := env.prefix + "sub"
	client := newMFAClient(t)
	_, login := doGET(t, client, env.lms.URL+"/login")
	doPOST(t, client, env.lms.URL+"/login", url.Values{"csrf_token": {extractCSRF(t, login)}, "email": {email}, "password": {googleTestPassword}})

	// The form cannot be pointed at someone else's account.
	if loc, _ := env.signIn(t, client, subject, ""); loc != "/login/google/link" {
		t.Fatalf("went to %q", loc)
	}
	if resp, _ := env.submitLink(t, client, otherEmail, googleTestPassword); resp.Header.Get("Location") != "/profile/google?notice=google_linked" {
		t.Fatalf("link from profile = (%d, %q)", resp.StatusCode, resp.Header.Get("Location"))
	}
	if env.linkedSubject(t, userID) != subject {
		t.Fatal("the signed-in account must be the one linked")
	}
	var active int
	if err := env.pool.QueryRow(context.Background(), `SELECT COUNT(*) FROM sessions WHERE user_id = $1 AND revoked_at IS NULL`, userID).Scan(&active); err != nil || active != 1 {
		t.Fatalf("active sessions = %d (%v), the replaced one must end", active, err)
	}

	elsewhere := newMFAClient(t)
	env.signIn(t, elsewhere, subject, "")
	_, page := doGET(t, client, env.lms.URL+"/profile/google")
	if !strings.Contains(page, "orang@gmail.test") {
		t.Error("profile must show which Google account is linked")
	}
	_, changePage := doGET(t, client, env.lms.URL+"/profile/change-password")
	newPassword := googleTestPassword + "x"
	_, changed := doPOST(t, client, env.lms.URL+"/profile/change-password", url.Values{
		"csrf_token": {extractCSRF(t, changePage)}, "current_password": {googleTestPassword},
		"new_password": {newPassword}, "confirm_password": {newPassword},
	})
	if !strings.Contains(changed, "orang@gmail.test masih terhubung") {
		t.Error("changing the password must point out the Google account that still works")
	}
	elsewhere = newMFAClient(t)
	env.signIn(t, elsewhere, subject, "")
	_, page = doGET(t, client, env.lms.URL+"/profile/google")
	unlink := func(password string) *http.Response {
		resp, _ := doPOST(t, client, env.lms.URL+"/profile/google/unlink", url.Values{"csrf_token": {extractCSRF(t, page)}, "current_password": {password}})
		return resp
	}
	if resp := unlink("salah"); resp.StatusCode != http.StatusUnprocessableEntity || env.linkedSubject(t, userID) == "" {
		t.Fatalf("unlink with wrong password = %d", resp.StatusCode)
	}
	if resp := unlink(newPassword); resp.StatusCode != http.StatusOK || env.linkedSubject(t, userID) != "" || env.audited(t, userID, "auth.google_unlinked") != 1 {
		t.Fatalf("unlink = %d", resp.StatusCode)
	}
	if !signedIn(t, client, env.lms.URL) || signedIn(t, elsewhere, env.lms.URL) {
		t.Error("unlinking keeps this session and ends the others")
	}
}

func TestGoogleOutageKeepsPasswordLoginIntegration(t *testing.T) {
	env := setupGoogleTestEnv(t)
	_, email := env.createUser(t, "g_down", googleTestPassword)
	env.google.mu.Lock()
	env.google.down = true
	env.google.mu.Unlock()

	client := newMFAClient(t)
	for i := range loginIPAttempts {
		if loc, _ := env.signIn(t, client, "x", ""); loc != "/login?notice=google_failed" {
			t.Fatalf("outage, attempt %d went to %q", i, loc)
		}
	}
	if loc, _ := env.signIn(t, client, "x", ""); loc != "/login?notice=google_busy" {
		t.Fatalf("over the limit went to %q", loc)
	}
	_, login := doGET(t, client, env.lms.URL+"/login")
	resp, _ := doPOST(t, client, env.lms.URL+"/login", url.Values{"csrf_token": {extractCSRF(t, login)}, "email": {email}, "password": {googleTestPassword}})
	if resp.Header.Get("Location") != "/dashboard" {
		t.Fatalf("password login during outage = (%d, %q)", resp.StatusCode, resp.Header.Get("Location"))
	}
}

func TestGoogleLinkAttemptsAreLimitedIntegration(t *testing.T) {
	env := setupGoogleTestEnv(t)
	_, email := env.createUser(t, "g_limit", googleTestPassword)
	client := newMFAClient(t)
	env.signIn(t, client, env.prefix+"sub", "")
	for range 5 {
		env.submitLink(t, client, email, "salah")
	}
	if resp, _ := env.submitLink(t, client, email, googleTestPassword); resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("sixth attempt = %d, want 429 with Retry-After", resp.StatusCode)
	}
}

// A link removed by an admin reset must beat a sign-in already on its way.
func TestGoogleSignInRechecksLinkIntegration(t *testing.T) {
	env := setupGoogleTestEnv(t)
	userID, email := env.createUser(t, "g_race", googleTestPassword)
	u := verifiedLoginUser{userID: userID, email: email, status: "active"}
	identity := GoogleIdentity{Subject: env.prefix + "gone"}
	if _, err := env.svc.completeLogin(context.Background(), u, "", "", "", googleStep{identity: &identity}); !errors.Is(err, ErrGoogleNotLinked) {
		t.Fatalf("err = %v, want ErrGoogleNotLinked", err)
	}
}
