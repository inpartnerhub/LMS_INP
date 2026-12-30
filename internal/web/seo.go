package web

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/a-h/templ"
)

type pageMetaContextKey struct{}

// PageMeta carries the SEO metadata of one public page, rendered by siteHead.
//
// Indexing is opt-in: only a page that sets CanonicalPath may appear in search
// results. Every other page (login, errors, certificate verification, the
// signed-in workspace) is noindex without having to say so.
type PageMeta struct {
	// CanonicalPath is the root-relative path of the page, without a query.
	CanonicalPath string
	// Description falls back to a site-wide sentence when empty.
	Description string
	// OGTitle overrides the social preview title, which is the browser tab
	// title otherwise.
	OGTitle string
	// OGImageURL is absolute and falls back to the site image when empty.
	OGImageURL string
	// OGImageAlt describes the social preview image for accessibility and cards.
	OGImageAlt string
	// NoIndex keeps a public page out of search results while its links are
	// still followed, e.g. a filtered catalog.
	NoIndex bool
	JSONLD  []any
	// GoogleSiteVerification is the Search Console ownership token. Google
	// only looks for it on the homepage.
	GoogleSiteVerification string
}

// BreadcrumbItem represents one step in a schema.org BreadcrumbList.
type BreadcrumbItem struct {
	Name string
	Path string
}

// OrganizationJSONLD builds the EducationalOrganization structured data object
// from the configured branding and public contact details shown in the footer.
func OrganizationJSONLD(ctx context.Context) map[string]any {
	b := BrandingFromContext(ctx)
	org := map[string]any{
		"@context":  "https://schema.org",
		"@type":     "EducationalOrganization",
		"name":      b.OrgName,
		"telephone": "+62-859-3454-8202",
		"email":     "corporatesecretary@inpartner.id",
		"address": []map[string]any{
			{
				"@type":           "PostalAddress",
				"streetAddress":   "Pakuwon Tower lantai 10, Jl. Raya Casablanca Kav. 88",
				"addressLocality": "Jakarta Selatan",
				"addressCountry":  "ID",
			},
			{
				"@type":           "PostalAddress",
				"streetAddress":   "Jl. Jemur Sari V No. 10",
				"addressLocality": "Surabaya",
				"addressCountry":  "ID",
			},
		},
		"sameAs": []string{
			"https://www.instagram.com/inpartnerconsulting",
			"https://www.tiktok.com/@inpartnerconsulting",
			"https://www.linkedin.com/company/inpartner/",
			"https://www.facebook.com/profile.php?id=100092037564577",
		},
	}
	if home := AbsoluteURL(ctx, "/"); home != "" {
		org["url"] = home
	}
	if logo := AbsoluteAssetURL(ctx, "/static/img/logo-mark.svg"); strings.HasPrefix(logo, "http") {
		org["logo"] = logo
	}
	return org
}

// WebSiteJSONLD tells search engines which site name to show above results.
// It belongs on the homepage only.
func WebSiteJSONLD(ctx context.Context) map[string]any {
	site := map[string]any{
		"@context":   "https://schema.org",
		"@type":      "WebSite",
		"name":       BrandingFromContext(ctx).AppName,
		"inLanguage": "id",
	}
	if home := AbsoluteURL(ctx, "/"); home != "" {
		site["url"] = home
	}
	return site
}

// BreadcrumbJSONLD builds a schema.org BreadcrumbList that starts at the
// home page.
func BreadcrumbJSONLD(ctx context.Context, items ...BreadcrumbItem) map[string]any {
	items = append([]BreadcrumbItem{{Name: "Beranda", Path: "/"}}, items...)
	list := make([]map[string]any, 0, len(items))
	for i, item := range items {
		entry := map[string]any{
			"@type":    "ListItem",
			"position": i + 1,
			"name":     item.Name,
		}
		if u := AbsoluteURL(ctx, item.Path); u != "" {
			entry["item"] = u
		}
		list = append(list, entry)
	}
	return map[string]any{
		"@context":        "https://schema.org",
		"@type":           "BreadcrumbList",
		"itemListElement": list,
	}
}

