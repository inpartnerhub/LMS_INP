package course

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"inpartner-lms/internal/database"
	"inpartner-lms/internal/testdb"

	"github.com/jackc/pgx/v5/pgxpool"
)

// newAdminCourse creates a course minimum of 80 owned by a learning admin.
func newAdminCourse(t *testing.T) (ctx context.Context, pool *pgxpool.Pool, svc *Service, adminID, courseID int64, in SaveInput) {
	t.Helper()
	dbURL := testdb.URL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	pool, err := database.Connect(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)
	tag := fmt.Sprintf("adm%d", time.Now().UnixNano())
	if err := pool.QueryRow(ctx, `INSERT INTO users (email, password_hash, full_name, category, status, organization_name)
		VALUES ($1 || '@example.test', 'x', 'Admin Uji', 'internal', 'active', 'PT Uji') RETURNING id`, tag).Scan(&adminID); err != nil {
		t.Fatalf("insert admin: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO user_roles (user_id, role_id) SELECT $1, id FROM roles WHERE code = 'learning_admin'`, adminID); err != nil {
		t.Fatalf("assign role: %v", err)
	}
	in = validCourseInput()
	in.Code, in.Slug = strings.ToUpper(tag), tag
	in.RequireAssessments, in.MinAssessmentScoreStr = true, "80"
	svc = NewService(pool, nil)
	courseID, err = svc.Create(ctx, adminID, in, "")
	if err != nil {
		t.Fatalf("create course: %v", err)
	}
	t.Cleanup(func() {
		c := context.Background()
		_, _ = pool.Exec(c, `DELETE FROM assessments WHERE course_id = $1`, courseID)
		_, _ = pool.Exec(c, `DELETE FROM courses WHERE id = $1`, courseID)
		_, _ = pool.Exec(c, `DELETE FROM users WHERE id = $1`, adminID)
	})
	return ctx, pool, svc, adminID, courseID, in
}

func TestWarnsWhenCourseMinimumIsAbovePassingScores(t *testing.T) {
	ctx, pool, svc, _, courseID, _ := newAdminCourse(t)
	quiz := func(passing int, required, published bool) {
		t.Helper()
		if _, err := pool.Exec(ctx, `INSERT INTO assessments (course_id, title, is_required, time_limit_minutes, max_attempts, passing_score, is_published)
			VALUES ($1, 'Kuis', $2, 30, 1, $3, $4)`, courseID, required, passing, published); err != nil {
			t.Fatalf("insert quiz: %v", err)
		}
	}
	warned := func() bool {
		t.Helper()
		c, err := svc.GetByID(ctx, courseID)
		if err != nil {
			t.Fatalf("get course: %v", err)
		}
		warnings, err := svc.CompletionPolicyWarnings(ctx, c)
		if err != nil {
			t.Fatalf("warnings: %v", err)
		}
		return strings.Contains(strings.Join(warnings, " "), "Nilai minimum kursus (80)")
	}

	quiz(10, false, true) // optional and draft quizzes do not count
	quiz(10, true, false)
	if warned() {
		t.Error("warned without any required published quiz")
	}
	quiz(70, true, true)
	if !warned() {
		t.Error("no warning although a learner can pass at 70 and miss the minimum of 80")
	}
	quiz(90, true, true) // average is now exactly 80
	if warned() {
		t.Error("warned although passing every quiz reaches the minimum")
	}
}
