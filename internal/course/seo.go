package course

import (
	"context"
	"strings"
	"time"

	"inpartner-lms/internal/web"
)

const (
	maxMetaDescription = 155
	// demoSlugPrefix marks sample courses. They stay visible on the site but
	// must not be offered in search results as if they were real.
	demoSlugPrefix = "demo-"
)

// catalogPageMeta describes the public catalog. Searches, filters, sort orders
// and later pages repeat the same courses, so only the plain catalog is
// indexed.
func catalogPageMeta(ctx context.Context, f CatalogFilter) web.PageMeta {
	return web.PageMeta{
		CanonicalPath: "/courses",
		Description:   "Jelajahi katalog kursus dan pelatihan terstruktur dari " + web.BrandingFromContext(ctx).OrgName + " untuk meningkatkan kompetensi profesional.",
		NoIndex: f.Search != "" || f.Topic != "" || f.Audience != "" || f.Sort != "recommended" ||
			f.Page > 1 || f.Cursor != "" || f.CardsOnly,
		JSONLD: []any{web.BreadcrumbJSONLD(ctx, web.BreadcrumbItem{Name: "Katalog Kursus", Path: "/courses"})},
	}
}

// coursePageMeta describes a course page. An internal course gets no metadata,
// which keeps it noindex and its details out of the page head.
func coursePageMeta(ctx context.Context, c Course, schedules []CatalogSchedulePreview) web.PageMeta {
	if c.Audience == web.AudienceInternalOnly {
		return web.PageMeta{}
	}

	path := "/courses/" + c.Slug
	org := web.BrandingFromContext(ctx).OrgName
	desc := web.TruncateMetaDescription(c.Summary, maxMetaDescription)
	if desc == "" {
		desc = web.TruncateMetaDescription(c.Description, maxMetaDescription)
	}
	if desc == "" {
		desc = web.TruncateMetaDescription("Kursus "+c.Title+" dari "+org+".", maxMetaDescription)
	}

	provider := map[string]any{"@type": "Organization", "name": org}
	course := map[string]any{
		"@context":    "https://schema.org",
		"@type":       "Course",
		"name":        c.Title,
		"description": desc,
		"courseCode":  c.Code,
		"inLanguage":  "id",
		"provider":    provider,
	}
	if u := web.AbsoluteURL(ctx, path); u != "" {
		course["url"] = u
		provider["url"] = web.AbsoluteURL(ctx, "/")
	}

	var image, imageAlt string
	if c.ThumbnailStorageKey != "" {
		// The original can be 2 MiB, too large for link previews.
		image = web.AbsoluteURL(ctx, ThumbnailURL(c.ID, c.ThumbnailStorageKey, 1200))
		imageAlt = c.Title
	}
	if image != "" {
		course["image"] = image
	}

	instances := make([]map[string]any, 0, len(schedules))
	for _, s := range schedules {
		instances = append(instances, map[string]any{
			"@type":      "CourseInstance",
			"name":       s.Title,
			"courseMode": schemaCourseMode(s.DeliveryMode),
			"startDate":  s.StartsAt.UTC().Format(time.RFC3339),
			"endDate":    s.EndsAt.UTC().Format(time.RFC3339),
		})
	}
	if len(instances) > 0 {
		course["hasCourseInstance"] = instances
	}

	return web.PageMeta{
		CanonicalPath: path,
		Description:   desc,
		NoIndex:       strings.HasPrefix(c.Slug, demoSlugPrefix),
		OGImageURL:    image,
		OGImageAlt:    imageAlt,
		JSONLD: []any{course, web.BreadcrumbJSONLD(ctx,
			web.BreadcrumbItem{Name: "Katalog Kursus", Path: "/courses"},
			web.BreadcrumbItem{Name: c.Title, Path: path},
		)},
	}
}

// schemaCourseMode maps training_schedules.delivery_mode to the courseMode
// values search engines document.
func schemaCourseMode(deliveryMode string) string {
	switch deliveryMode {
	case "online":
		return "Online"
	case "hybrid":
		return "Blended"
	default:
		return "Onsite"
	}
}
