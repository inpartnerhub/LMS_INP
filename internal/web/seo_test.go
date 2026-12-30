package web

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-chi/chi/v5"
)

const (
	testBaseURL  = "https://lms.example.test"
	jsonLDOpen   = `<script type="application/ld+json">`
	noIndexMeta  = `<meta name="robots" content="noindex, nofollow">`
	indexMeta    = `<meta name="robots" content="index, follow">`
	canonicalTag = `<link rel="canonical"`
)

type stubSitemapCourses struct {
	items []SitemapCourse
	err   error
	calls int
}

func (s *stubSitemapCourses) ListPublicSitemapCourses(context.Context) ([]SitemapCourse, error) {
	s.calls++
	return s.items, s.err
}

func serve(h http.Handler, method, target string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func sitemapLocs(t *testing.T, rec *httptest.ResponseRecorder) map[string]string {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("sitemap status = %d, want 200", rec.Code)
	}
	var parsed sitemapURLSet
	if err := xml.Unmarshal(rec.Body.Bytes(), &parsed); err != nil {
		t.Fatalf("invalid sitemap XML: %v\n%s", err, rec.Body)
	}
	locs := make(map[string]string, len(parsed.URLs))
	for _, u := range parsed.URLs {
		locs[u.Loc] = u.LastMod
	}
	return locs
}

func TestRobotsTxt(t *testing.T) {
	router := NewRouter(Dependencies{BaseURL: testBaseURL + "/"})
	rec := serve(router, http.MethodGet, "http://evil.example/robots.txt")
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("GET /robots.txt = %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	lines := strings.Split(rec.Body.String(), "\n")
	for _, want := range []string{
		"User-agent: *", "Allow: /api/v1/certificates/verify/", "Disallow: /admin/", "Disallow: /api/", "Disallow: /dashboard",
		"Disallow: /my-", "Sitemap: " + testBaseURL + "/sitemap.xml",
	} {
		if !slices.Contains(lines, want) {
			t.Errorf("robots.txt missing line %q\n%s", want, rec.Body)
		}
	}
	if strings.Contains(rec.Body.String(), "evil.example") {
		t.Error("robots.txt must not use the Host header")
	}

	// Crawlers must be able to open every fixed public page, and the pages
	// whose noindex they have to read.
	open := append([]string{"/verify", "/verify/token", "/login", "/register", "/courses/kursus", "/static/x.css"}, staticSitemapPaths...)
	for _, path := range open {
		for _, blocked := range robotsDisallow {
			if strings.HasPrefix(path, blocked) {
				t.Errorf("robots.txt blocks %s through %q", path, blocked)
			}
		}
	}

	if head := serve(router, http.MethodHead, "/robots.txt"); head.Code != http.StatusOK || head.Body.Len() != 0 {
		t.Errorf("HEAD /robots.txt = %d with %d bytes, want 200 without a body", head.Code, head.Body.Len())
	}
}

func TestSitemapXML(t *testing.T) {
	provider := &stubSitemapCourses{items: []SitemapCourse{
		{Slug: "manajemen-risiko", UpdatedAt: time.Date(2026, 12, 20, 10, 30, 0, 0, time.UTC)},
	}}
	router := NewRouter(Dependencies{BaseURL: testBaseURL, SitemapCourses: provider})

	rec := serve(router, http.MethodGet, "http://evil.example/sitemap.xml")
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/xml") {
		t.Errorf("Content-Type = %q, want application/xml", ct)
	}
	locs := sitemapLocs(t, rec)
	for _, path := range staticSitemapPaths {
		if _, ok := locs[testBaseURL+path]; !ok {
			t.Errorf("sitemap missing %s", path)
		}
	}
	if got := locs[testBaseURL+"/courses/manajemen-risiko"]; got != "2026-12-20" {
		t.Errorf("course lastmod = %q, want 2026-12-20", got)
	}
	if len(locs) != len(staticSitemapPaths)+1 {
		t.Errorf("sitemap has %d URLs, want %d: %v", len(locs), len(staticSitemapPaths)+1, locs)
	}

	head := serve(router, http.MethodHead, "/sitemap.xml")
	if head.Code != http.StatusOK || head.Body.Len() != 0 {
		t.Errorf("HEAD /sitemap.xml = %d with %d bytes, want 200 without a body", head.Code, head.Body.Len())
	}
	if provider.calls != 1 {
		t.Errorf("courses loaded %d times for GET and HEAD, want 1", provider.calls)
	}

	if rec := serve(NewRouter(Dependencies{}), http.MethodGet, "http://evil.example/sitemap.xml"); rec.Code != http.StatusNotFound {
		t.Errorf("sitemap without a base URL = %d, want 404", rec.Code)
	}
}

