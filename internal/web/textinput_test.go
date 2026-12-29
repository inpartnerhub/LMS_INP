package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRejectInvalidText(t *testing.T) {
	var got string
	h := RejectInvalidText(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.FormValue("title")
		w.WriteHeader(http.StatusOK)
	}))
	cases := []struct {
		name, method, target, body string
		want                       int
	}{
		{"plain search", http.MethodGet, "/courses?q=k3+dasar", "", http.StatusOK},
		{"accents and emoji", http.MethodGet, "/courses?q=%C3%A9%F0%9F%98%80", "", http.StatusOK},
		{"NUL in value", http.MethodGet, "/courses?q=%00", "", http.StatusBadRequest},
		{"NUL in second value", http.MethodGet, "/courses?topic=a&topic=b%00", "", http.StatusBadRequest},
		{"NUL in key", http.MethodGet, "/courses?%00=a", "", http.StatusBadRequest},
		{"NUL in path", http.MethodGet, "/courses/a%00b", "", http.StatusBadRequest},
		{"broken UTF-8", http.MethodGet, "/courses?q=%ff", "", http.StatusBadRequest},
		{"form", http.MethodPost, "/x", "title=Kursus+Baru", http.StatusOK},
		{"NUL in form", http.MethodPost, "/x", "title=a%00", http.StatusBadRequest},
		{"unreadable form", http.MethodPost, "/x", "title=%zz", http.StatusBadRequest},
	}
	for _, tc := range cases {
		got = ""
		r := httptest.NewRequest(tc.method, tc.target, strings.NewReader(tc.body))
		if tc.method == http.MethodPost {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("%s: status = %d, want %d", tc.name, w.Code, tc.want)
		}
		if tc.name == "form" && got != "Kursus Baru" {
			t.Errorf("handler no longer sees the form, title = %q", got)
		}
	}
}
