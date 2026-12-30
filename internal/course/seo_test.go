package course

import (
	"bytes"
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/a-h/templ"

	"inpartner-lms/internal/web"
)

const seoBaseURL = "https://lms.example.test"

func renderWithMeta(t *testing.T, ctx context.Context, meta web.PageMeta, page templ.Component) string {
	t.Helper()
	var buf bytes.Buffer
	if err := page.Render(web.WithPageMeta(ctx, meta), &buf); err != nil {
		t.Fatal(err)
	}
	head, _, _ := strings.Cut(buf.String(), "</head>")
	return head
}

func TestCatalogPageMeta(t *testing.T) {
	ctx := web.WithBaseURL(t.Context(), seoBaseURL)
	for query, indexed := range map[string]bool{
		"":                          true,
		"utm_source=wa":             true,
		"page=1&sort=recommended":   true,
		"sort=ngawur":               true,
		"q=risiko":                  false,
		"topic=MEAL":                false,
		"audience=public":           false,
		"sort=title_asc":            false,
		"page=2":                    false,
		"after=abc":                 false,
		"partial=cards":             false,
		"q=risiko&utm_source=email": false,
	} {
		q, err := url.ParseQuery(query)
		if err != nil {
			t.Fatal(err)
		}
		filter, _ := parseCatalogRequest(q, "")
		head := renderWithMeta(t, ctx, catalogPageMeta(ctx, filter), CatalogPage(CatalogVM{Filter: filter, Page: filter.Page, PageSize: catalogPageSize}))

		robots, canonical := `content="noindex, follow"`, false
		if indexed {
			robots, canonical = `content="index, follow"`, true
		}
		if !strings.Contains(head, `<meta name="robots" `+robots) {
			t.Errorf("?%s: want robots %s", query, robots)
		}
		if got := strings.Contains(head, `<link rel="canonical" href="`+seoBaseURL+`/courses">`); got != canonical {
			t.Errorf("?%s: canonical present = %v, want %v", query, got, canonical)
		}
		// Scrapers follow og:url, so a filtered catalog must not claim to be
		// the plain one.
		if got := strings.Contains(head, `property="og:url"`); got != indexed {
			t.Errorf("?%s: og:url present = %v, want %v", query, got, indexed)
		}
		if got := strings.Contains(head, "application/ld+json"); got != indexed {
			t.Errorf("?%s: JSON-LD present = %v, want %v", query, got, indexed)
		}
	}
}

func TestCoursePageMeta(t *testing.T) {
	ctx := web.WithBaseURL(t.Context(), seoBaseURL)
	start := time.Date(2027, 1, 10, 9, 0, 0, 0, time.FixedZone("WIB", 7*3600))
	c := Course{
		ID: 7, Code: "RISK-01", Slug: "manajemen-risiko", Title: "Manajemen Risiko", Audience: "all",
		Summary: strings.Repeat("Belajar mengelola risiko proyek. ", 10), ThumbnailStorageKey: "thumbnails/abc.w1600.jpg",
	}
	schedules := []CatalogSchedulePreview{
		{Title: "A", DeliveryMode: "online", StartsAt: start, EndsAt: start.Add(2 * time.Hour)},
		{Title: "B", DeliveryMode: "hybrid", StartsAt: start, EndsAt: start.Add(2 * time.Hour)},
		{Title: "C", DeliveryMode: "onsite", StartsAt: start, EndsAt: start.Add(2 * time.Hour)},
	}
	meta := coursePageMeta(ctx, c, schedules)
	if n := len([]rune(meta.Description)); n == 0 || n > maxMetaDescription {
		t.Errorf("description has %d characters, want 1 to %d", n, maxMetaDescription)
	}

	head := renderWithMeta(t, ctx, meta, CatalogDetailPage(DetailVM{Course: c, Schedules: schedules}))
	image := seoBaseURL + ThumbnailURL(7, c.ThumbnailStorageKey, 1200)
	for _, want := range []string{
		`<meta name="robots" content="index, follow">`,
		`<link rel="canonical" href="` + seoBaseURL + `/courses/manajemen-risiko">`,
		`<meta property="og:image" content="` + templ.EscapeString(image) + `">`,
		`<meta property="og:image:alt" content="Manajemen Risiko">`,
		`<meta name="twitter:image:alt" content="Manajemen Risiko">`,
	} {
		if !strings.Contains(head, want) {
			t.Errorf("course page missing %q", want)
		}
	}
	if strings.Contains(head, `property="og:image:width"`) {
		t.Error("course page with custom thumbnail must not claim default og:image:width")
	}

	raw, err := json.Marshal(meta.JSONLD[0])
	if err != nil {
		t.Fatal(err)
	}
	var ld struct {
		Type              string `json:"@type"`
		Name, URL, Image  string
		HasCourseInstance []struct{ Name, CourseMode, StartDate, EndDate string }
	}
	if err := json.Unmarshal(raw, &ld); err != nil {
		t.Fatal(err)
	}
	if ld.Type != "Course" || ld.Name != c.Title || ld.URL != seoBaseURL+"/courses/manajemen-risiko" || ld.Image != image {
		t.Errorf("course JSON-LD = %s", raw)
	}
	if len(ld.HasCourseInstance) != 3 {
		t.Fatalf("course instances = %d, want 3", len(ld.HasCourseInstance))
	}
	for i, mode := range []string{"Online", "Blended", "Onsite"} {
		got := ld.HasCourseInstance[i]
		if got.CourseMode != mode || got.StartDate != "2027-01-10T02:00:00Z" || got.EndDate != "2027-01-10T04:00:00Z" {
			t.Errorf("instance %d = %+v, want mode %s at 02:00Z to 04:00Z", i, got, mode)
		}
	}
}