func TestSitemapXMLWhenCoursesFail(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		provider := &stubSitemapCourses{err: errors.New("db down")}
		h := handleSitemapXML(testBaseURL, provider)
		fixed := len(staticSitemapPaths)
		check := func(step string, wantURLs, wantCalls int, wantCache string) {
			t.Helper()
			rec := serve(h, http.MethodGet, "/sitemap.xml")
			if got := len(sitemapLocs(t, rec)); got != wantURLs {
				t.Errorf("%s: %d URLs, want %d", step, got, wantURLs)
			}
			if provider.calls != wantCalls {
				t.Errorf("%s: courses loaded %d times, want %d", step, provider.calls, wantCalls)
			}
			if got := rec.Header().Get("Cache-Control"); got != wantCache {
				t.Errorf("%s: Cache-Control = %q, want %q", step, got, wantCache)
			}
		}
		check("first failure", fixed, 1, "no-store")
		check("right after a failure", fixed, 1, "no-store")

		provider.items, provider.err = []SitemapCourse{{Slug: "kursus", UpdatedAt: time.Now()}}, nil
		time.Sleep(sitemapRetryAfter)
		check("after recovery", fixed+1, 2, "public, max-age=600")

		provider.items, provider.err = nil, errors.New("db down")
		time.Sleep(sitemapCacheTTL)
		check("failure after success", fixed+1, 3, "no-store")

		// A course withdrawn during a long outage must not stay listed.
		time.Sleep(sitemapMaxStale)
		check("long outage", fixed, 4, "no-store")
	})
}

type slowSitemapCourses struct{ calls atomic.Int32 }

func (s *slowSitemapCourses) ListPublicSitemapCourses(ctx context.Context) ([]SitemapCourse, error) {
	s.calls.Add(1)
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(time.Second):
		return []SitemapCourse{{Slug: "kursus", UpdatedAt: time.Now()}}, nil
	}
}

// A burst runs one query, and the first client leaving does not spoil the
// result for everyone else.
func TestSitemapXMLBurstLoadsOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		provider := &slowSitemapCourses{}
		h := handleSitemapXML(testBaseURL, provider)
		gone, leave := context.WithCancel(t.Context())
		go h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil).WithContext(gone))
		time.Sleep(time.Millisecond)
		leave()

		recs := make([]*httptest.ResponseRecorder, 50)
		var wg sync.WaitGroup
		for i := range recs {
			wg.Go(func() { recs[i] = serve(h, http.MethodGet, "/sitemap.xml") })
		}
		wg.Wait()
		for _, rec := range recs {
			if got := len(sitemapLocs(t, rec)); got != len(staticSitemapPaths)+1 {
				t.Fatalf("burst response has %d URLs, want the course too", got)
			}
		}
		if got := provider.calls.Load(); got != 1 {
			t.Errorf("courses loaded %d times, want 1", got)
		}
	})
}

func TestXRobotsTagHeader(t *testing.T) {
	router := NewRouter(Dependencies{BaseURL: testBaseURL})
	for path, want := range map[string]string{
		"/":               "",
		"/about":          "",
		"/healthz":        "noindex, nofollow, noarchive",
		"/api/v1/health":  "noindex, nofollow, noarchive",
		"/verify":         "noindex, nofollow, noarchive",
		"/verify/a-token": "noindex, nofollow, noarchive",
	} {
		if got := serve(router, http.MethodGet, path).Header().Get("X-Robots-Tag"); got != want {
			t.Errorf("%s X-Robots-Tag = %q, want %q", path, got, want)
		}
	}
}

