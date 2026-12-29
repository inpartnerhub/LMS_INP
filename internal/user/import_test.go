package user

import (
	"bytes"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"inpartner-lms/internal/auth"
	"inpartner-lms/internal/role"
	"inpartner-lms/internal/web"

	"github.com/go-chi/chi/v5"
)

func TestParseImport(t *testing.T) {
	good := map[string]string{
		"comma":                  "nama,email,telepon,organisasi\nBudi,budi@example.test,0812,Unit A\nSari,sari@example.test,,\n",
		"semicolon, BOM, CRLF":   "\xef\xbb\xbfNama Lengkap;Email\r\nBudi;budi@example.test\r\nSari;SARI@example.test\r\n",
		"other order, blank row": "email,nama,\nbudi@example.test,Budi,\n,,\nsari@example.test,\"Sari, S.Kom\",\n",
	}
	for name, raw := range good {
		rows, err := parseImport([]byte(raw))
		if err != nil || len(rows) != 2 {
			t.Errorf("%s: rows=%d err=%v, want 2 rows", name, len(rows), err)
			continue
		}
		if rows[0].in.FullName != "Budi" || rows[0].in.Email != "budi@example.test" || rows[0].in.OrganizationName == "" {
			t.Errorf("%s: first row = %+v", name, rows[0].in)
		}
		if len(rows[1].in.Roles) != 1 || rows[1].in.Roles[0] != web.RoleLearner {
			t.Errorf("%s: roles = %v, want learner only", name, rows[1].in.Roles)
		}
		if rows[0].in.TempPassword == rows[1].in.TempPassword || !regexp.MustCompile(`^[a-z2-9]{4}(-[a-z2-9]{4}){2}$`).MatchString(rows[0].in.TempPassword) {
			t.Errorf("%s: temporary passwords are not random", name)
		}
	}

	many := "nama,email\n"
	for i := range MaxImportRows + 1 {
		many += fmt.Sprintf("Budi,budi%d@example.test\n", i)
	}
	bad := map[string][]string{
		"":                       {"Berkas kosong"},
		"nama,email\n":           {"Tidak ada baris"},
		"nama,telepon\nBudi,1\n": {`Kolom "email" tidak ada`},
		"nama,email,peran\nBudi,b@x.test,admin\n": {`Kolom "peran" tidak dikenal`},
		"nama,email\nBudi,\xff\n":                 {"bukan CSV UTF-8"},
		"nama,email\nBudi,b@example.test,lebih\n": {"Baris 2: jumlah kolom"},
		"nama,email\nBudi,\"b@example.test\n":     {"Baris 2: tanda kutip"},
		many:                                      {"Maksimal 100"},
		strings.Repeat("x", MaxImportBytes+1):     {"terlalu besar"},
		"nama,email\n,a@example.test\nBudi,salah\nSari,s@example.test\nSari,S@example.test\n": {
			"Baris 2: nama lengkap", "Baris 3: format email", "Baris 5: email s@example.test sama dengan baris 4"},
	}
	for raw, want := range bad {
		_, err := parseImport([]byte(raw))
		var importErr *ImportError
		if !errors.As(err, &importErr) || len(importErr.Problems) != len(want) {
			t.Errorf("%.40q: err = %v, want %d problems", raw, err, len(want))
			continue
		}
		for i := range want {
			if !strings.Contains(importErr.Problems[i], want[i]) {
				t.Errorf("%.40q: problem %d = %q, want %q", raw, i, importErr.Problems[i], want[i])
			}
		}
	}
}

