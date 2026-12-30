package registration

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"inpartner-lms/internal/web"
)

// TestSubmitRegister_RateLimitedBeforeService proves excess public registration
// attempts are rejected with 429 before the service (and its Argon2id hashing)
// is invoked: the handler is built with a nil service, so reaching it would panic.
func TestSubmitRegister_RateLimitedBeforeService(t *testing.T) {
	limiter := web.NewRateLimiter(2, time.Hour)
	limiter.RecordFailure("register-ip:203.0.113.9")
	limiter.RecordFailure("register-ip:203.0.113.9")

	h := &Handler{svc: nil, ipLimiter: limiter}

	form := url.Values{
		"full_name":         {"Penyerang"},
		"email":             {"spam@example.test"},
		"password":          {"SandiUji-4821"},
		"password_confirm":  {"SandiUji-4821"},
		"organization_name": {"PT Spam"},
	}
	req := httptest.NewRequest(http.MethodPost, "/register", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.RemoteAddr = "203.0.113.9:54321"
	rec := httptest.NewRecorder()

	h.submitRegister(rec, req)

	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 for rate-limited registration, got %d", rec.Code)
	}
}

// TestSubmitRegister_RateLimitedByIPEmail covers the IP+email key: the same
// source flooding one email is limited, but the victim registering from a
// different IP is not locked out by the attacker's attempts.
func TestSubmitRegister_RateLimitedByIPEmail(t *testing.T) {
	limiter := web.NewRateLimiter(1, time.Hour)
	limiter.RecordFailure("register-ipemail:198.51.100.23:target@example.test")

	h := &Handler{svc: nil, rateLimiter: limiter}

	form := url.Values{
		"full_name":        {"Penyerang"},
		"email":            {"Target@Example.Test"},
		"password":         {"SandiUji-4821"},
		"password_confirm": {"SandiUji-4821"},
	}
	req := httptest.NewRequest(http.MethodPost, "/register", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.RemoteAddr = "198.51.100.23:54321"
	rec := httptest.NewRecorder()

	h.submitRegister(rec, req)

	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 for IP+email-rate-limited registration, got %d", rec.Code)
	}

	// Same email from another IP: not limited (reaches validation, 422 for
	// the deliberately mismatched confirmation, proving no email lockout).
	h2 := &Handler{svc: NewService(nil), rateLimiter: limiter}
	form.Set("password_confirm", "Different123!")
	req2 := httptest.NewRequest(http.MethodPost, "/register", strings.NewReader(form.Encode()))
	req2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req2.RemoteAddr = "198.51.100.99:54321"
	rec2 := httptest.NewRecorder()
	h2.submitRegister(rec2, req2)
	if rec2.Code == http.StatusTooManyRequests {
		t.Fatalf("victim email locked out from a different IP: got 429")
	}
}

// postRegister submits a form that passes both limits but fails validation
// (422), so no database is needed to see whether a limit was hit.
func postRegister(h *Handler, ip, email string) *httptest.ResponseRecorder {
	form := url.Values{
		"full_name":        {"Peserta"},
		"email":            {email},
		"password":         {"SandiUji-4821"},
		"password_confirm": {"SandiLain-4821"},
	}
	req := httptest.NewRequest(http.MethodPost, "/register", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.RemoteAddr = ip + ":54321"
	rec := httptest.NewRecorder()
	h.submitRegister(rec, req)
	return rec
}

// A class signing up from one address must fit in the per-IP limit, which
// still stops a flood that uses a new email every time.
func TestSubmitRegister_ClassBehindOneIP(t *testing.T) {
	h := NewHandler(NewService(nil), nil)
	for i := 0; i < registerIPAttempts; i++ {
		if rec := postRegister(h, "198.51.100.7", fmt.Sprintf("peserta%d@example.test", i)); rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("person %d = %d, want 422 (not limited)", i+1, rec.Code)
		}
	}
	rec := postRegister(h, "198.51.100.7", "berikutnya@example.test")
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("past the IP limit = %d, want 429 with Retry-After", rec.Code)
	}
	if rec := postRegister(h, "198.51.100.8", "berikutnya@example.test"); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("another IP = %d, want 422 (not limited)", rec.Code)
	}
}

// One email stays capped at 10 attempts, and retrying it once blocked must not
// use up the IP quota shared by everyone behind the same address.
func TestSubmitRegister_BlockedEmailDoesNotLockTheIP(t *testing.T) {
	h := NewHandler(NewService(nil), nil)
	for i := 0; i < registerIPAttempts+10; i++ {
		want := http.StatusUnprocessableEntity
		if i >= 10 {
			want = http.StatusTooManyRequests
		}
		if rec := postRegister(h, "198.51.100.7", "sama@example.test"); rec.Code != want {
			t.Fatalf("attempt %d = %d, want %d", i+1, rec.Code, want)
		}
	}
	if rec := postRegister(h, "198.51.100.7", "lain@example.test"); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("someone else on the same IP = %d, want 422 (not limited)", rec.Code)
	}
}