// jsonLDScripts emits one <script type="application/ld+json"> block per
// PageMeta.JSONLD entry, on indexable pages only. encoding/json escapes <, >
// and & so a value can never break out of the script element.
func jsonLDScripts() templ.Component {
	return templ.ComponentFunc(func(ctx context.Context, w io.Writer) error {
		if !isIndexable(ctx) {
			return nil
		}
		for _, item := range PageMetaFromContext(ctx).JSONLD {
			encoded, err := json.Marshal(item)
			if err != nil {
				return fmt.Errorf("marshal json-ld: %w", err)
			}
			if _, err := fmt.Fprintf(w, `<script type="application/ld+json">%s</script>`, encoded); err != nil {
				return err
			}
		}
		return nil
	})
}

// WithPageMeta attaches page-level SEO metadata to ctx.
func WithPageMeta(ctx context.Context, meta PageMeta) context.Context {
	return context.WithValue(ctx, pageMetaContextKey{}, meta)
}

// SetRequestPageMeta returns a shallow copy of r carrying meta in its context.
func SetRequestPageMeta(r *http.Request, meta PageMeta) *http.Request {
	return r.WithContext(WithPageMeta(r.Context(), meta))
}

// PageMetaFromContext returns per-page SEO metadata from ctx, or the zero value.
func PageMetaFromContext(ctx context.Context) PageMeta {
	meta, _ := ctx.Value(pageMetaContextKey{}).(PageMeta)
	return meta
}

// AbsoluteURL joins the configured APP_BASE_URL with a root-relative path.
// It never trusts the Host header; without a base URL it returns "".
func AbsoluteURL(ctx context.Context, path string) string {
	base := BaseURLFromContext(ctx)
	if base == "" {
		return ""
	}
	return base + path
}

// TruncateMetaDescription collapses whitespace and shortens s to at most
// maxRunes characters, on a word boundary when there is one nearby.
func TruncateMetaDescription(s string, maxRunes int) string {
	runes := []rune(strings.Join(strings.Fields(s), " "))
	if len(runes) <= maxRunes {
		return string(runes)
	}
	const ellipsis = "..."
	limit := maxRunes - len(ellipsis)
	cut := string(runes[:limit])
	// A cut that already ends on a whole word loses nothing.
	if runes[limit] != ' ' {
		if idx := strings.LastIndexByte(cut, ' '); idx > len(cut)/2 {
			cut = cut[:idx]
		}
	}
	return strings.TrimRight(cut, ".,;:!? ") + ellipsis
}

func resolvedMetaDescription(ctx context.Context) string {
	if d := strings.TrimSpace(PageMetaFromContext(ctx).Description); d != "" {
		return d
	}
	return "Portal pembelajaran " + BrandingFromContext(ctx).OrgName + ": katalog kursus, jadwal pelatihan, asesmen, dan sertifikat digital yang dapat diverifikasi."
}

const (
	defaultOGImagePath   = "/static/img/og-default.jpg"
	defaultOGImageType   = "image/jpeg"
	defaultOGImageWidth  = "1200"
	defaultOGImageHeight = "630"
)

func resolvedOGTitle(ctx context.Context, pageTitle string) string {
	if t := strings.TrimSpace(PageMetaFromContext(ctx).OGTitle); t != "" {
		return t
	}
	return pageTitle + " | " + BrandingFromContext(ctx).AppName
}

func usesDefaultOGImage(ctx context.Context) bool {
	return strings.TrimSpace(PageMetaFromContext(ctx).OGImageURL) == ""
}

func resolvedOGImage(ctx context.Context) string {
	if img := strings.TrimSpace(PageMetaFromContext(ctx).OGImageURL); img != "" {
		return img
	}
	return AbsoluteAssetURL(ctx, defaultOGImagePath)
}

func resolvedOGImageAlt(ctx context.Context, pageTitle string) string {
	if alt := strings.TrimSpace(PageMetaFromContext(ctx).OGImageAlt); alt != "" {
		return alt
	}
	b := BrandingFromContext(ctx)
	if usesDefaultOGImage(ctx) {
		return b.AppName + " | " + b.OrgName
	}
	return pageTitle + " | " + b.AppName
}