func TestPublicPagesAreIndexable(t *testing.T) {
	router := NewRouter(Dependencies{BaseURL: testBaseURL})
	seen := map[string]string{}
	// /courses belongs to internal/course and is covered there.
	for _, path := range []string{"/", "/schedules", "/about", "/gallery", "/contact"} {
		body := serve(router, http.MethodGet, path+"?utm_source=wa").Body.String()
		for _, want := range []string{
			indexMeta,
			fmt.Sprintf(`<link rel="canonical" href="%s%s">`, testBaseURL, path),
			fmt.Sprintf(`<meta property="og:url" content="%s%s">`, testBaseURL, path),
			`<meta property="og:locale" content="id_ID">`,
			`<meta name="twitter:title" content="`,
			`<meta property="og:image" content="` + testBaseURL + `/static/img/og-default.jpg?v=`,
			`<meta property="og:image:type" content="image/jpeg">`,
			`<meta property="og:image:width" content="1200">`,
			`<meta property="og:image:height" content="630">`,
			`<meta property="og:image:alt" content="INPARTNER LMS | PT Inpartner Optima Integra">`,
			`<meta name="twitter:image" content="` + testBaseURL + `/static/img/og-default.jpg?v=`,
			`<meta name="twitter:image:alt" content="INPARTNER LMS | PT Inpartner Optima Integra">`,
			jsonLDOpen,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("GET %s missing %q", path, want)
			}
		}
		_, rest, _ := strings.Cut(body, `<meta name="description" content="`)
		desc, _, _ := strings.Cut(rest, `"`)
		if other, dup := seen[desc]; dup || desc == "" {
			t.Errorf("%s description %q is empty or shared with %q", path, desc, other)
		}
		seen[desc] = path
		if !strings.Contains(body, `<meta property="og:description" content="`+desc+`">`) {
			t.Errorf("%s og:description differs from its description", path)
		}
	}
}

// A page that sets no metadata must never be indexable, and must not repeat its
// own address: for certificate verification that address holds the token.
func TestOtherPagesAreNoIndexByDefault(t *testing.T) {
	learner := &Principal{UserID: 9, FullName: "Peserta Uji", Status: "active", Category: "internal", Roles: []string{RoleLearner}}
	router := NewRouter(Dependencies{
		BaseURL:           testBaseURL,
		SessionCookieName: "s",
		SessionResolver:   stubSessionResolver{principal: learner},
		RegisterRoutes: func(r chi.Router) {
			r.Get("/verify/{token}", func(w http.ResponseWriter, r *http.Request) {
				Render(w, r, http.StatusOK, CatalogLayout("Hasil Verifikasi Sertifikat"))
			})
			r.Get("/login", func(w http.ResponseWriter, r *http.Request) {
				Render(w, r, http.StatusOK, AuthLayout("Masuk"))
			})
			r.Get("/rusak", func(w http.ResponseWriter, r *http.Request) {
				Render(w, r, http.StatusInternalServerError, ErrorPage("500: Kesalahan Sistem", "Gagal.", "/"))
			})
		},
	})
	session := &http.Cookie{Name: "s", Value: "tok"}
	for _, tc := range []struct {
		path    string
		cookies []*http.Cookie
	}{
		{"/verify/rahasia-token", nil},
		{"/login", nil},
		{"/rusak", nil},
		{"/tidak-ada", nil},
		{"/dashboard", []*http.Cookie{session}},
		{"/about", []*http.Cookie{session}},
	} {
		body := serve(router, http.MethodGet, tc.path, tc.cookies...).Body.String()
		if !strings.Contains(body, noIndexMeta) {
			t.Errorf("%s is not noindex", tc.path)
		}
		head, _, _ := strings.Cut(body, "</head>")
		for _, banned := range []string{canonicalTag, jsonLDOpen, "rahasia-token"} {
			if strings.Contains(head, banned) {
				t.Errorf("%s head must not contain %q", tc.path, banned)
			}
		}
	}
}

func TestTruncateMetaDescription(t *testing.T) {
	for _, tc := range []struct {
		in   string
		max  int
		want string
	}{
		{"", 20, ""},
		{"  Halo   dunia\nini   tes  ", 50, "Halo dunia ini tes"},
		{"tepat dua puluh huruf", 21, "tepat dua puluh huruf"},
		{"Pelatihan manajemen risiko praktis", 24, "Pelatihan manajemen..."},
		{"Pelatihan manajemen risiko", 22, "Pelatihan manajemen..."},
		{"Pelatihan dasar, lanjutan", 19, "Pelatihan dasar..."},
		{strings.Repeat("é", 30), 10, strings.Repeat("é", 7) + "..."},
	} {
		got := TruncateMetaDescription(tc.in, tc.max)
		if got != tc.want || len([]rune(got)) > tc.max {
			t.Errorf("TruncateMetaDescription(%q, %d) = %q, want %q", tc.in, tc.max, got, tc.want)
		}
	}
}

func TestJSONLDEscapesMarkup(t *testing.T) {
	const name = `</script><script>alert(1)</script>`
	ctx := WithPageMeta(t.Context(), PageMeta{CanonicalPath: "/x", JSONLD: []any{map[string]any{"name": name}}})
	var buf bytes.Buffer
	if err := jsonLDScripts().Render(ctx, &buf); err != nil {
		t.Fatal(err)
	}
	raw := strings.TrimSuffix(strings.TrimPrefix(buf.String(), jsonLDOpen), "</script>")
	if strings.Contains(raw, "<") {
		t.Fatalf("value broke out of the JSON-LD block: %s", buf.String())
	}
	var got map[string]string
	if err := json.Unmarshal([]byte(raw), &got); err != nil || got["name"] != name {
		t.Errorf("JSON-LD does not round-trip: %v %v", got, err)
	}
}

