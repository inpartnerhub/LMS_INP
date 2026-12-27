package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// Course pictures must not use up the page limit: people on one office
// address would be locked out of the login form.
func TestCourseImagesDoNotUseThePageLimit(t *testing.T) {
	h := PublicRateLimitMiddleware(NewRateLimiter(2, time.Minute), nil, NewRateLimiter(300, time.Minute))(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	get := func(path string) int {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.RemoteAddr = "198.51.100.10:1234"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	for i := range 300 {
		if got := get("/courses/7/thumbnail?w=400"); got != http.StatusOK {
			t.Fatalf("picture %d = %d, want 200", i+1, got)
		}
	}
	if got := get("/courses/7/thumbnail"); got != http.StatusTooManyRequests {
		t.Fatalf("picture over its own limit = %d, want 429", got)
	}
	// Look-alike paths still count as pages.
	for _, path := range []string{"/login", "/courses/x/thumbnail"} {
		if got := get(path); got != http.StatusOK {
			t.Fatalf("%s after 300 pictures = %d, want 200", path, got)
		}
	}
	if got := get("/login"); got != http.StatusTooManyRequests {
		t.Fatalf("page over its limit = %d, want 429", got)
	}
}
