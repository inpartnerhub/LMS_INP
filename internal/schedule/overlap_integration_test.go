package schedule

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"inpartner-lms/internal/database"
	"inpartner-lms/internal/testdb"
)

func TestInstructorOverlapIsAskedNotForbidden(t *testing.T) {
	dbURL := testdb.URL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := database.Connect(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)

	tag := fmt.Sprintf("ovl%d", time.Now().UnixNano())
	user := func(name, role string) (id int64) {
		t.Helper()
		if err := pool.QueryRow(ctx, `INSERT INTO users (email, password_hash, full_name, category, status, organization_name)
			VALUES ($1, 'x', 'Pengguna Uji', 'internal', 'active', 'PT Uji') RETURNING id`, tag+name+"@example.test").Scan(&id); err != nil {
			t.Fatalf("insert user: %v", err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO user_roles (user_id, role_id) SELECT $1, id FROM roles WHERE code = $2`, id, role); err != nil {
			t.Fatalf("assign role: %v", err)
		}
		return id
	}
	admin, budi, sari := user("admin", "learning_admin"), user("budi", "instructor"), user("sari", "instructor")
	var courseID int64
	if err := pool.QueryRow(ctx, `INSERT INTO courses (code, slug, title, status) VALUES (upper($1), $1, 'Uji Bentrok', 'published') RETURNING id`, tag).Scan(&courseID); err != nil {
		t.Fatalf("insert course: %v", err)
	}
	t.Cleanup(func() {
		c := context.Background()
		_, _ = pool.Exec(c, `DELETE FROM training_schedules WHERE course_id = $1`, courseID)
		_, _ = pool.Exec(c, `DELETE FROM courses WHERE id = $1`, courseID)
		_, _ = pool.Exec(c, `DELETE FROM users WHERE email LIKE $1`, tag+"%")
	})

	svc := NewService(pool, time.UTC, nil)
	session := func(instructor *int64, start, end string) SaveInput {
		return SaveInput{CourseID: courseID, InstructorID: instructor, Title: "Sesi " + start, DeliveryMode: "online",
			Status: "scheduled", StartsAtStr: "2030-01-10T" + start, EndsAtStr: "2030-01-10T" + end}
	}
	first, err := svc.Create(ctx, admin, session(&budi, "09:00", "11:00"), "")
	if err != nil {
		t.Fatalf("first session: %v", err)
	}

	for name, in := range map[string]SaveInput{
		"right after":       session(&budi, "11:00", "12:00"),
		"right before":      session(&budi, "08:00", "09:00"),
		"other instructor":  session(&sari, "09:00", "11:00"),
		"nobody assigned":   session(nil, "09:00", "11:00"),
		"already cancelled": func() SaveInput { in := session(&budi, "09:00", "11:00"); in.Status = "cancelled"; return in }(),
	} {
		if _, err := svc.Create(ctx, admin, in, ""); err != nil {
			t.Errorf("%s: err = %v, want saved", name, err)
		}
	}

	clash := session(&budi, "10:00", "10:30")
	_, err = svc.Create(ctx, admin, clash, "")
	if !errors.Is(err, ErrInstructorOverlap) || mapErrorStatus(err) != 409 || !strings.Contains(err.Error(), "Sesi 09:00") {
		t.Fatalf("overlap: err = %v, want ErrInstructorOverlap naming the other session", err)
	}
	clash.AllowOverlap = true
	clashID, err := svc.Create(ctx, admin, clash, "")
	if err != nil {
		t.Fatalf("overlap accepted by the admin: %v", err)
	}

	// Editing the title of an accepted overlap does not ask again; moving it
	// onto another session does, and a session never overlaps itself.
	clash.AllowOverlap, clash.Title = false, "Judul Baru"
	if err := svc.Update(ctx, admin, clashID, clash, ""); err != nil {
		t.Errorf("change only the title: %v", err)
	}
	clash.StartsAtStr = "2030-01-10T10:15"
	if err := svc.Update(ctx, admin, clashID, clash, ""); !errors.Is(err, ErrInstructorOverlap) {
		t.Errorf("move within an overlap: err = %v, want ErrInstructorOverlap", err)
	}
	if err := svc.UpdateStatus(ctx, admin, clashID, "cancelled", ""); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	longer := session(&budi, "09:00", "10:45")
	if err := svc.Update(ctx, admin, first, longer, ""); err != nil {
		t.Errorf("shorten a session without another overlap: %v", err)
	}
}

func TestOverlapFormOffersToSaveAnyway(t *testing.T) {
	for _, overlap := range []bool{false, true} {
		var buf strings.Builder
		if err := ScheduleFormPage(nil, SaveInput{}, nil, nil, "", overlap).Render(context.Background(), &buf); err != nil {
			t.Fatalf("render: %v", err)
		}
		if got := strings.Contains(buf.String(), `name="allow_overlap"`); got != overlap {
			t.Errorf("overlap=%v: checkbox shown = %v", overlap, got)
		}
	}
}
