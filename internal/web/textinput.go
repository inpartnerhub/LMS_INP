package web

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"
)

// ValidRequestText reports whether the path and query hold text PostgreSQL can
// store: valid UTF-8 without NUL bytes. Anything else would reach a query and
// come back as a 500.
func ValidRequestText(r *http.Request) bool {
	return validText(r.URL.Path) && validValues(r.URL.Query())
}

func validText(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

func validValues(values url.Values) bool {
	for key, list := range values {
		if !validText(key) {
			return false
		}
		for _, v := range list {
			if !validText(v) {
				return false
			}
		}
	}
	return true
}

// RejectInvalidText answers 400 when the address or a submitted form field
// holds text the database cannot store. It runs after CSRFMiddleware, which
// has already limited the body size. Uploaded file contents are not touched,
// and a multipart body is only looked at when it has been parsed already.
func RejectInvalidText(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ok := ValidRequestText(r)
		if ok && r.Method != http.MethodGet && r.Method != http.MethodHead {
			if r.MultipartForm != nil {
				ok = validValues(r.MultipartForm.Value)
			} else if strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
				if err := r.ParseForm(); err != nil {
					// ParseForm reports an error only once, so it must be
					// answered here or the handler would see an empty form.
					var maxErr *http.MaxBytesError
					if errors.As(err, &maxErr) {
						Render(w, r, http.StatusRequestEntityTooLarge, ErrorPage("413: Ukuran Permintaan Terlalu Besar", "Ukuran berkas atau formulir yang dikirim melebihi batas maksimum server.", "/"))
						return
					}
					ok = false
				} else {
					ok = validValues(r.PostForm)
				}
			}
		}
		if !ok {
			Render(w, r, http.StatusBadRequest, ErrorPage("400: Permintaan Tidak Valid", "Alamat atau isian memuat karakter yang tidak didukung. Periksa kembali lalu coba lagi.", "/"))
			return
		}
		next.ServeHTTP(w, r)
	})
}