// publicPageURL is the absolute address of a public page, or "" for any other
// page. Private paths must stay out of the markup: /verify/{token} holds a
// certificate token.
func publicPageURL(ctx context.Context) string {
	path := PageMetaFromContext(ctx).CanonicalPath
	if path == "" {
		return ""
	}
	return AbsoluteURL(ctx, path)
}

func isIndexable(ctx context.Context) bool {
	meta := PageMetaFromContext(ctx)
	return meta.CanonicalPath != "" && !meta.NoIndex && PrincipalFromContext(ctx) == nil
}

func robotsDirective(ctx context.Context) string {
	switch {
	case isIndexable(ctx):
		return "index, follow"
	case PageMetaFromContext(ctx).CanonicalPath != "" && PrincipalFromContext(ctx) == nil:
		return "noindex, follow"
	default:
		return "noindex, nofollow"
	}
}

// rootIcon serves an embedded icon at the fixed root address that browsers,
// crawlers and messengers request without reading the page.
func rootIcon(assetPath string) http.HandlerFunc {
	static := StaticHandler()
	return func(w http.ResponseWriter, r *http.Request) {
		r2 := r.Clone(r.Context())
		r2.URL.Path = assetPath
		static.ServeHTTP(w, r2)
	}
}

// publicPathWithoutSlash returns the address of a public page that was opened
// with a trailing slash. Only known public pages qualify: trimming any path
// could turn "//host/" into a redirect to another site.
func publicPathWithoutSlash(path string) (string, bool) {
	trimmed, ok := strings.CutSuffix(path, "/")
	if !ok || trimmed == "" {
		return "", false
	}
	if slices.Contains(staticSitemapPaths, trimmed) {
		return trimmed, true
	}
	slug, ok := strings.CutPrefix(trimmed, "/courses/")
	if !ok || slug == "" || strings.Trim(slug, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
		return "", false
	}
	return trimmed, true
}

// SitemapCourse identifies a publicly indexable course for /sitemap.xml.
type SitemapCourse struct {
	Slug      string
	UpdatedAt time.Time
}

// SitemapCourseProvider loads published, non-internal courses without importing
// internal/course from internal/web.
type SitemapCourseProvider interface {
	ListPublicSitemapCourses(ctx context.Context) ([]SitemapCourse, error)
}

type sitemapURLSet struct {
	XMLName xml.Name     `xml:"urlset"`
	Xmlns   string       `xml:"xmlns,attr"`
	URLs    []sitemapURL `xml:"url"`
}

type sitemapURL struct {
	Loc     string `xml:"loc"`
	LastMod string `xml:"lastmod,omitempty"`
}

// robotsDisallow lists the areas crawlers have no use for. Public pages that
// must stay out of search results (/verify, /login, /register) are left out on
// purpose: a crawler that may not open a page never sees its noindex and can
// still list the bare URL.
var robotsDisallow = []string{
	"/admin/",
	"/api/",
	"/dashboard",
	"/instructor/",
	"/learn/",
	"/manage/",
	"/my-",
	"/profile",
}

// robotsAllow reopens the one API path that can carry a certificate token, so
// crawlers can read its noindex header.
const robotsAllow = "/api/v1/certificates/verify/"

func handleRobotsTxt(baseURL string) http.HandlerFunc {
	var b strings.Builder
	b.WriteString("User-agent: *\n")
	b.WriteString("Allow: " + robotsAllow + "\n")
	for _, path := range robotsDisallow {
		b.WriteString("Disallow: " + path + "\n")
	}
	if base := strings.TrimRight(strings.TrimSpace(baseURL), "/"); base != "" {
		b.WriteString("\nSitemap: " + base + "/sitemap.xml\n")
	}
	body := []byte(b.String())

	return func(w http.ResponseWriter, r *http.Request) {
		writeCrawlerFile(w, r, "text/plain; charset=utf-8", "public, max-age=3600", body)
	}
}

var staticSitemapPaths = []string{"/", "/courses", "/schedules", "/about", "/gallery", "/contact"}

