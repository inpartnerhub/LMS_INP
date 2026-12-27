package phase6test

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"inpartner-lms/internal/web"
)

// Text PostgreSQL cannot store must never become a 500, on any list or form.
func TestInvalidTextNeverCausesServerError(t *testing.T) {
	env := setupTestEnv(t)
	env.createUser(t, "nul", "Admin NUL", "INPARTNER", "internal", "Pass12345!", web.RoleSuperAdmin)
	admin := loginUser(t, env, "nul", "Pass12345!")

	for _, path := range []string{
		"/courses?q=%00", "/courses?topic=%00", "/courses?cursor=%00", "/courses/a%00b",
		"/admin/courses?q=%00", "/admin/courses?status=%00", "/admin/schedules?q=%00",
		"/admin/enrollments?q=%00", "/admin/certificates?q=%00", "/admin/reports?status=%00",
		"/admin/audit-logs?q=%00", "/verify?number=%00", "/verify/%00",
	} {
		for name, client := range map[string]*http.Client{"visitor": newClient(t), "admin": admin} {
			resp, err := client.Get(env.server.URL + path)
			if err != nil {
				t.Fatalf("GET %s: %v", path, err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest {
				t.Errorf("%s as %s = %d, want 400", path, name, resp.StatusCode)
			}
		}
	}

	csrf, _, _ := getWithCSRF(t, admin, env.server.URL+"/admin/courses/new")
	body := "csrf_token=" + csrf + "&code=NUL&title=a%00b&status=draft&audience=all&enrollment_mode=admin_only&require_mandatory_lessons=on"
	resp, err := admin.Post(env.server.URL+"/admin/courses", "application/x-www-form-urlencoded", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("form with NUL = %d, want 400", resp.StatusCode)
	}
}