func TestImportInternalUsers(t *testing.T) {
	pool, ctx, actor, _ := setupTwoSuperAdmins(t)
	tag := fmt.Sprintf("imp%d", time.Now().UnixNano())
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM user_roles WHERE user_id IN (SELECT id FROM users WHERE email LIKE $1)`, tag+"%")
		_, _ = pool.Exec(ctx, `DELETE FROM users WHERE email LIKE $1`, tag+"%")
	})
	roleSvc := role.NewService(pool)
	router := chi.NewRouter()
	NewHandler(NewService(pool, roleSvc), roleSvc).RegisterRoutes(router)
	upload := func(roleCode, csv string) *httptest.ResponseRecorder {
		t.Helper()
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		part, err := mw.CreateFormFile("file", "pengguna.csv")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = part.Write([]byte(csv))
		_ = mw.Close()
		req := httptest.NewRequest(http.MethodPost, "/admin/users/import", &body)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req = req.WithContext(web.WithPrincipal(ctx, &web.Principal{UserID: actor, Status: "active", Roles: []string{roleCode}}))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	count := func() (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM users WHERE email LIKE $1`, tag+"%").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	row := func(name string) string { return "Orang Uji," + tag + name + "@example.test\n" }

	for _, code := range []string{web.RoleLearner, web.RoleInstructor} {
		if rec := upload(code, "nama,email\n"+row("a")); rec.Code != http.StatusForbidden || count() != 0 {
			t.Fatalf("%s import = %d with %d accounts, want 403 and none", code, rec.Code, count())
		}
	}
	rec := upload(web.RoleLearningAdmin, "nama,email\n"+row("a")+row("b"))
	if rec.Code != http.StatusOK || count() != 2 {
		t.Fatalf("import = %d with %d accounts, want 200 and 2", rec.Code, count())
	}

	// The password on the page works, and the account must replace it.
	var shown []string
	for _, m := range regexp.MustCompile(`>([a-z2-9]{4}(?:-[a-z2-9]{4}){2})</td>`).FindAllStringSubmatch(rec.Body.String(), -1) {
		shown = append(shown, m[1])
	}
	if len(shown) != 2 {
		t.Fatalf("page shows %d temporary passwords, want 2", len(shown))
	}
	var hash, category, status, roles string
	var mustChange bool
	if err := pool.QueryRow(ctx, `
		SELECT u.password_hash, u.category, u.status, u.must_change_password,
		       (SELECT string_agg(r.code, ',') FROM user_roles ur JOIN roles r ON r.id = ur.role_id WHERE ur.user_id = u.id)
		FROM users u WHERE u.email = $1`, tag+"a@example.test").Scan(&hash, &category, &status, &mustChange, &roles); err != nil {
		t.Fatal(err)
	}
	if ok, err := auth.VerifyPassword(ctx, shown[0], hash); err != nil || !ok {
		t.Errorf("shown password does not match the account: ok=%v err=%v", ok, err)
	}
	if category != "internal" || status != "active" || !mustChange || roles != web.RoleLearner {
		t.Errorf("account = %s %s mustChange=%v roles=%s", category, status, mustChange, roles)
	}

	// The same file again, as after a double click: say that the accounts exist.
	rec = upload(web.RoleLearningAdmin, "nama,email\n"+row("a")+row("b"))
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "akunnya sudah ada") || count() != 2 {
		t.Errorf("same file again = %d with %d accounts, want 422, a hint and still 2", rec.Code, count())
	}

	// Twice at the same moment, before either could see the other's accounts:
	// one creates them, the other explains it.
	answers := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() { answers <- upload(web.RoleLearningAdmin, "nama,email\n"+row("x")+row("y")) }()
	}
	one, two := <-answers, <-answers
	if one.Code != http.StatusOK {
		one, two = two, one
	}
	if one.Code != http.StatusOK || two.Code != http.StatusUnprocessableEntity || !strings.Contains(two.Body.String(), "akunnya sudah ada") || count() != 4 {
		t.Errorf("same file twice at once = %d and %d with %d accounts, want 200, 422 with a hint, and 4", one.Code, two.Code, count())
	}

	// One known address: nothing from the file is created.
	rec = upload(web.RoleSuperAdmin, "nama,email\n"+row("c")+strings.ToUpper(row("a")))
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Baris 3: email") ||
		strings.Contains(rec.Body.String(), "akunnya sudah ada") || count() != 4 {
		t.Errorf("file with a known address = %d with %d accounts, want 422 and still 4", rec.Code, count())
	}
}