func TestCoursePageMetaFallbacks(t *testing.T) {
	ctx := web.WithBaseURL(t.Context(), seoBaseURL)
	c := Course{Slug: "k", Title: "Kursus K", Audience: "all", Description: "Isi lengkap."}
	meta := coursePageMeta(ctx, c, nil)
	if meta.Description != "Isi lengkap." {
		t.Errorf("without a summary the description = %q", meta.Description)
	}
	if head := renderWithMeta(t, ctx, meta, CatalogDetailPage(DetailVM{Course: c})); !strings.Contains(head, `<meta property="og:image" content="`+seoBaseURL+`/static/img/og-default.jpg`) {
		t.Error("a course without a thumbnail must use the site image")
	}
	c.Description = ""
	if got := coursePageMeta(ctx, c, nil).Description; !strings.Contains(got, "Kursus K") {
		t.Errorf("without any text the description = %q, want the title in it", got)
	}
}

func TestInternalCourseStaysOutOfSearch(t *testing.T) {
	ctx := web.WithBaseURL(t.Context(), seoBaseURL)
	c := Course{Slug: "rahasia", Title: "Kursus Internal", Summary: "Ringkasan rahasia", Audience: web.AudienceInternalOnly}
	head := renderWithMeta(t, ctx, coursePageMeta(ctx, c, nil), CatalogDetailPage(DetailVM{Course: c}))
	if !strings.Contains(head, `<meta name="robots" content="noindex, nofollow">`) {
		t.Error("internal course is not noindex")
	}
	for _, banned := range []string{"application/ld+json", "canonical", "Ringkasan rahasia", "/courses/rahasia"} {
		if strings.Contains(head, banned) {
			t.Errorf("internal course head contains %q", banned)
		}
	}
}

// Sample courses are shown on the site but must not reach search results. A
// real course that merely mentions "demo" is not affected.
func TestDemoCourseStaysOutOfSearch(t *testing.T) {
	ctx := web.WithBaseURL(t.Context(), seoBaseURL)
	for slug, robots := range map[string]string{
		"demo-excel":  "noindex, follow",
		"excel-demo":  "index, follow",
		"demografi":   "index, follow",
		"excel-dasar": "index, follow",
	} {
		c := Course{Slug: slug, Title: "Excel", Summary: "Ringkasan", Audience: "all"}
		head := renderWithMeta(t, ctx, coursePageMeta(ctx, c, nil), CatalogDetailPage(DetailVM{Course: c}))
		if !strings.Contains(head, `<meta name="robots" content="`+robots+`">`) {
			t.Errorf("%s: want robots %q", slug, robots)
		}
		if got, want := strings.Contains(head, "application/ld+json"), robots == "index, follow"; got != want {
			t.Errorf("%s: JSON-LD present = %v, want %v", slug, got, want)
		}
	}
}
