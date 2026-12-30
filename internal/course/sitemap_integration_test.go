package course

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"inpartner-lms/internal/database"
	"inpartner-lms/internal/testdb"
)

// The sitemap is public: a slug of an internal, draft or archived course in it
// would tell everyone that the course exists.
func TestListPublicSitemapCoursesOnlyListsPublicPublished(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := database.Connect(ctx, testdb.URL(t))
	if err != nil {
		t.Fatalf("connect test database: %v", err)
	}
	defer pool.Close()

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	var userID int64
	if err := pool.QueryRow(ctx, `INSERT INTO users (email, password_hash, full_name, category, status, organization_name)
		VALUES ($1, 'test-hash', 'Admin Uji', 'internal', 'active', 'PT Uji') RETURNING id`, "map_"+suffix+"@example.test").Scan(&userID); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	defer func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer ccancel()
		_, _ = pool.Exec(cctx, `DELETE FROM courses WHERE created_by = $1`, userID)
		_, _ = pool.Exec(cctx, `DELETE FROM users WHERE id = $1`, userID)
	}()
	for i, c := range []struct{ name, status, audience string }{
		{"publik", "published", "all"},
		{"internal", "published", "internal_only"},
		{"draf", "draft", "all"},
		{"arsip", "archived", "all"},
		{"demo-publik", "published", "all"},
	} {
		if _, err := pool.Exec(ctx, `INSERT INTO courses (code, slug, title, status, audience, created_by)
			VALUES ($1, $2, 'Kursus Uji', $3, $4, $5)`, fmt.Sprintf("MAP%d%s", i, suffix), c.name+"-"+suffix, c.status, c.audience, userID); err != nil {
			t.Fatalf("insert %s course: %v", c.name, err)
		}
	}

	courses, err := NewService(pool, nil).ListPublicSitemapCourses(ctx)
	if err != nil {
		t.Fatalf("ListPublicSitemapCourses: %v", err)
	}
	var got []string
	for _, c := range courses {
		if strings.HasSuffix(c.Slug, suffix) {
			got = append(got, c.Slug)
			if time.Since(c.UpdatedAt).Abs() > time.Hour {
				t.Errorf("%s updated_at = %v, want about now", c.Slug, c.UpdatedAt)
			}
		}
	}
	if len(got) != 1 || got[0] != "publik-"+suffix {
		t.Errorf("sitemap lists %v, want only the public published course", got)
	}
}
