package user

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"inpartner-lms/internal/role"
	"inpartner-lms/internal/web"

	"github.com/go-chi/chi/v5"
)

// A refused edit shows the form again with the roles the admin just picked,
// not the stored ones, so nothing has to be ticked twice.
func TestUpdateUser_RefusedEditKeepsRoleChoices(t *testing.T) {
	pool, ctx, actor, target := setupTwoSuperAdmins(t)
	roleSvc := role.NewService(pool)
	h := NewHandler(NewService(pool, roleSvc), roleSvc)
	r := chi.NewRouter()
	r.Post("/admin/users/{id}", h.updateUser)

	form := url.Values{"full_name": {"Nama Uji"}, "roles": {web.RoleInstructor, web.RoleLearner}} // no actor password
	req := httptest.NewRequest(http.MethodPost, "/admin/users/"+strconv.FormatInt(target, 10), strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req = req.WithContext(web.WithPrincipal(ctx, &web.Principal{UserID: actor, Status: "active", Roles: []string{web.RoleSuperAdmin}}))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422", rec.Code)
	}
	for code, want := range map[string]bool{
		web.RoleInstructor: true, web.RoleLearner: true, web.RoleSuperAdmin: false, web.RoleLearningAdmin: false,
	} {
		if got := strings.Contains(rec.Body.String(), `value="`+code+`" checked`); got != want {
			t.Errorf("role %s ticked = %v, want %v", code, got, want)
		}
	}
	u, err := NewService(pool, roleSvc).GetByID(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	if len(u.Roles) != 1 || u.Roles[0] != web.RoleSuperAdmin {
		t.Errorf("stored roles = %v, want them unchanged", u.Roles)
	}
}

// Certificates carry the registered name, so users cannot change it themselves,
// not even with a hand-made request. An admin can correct it.
func TestOwnProfileKeepsRegisteredName(t *testing.T) {
	pool, ctx, admin, userID := setupTwoSuperAdmins(t)
	roleSvc := role.NewService(pool)
	svc := NewService(pool, roleSvc)
	r := chi.NewRouter()
	NewHandler(svc, roleSvc).RegisterRoutes(r)
	before, err := svc.GetByID(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{"full_name": {"Nama Orang Lain"}, "phone": {"0812000"}, "organization_name": {"Unit Baru"}}
	req := httptest.NewRequest(http.MethodPost, "/profile", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req = req.WithContext(web.WithPrincipal(ctx, &web.Principal{UserID: userID, Status: "active", Roles: []string{web.RoleLearner}}))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", rec.Code)
	}
	after, err := svc.GetByID(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if after.FullName != before.FullName || after.Phone != "0812000" || after.OrganizationName != "Unit Baru" {
		t.Fatalf("profile = %q %q %q, want the name %q kept and the rest saved", after.FullName, after.Phone, after.OrganizationName, before.FullName)
	}

	in := UpdateInput{FullName: "Nama Dibetulkan", Roles: before.Roles}
	if err := svc.UpdateByAdmin(ctx, admin, true, userID, in, ""); err != nil {
		t.Fatalf("admin correction: %v", err)
	}
	if after, err = svc.GetByID(ctx, userID); err != nil || after.FullName != "Nama Dibetulkan" {
		t.Fatalf("name after admin correction = %q, err %v", after.FullName, err)
	}
}