const (
	sitemapCacheTTL = 10 * time.Minute
	// sitemapRetryAfter spaces out queries while the database is failing.
	sitemapRetryAfter = 5 * time.Second
	// sitemapMaxStale bounds how long a failing database can keep a course
	// listed that has since been withdrawn or made internal.
	sitemapMaxStale    = time.Hour
	sitemapLoadTimeout = 5 * time.Second
)

func buildSitemap(base string, courses []SitemapCourse) ([]byte, error) {
	urlSet := sitemapURLSet{Xmlns: "http://www.sitemaps.org/schemas/sitemap/0.9"}
	for _, path := range staticSitemapPaths {
		urlSet.URLs = append(urlSet.URLs, sitemapURL{Loc: base + path})
	}
	for _, c := range courses {
		urlSet.URLs = append(urlSet.URLs, sitemapURL{
			Loc:     base + "/courses/" + url.PathEscape(c.Slug),
			LastMod: c.UpdatedAt.UTC().Format(time.DateOnly),
		})
	}
	encoded, err := xml.MarshalIndent(urlSet, "", "  ")
	if err != nil {
		return nil, err
	}
	return append([]byte(xml.Header), append(encoded, '\n')...), nil
}

// sitemapCache keeps the rendered sitemap in memory.
type sitemapCache struct {
	base    string
	courses SitemapCourseProvider

	lock     chan struct{} // capacity 1; guards the fields below
	payload  []byte
	complete bool // payload is fresh and lists the courses
	expires  time.Time
	lastGood []byte
	goodAt   time.Time
}

// get returns the sitemap and whether it is complete. The lock is held while
// loading so that a burst of requests runs one query; the load has its own
// deadline, and a client that disconnects does not abort it for the others.
func (c *sitemapCache) get(ctx context.Context) ([]byte, bool, error) {
	c.lock <- struct{}{}
	defer func() { <-c.lock }()
	if time.Now().Before(c.expires) {
		return c.payload, c.complete, nil
	}

	var items []SitemapCourse
	var loadErr error
	if c.courses != nil {
		loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sitemapLoadTimeout)
		items, loadErr = c.courses.ListPublicSitemapCourses(loadCtx)
		cancel()
	}
	if loadErr != nil {
		slog.Warn("load sitemap courses failed", "error", loadErr)
		if c.lastGood != nil && time.Since(c.goodAt) < sitemapMaxStale {
			c.payload, c.complete, c.expires = c.lastGood, false, time.Now().Add(sitemapRetryAfter)
			return c.payload, false, nil
		}
		items = nil // only the fixed pages
	}
	payload, err := buildSitemap(c.base, items)
	if err != nil {
		return nil, false, err
	}
	if loadErr != nil {
		c.payload, c.complete, c.expires = payload, false, time.Now().Add(sitemapRetryAfter)
		return payload, false, nil
	}
	now := time.Now()
	c.payload, c.complete, c.expires = payload, true, now.Add(sitemapCacheTTL)
	c.lastGood, c.goodAt = payload, now
	return payload, true, nil
}

// handleSitemapXML serves the sitemap from memory. When the courses cannot be
// loaded it serves the last good sitemap for up to sitemapMaxStale, then only
// the fixed pages.
func handleSitemapXML(baseURL string, courses SitemapCourseProvider) http.HandlerFunc {
	cache := &sitemapCache{base: strings.TrimRight(strings.TrimSpace(baseURL), "/"), courses: courses, lock: make(chan struct{}, 1)}
	return func(w http.ResponseWriter, r *http.Request) {
		if cache.base == "" {
			// Sitemap URLs must be absolute, and Host is not trusted.
			http.NotFound(w, r)
			return
		}
		payload, complete, err := cache.get(r.Context())
		if err != nil {
			slog.Error("build sitemap failed", "error", err)
			http.Error(w, "kesalahan sistem", http.StatusInternalServerError)
			return
		}
		cacheControl := "public, max-age=600"
		if !complete {
			cacheControl = "no-store"
		}
		writeCrawlerFile(w, r, "application/xml; charset=utf-8", cacheControl, payload)
	}
}

func writeCrawlerFile(w http.ResponseWriter, r *http.Request, contentType, cacheControl string, body []byte) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", cacheControl)
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}