// The structured data repeats contact details that live in the templates; this
// fails when only one of them is updated.
func TestOrganizationJSONLDMatchesContactPage(t *testing.T) {
	page := serve(NewRouter(Dependencies{BaseURL: testBaseURL}), http.MethodGet, "/contact").Body.String()
	_, visible, _ := strings.Cut(page, "</head>")
	org := OrganizationJSONLD(WithBaseURL(t.Context(), testBaseURL))

	want := append([]string{
		org["email"].(string),
		"tel:" + strings.ReplaceAll(org["telephone"].(string), "-", ""),
	}, org["sameAs"].([]string)...)
	for _, a := range org["address"].([]map[string]any) {
		want = append(want, a["streetAddress"].(string), a["addressLocality"].(string))
	}
	for _, w := range want {
		if !strings.Contains(visible, w) {
			t.Errorf("%q is in the structured data but not on the contact page", w)
		}
	}
}

func TestGoogleSiteVerificationOnlyOnHomepage(t *testing.T) {
	const name = `name="google-site-verification"`
	h := NewRouter(Dependencies{BaseURL: testBaseURL, GoogleSiteVerification: `kode"uji`})
	if body := serve(h, http.MethodGet, "/").Body.String(); !strings.Contains(body, `<meta name="google-site-verification" content="kode&#34;uji">`) {
		t.Error("homepage lacks the escaped verification token")
	}
	if strings.Contains(serve(h, http.MethodGet, "/about").Body.String(), name) {
		t.Error("the token is only needed on the homepage")
	}
	if strings.Contains(serve(NewRouter(Dependencies{BaseURL: testBaseURL}), http.MethodGet, "/").Body.String(), name) {
		t.Error("an unset token must not leave an empty tag")
	}
}

func TestHomepageNamesTheSite(t *testing.T) {
	body := serve(NewRouter(Dependencies{BaseURL: testBaseURL}), http.MethodGet, "/").Body.String()
	_, rest, _ := strings.Cut(body, jsonLDOpen)
	raw, _, _ := strings.Cut(rest, "</script>")
	var site struct {
		Type string `json:"@type"`
		Name string `json:"name"`
		URL  string `json:"url"`
	}
	if err := json.Unmarshal([]byte(raw), &site); err != nil {
		t.Fatal(err)
	}
	if site.Type != "WebSite" || site.Name == "" || site.URL != testBaseURL+"/" {
		t.Errorf("first homepage JSON-LD = %s", raw)
	}
}

func TestRootIcons(t *testing.T) {
	h := NewRouter(Dependencies{})
	for path, magic := range map[string]string{"/favicon.ico": "\x00\x00\x01\x00", "/apple-touch-icon.png": "\x89PNG"} {
		rec := serve(h, http.MethodGet, path)
		if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Body.String(), magic) || !strings.HasPrefix(rec.Header().Get("Content-Type"), "image/") {
			t.Errorf("GET %s = %d %s", path, rec.Code, rec.Header().Get("Content-Type"))
		}
		if rec := serve(h, http.MethodHead, path); rec.Code != http.StatusOK {
			t.Errorf("HEAD %s = %d", path, rec.Code)
		}
	}
}

func TestTrailingSlashRedirects(t *testing.T) {
	h := NewRouter(Dependencies{})
	for path, want := range map[string]string{
		"/courses/":            "/courses",
		"/about/?utm_source=x": "/about?utm_source=x",
		"/courses/excel-101/":  "/courses/excel-101",
	} {
		rec := serve(h, http.MethodGet, path)
		if rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != want {
			t.Errorf("GET %s = %d %q, want 301 %q", path, rec.Code, rec.Header().Get("Location"), want)
		}
	}
	// None of these may leave the site or hide a missing page.
	for _, path := range []string{"//evil.test/", "/%5Cevil.test/", "/courses//evil.test/", "/courses/..%2F/", "/tidak-ada/", "/courses//"} {
		if rec := serve(h, http.MethodGet, path); rec.Code != http.StatusNotFound || rec.Header().Get("Location") != "" {
			t.Errorf("GET %s = %d %q, want 404", path, rec.Code, rec.Header().Get("Location"))
		}
	}
	if rec := serve(h, http.MethodPost, "/courses/"); rec.Code == http.StatusMovedPermanently {
		t.Error("a POST must not be redirected")
	}
}
