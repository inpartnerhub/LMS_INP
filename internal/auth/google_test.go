package auth

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

func TestGoogleOffByDefault(t *testing.T) {
	if NewGoogleAuth("", "", "https://lms.test") != nil {
		t.Fatal("no credentials must mean no Google sign-in")
	}
	h := NewHandler(nil, nil, "s", time.Hour, false)
	h.SetGoogleAuth(NewGoogleAuth("", "", "https://lms.test"))
	r := chi.NewRouter()
	h.RegisterRoutes(r)
	for _, path := range []string{"/login/google", googleCallbackPath, "/login/google/link", "/profile/google"} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, rec.Code)
		}
	}
}

func TestLoginPageGoogleButton(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		var buf bytes.Buffer
		if err := LoginPage("", "/courses?q=a&page=2", "", "", enabled).Render(context.Background(), &buf); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(buf.String(), `href="/login/google?next=%2Fcourses%3Fq%3Da%26page%3D2"`); got != enabled {
			t.Errorf("enabled=%v: button present = %v", enabled, got)
		}
	}
}

func TestGoogleCookiesAreSealed(t *testing.T) {
	g := NewGoogleAuth("id", "secret", "https://lms.test/")
	if g.oauth.RedirectURL != "https://lms.test/login/google/callback" {
		t.Fatalf("redirect URL = %q", g.oauth.RedirectURL)
	}
	link := pendingGoogleLink{Identity: GoogleIdentity{Subject: "42", Email: "a@b.test"}, Expires: time.Now().Add(time.Minute)}
	value, err := sealGoogleCookie(g.linkKey, link)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := openGoogleCookie[pendingGoogleLink](g.linkKey, value); !ok || got.Identity != link.Identity {
		t.Fatalf("round trip = (%+v, %v)", got, ok)
	}
	tampered := "A" + value[1:]
	if tampered == value {
		tampered = "B" + value[1:]
	}
	if _, ok := openGoogleCookie[pendingGoogleLink](g.linkKey, tampered); ok {
		t.Error("tampered cookie accepted")
	}
	if _, ok := openGoogleCookie[googleFlow](g.flowKey, value); ok {
		t.Error("a link cookie must not open as a flow cookie")
	}
	link.Expires = time.Now().Add(-time.Second)
	expired, _ := sealGoogleCookie(g.linkKey, link)
	if _, ok := openGoogleCookie[pendingGoogleLink](g.linkKey, expired); ok {
		t.Error("expired cookie accepted")
	}
}
