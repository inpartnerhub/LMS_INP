package user

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math/big"
	"strings"
	"unicode/utf8"

	"inpartner-lms/internal/auth"
	"inpartner-lms/internal/database"
	"inpartner-lms/internal/web"

	"github.com/jackc/pgx/v5"
)

const (
	// MaxImportRows keeps one import short: every row costs a password hash.
	MaxImportRows = 100
	// MaxImportBytes is far more than MaxImportRows ordinary rows need.
	MaxImportBytes = 256 << 10
)

// importColumns maps the accepted CSV headers to a field.
var importColumns = map[string]string{
	"nama": "name", "nama lengkap": "name",
	"email":   "email",
	"telepon": "phone", "nomor telepon": "phone",
	"organisasi": "org", "unit / organisasi": "org",
}

// ImportError lists everything wrong with the file, so it can be corrected in
// one go. No account is created when it is returned.
type ImportError struct{ Problems []string }

func (e *ImportError) Error() string { return strings.Join(e.Problems, "; ") }

// ImportedUser is a new account with its temporary password, which is only
// known at this moment.
type ImportedUser struct {
	FullName     string
	Email        string
	TempPassword string
}

type importRow struct {
	line int
	in   CreateInternalInput
}

// ImportInternal creates an internal learner account for every row of a CSV
// file, or none at all when a row is wrong. Other roles are never given here:
// those need the acting admin's password, one account at a time.
func (s *Service) ImportInternal(ctx context.Context, actorID int64, raw []byte, ip string) ([]ImportedUser, error) {
	rows, err := parseImport(raw)
	if err != nil {
		return nil, err
	}
	if err := s.checkImportEmails(ctx, rows); err != nil {
		return nil, err
	}

	hashes := make([]string, len(rows))
	for i, r := range rows {
		if hashes[i], err = auth.HashPassword(ctx, r.in.TempPassword); err != nil {
			return nil, fmt.Errorf("hash temp password: %w", err)
		}
	}
	created := make([]ImportedUser, len(rows))
	err = database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := ensureActorAdminTx(ctx, tx, actorID); err != nil {
			return err
		}
		for i, r := range rows {
			if _, err := s.insertInternalTx(ctx, tx, actorID, false, r.in, hashes[i], ip); err != nil {
				return err
			}
			created[i] = ImportedUser{FullName: r.in.FullName, Email: r.in.Email, TempPassword: r.in.TempPassword}
		}
		return nil
	})
	if errors.Is(err, ErrEmailTaken) {
		// Registered since the check above, for example by the same file sent
		// twice at once: look again, to name every address that is taken.
		if err := s.checkImportEmails(ctx, rows); err != nil {
			return nil, err
		}
	}
	if err != nil {
		return nil, err
	}
	return created, nil
}

// checkImportEmails returns an ImportError when an address is registered.
func (s *Service) checkImportEmails(ctx context.Context, rows []importRow) error {
	emails := make([]string, len(rows))
	for i, r := range rows {
		emails[i] = strings.ToLower(r.in.Email)
	}
	dbRows, err := s.pool.Query(ctx, `SELECT LOWER(email) FROM users WHERE LOWER(email) = ANY($1)`, emails)
	if err != nil {
		return fmt.Errorf("check existing emails: %w", err)
	}
	existing, err := pgx.CollectRows(dbRows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("check existing emails: %w", err)
	}
	taken := make(map[string]bool, len(existing))
	for _, e := range existing {
		taken[e] = true
	}
	var problems []string
	for i, r := range rows {
		if taken[emails[i]] {
			problems = append(problems, fmt.Sprintf("Baris %d: email %s sudah terdaftar", r.line, r.in.Email))
		}
	}
	if len(problems) == len(rows) {
		// Most likely the same file sent twice: the first upload did create the
		// accounts, but the page with their passwords may never have been seen.
		problems = append([]string{"Semua email di berkas ini sudah terdaftar. Kalau berkas ini baru saja diimpor, akunnya sudah ada: jangan unggah lagi, buat kata sandi sementara baru dari halaman edit tiap pengguna"}, problems...)
	}
	if len(problems) > 0 {
		return &ImportError{Problems: problems}
	}
	return nil
}

// parseImport reads and checks the whole file without touching the database.
func parseImport(raw []byte) ([]importRow, error) {
	fail := func(problem string) ([]importRow, error) {
		return nil, &ImportError{Problems: []string{problem}}
	}
	if len(raw) > MaxImportBytes {
		return fail("Berkas terlalu besar (maksimal 256 KB)")
	}
	raw = bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf"))
	if !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0 {
		return fail("Berkas bukan CSV UTF-8. Di Excel, pilih Simpan Sebagai lalu \"CSV UTF-8\"")
	}

	reader := csv.NewReader(bytes.NewReader(raw))
	reader.FieldsPerRecord = -1
	reader.TrimLeadingSpace = true
	// Excel with Indonesian settings separates columns with a semicolon.
	if first, _, _ := bytes.Cut(raw, []byte("\n")); bytes.Count(first, []byte(";")) > bytes.Count(first, []byte(",")) {
		reader.Comma = ';'
	}
	header, err := reader.Read()
	if errors.Is(err, io.EOF) {
		return fail("Berkas kosong")
	}
	if err != nil {
		return fail("Judul kolom tidak dapat dibaca sebagai CSV")
	}
	column := map[string]int{}
	for i, title := range header {
		title = strings.ToLower(strings.TrimSpace(title))
		if title == "" {
			continue
		}
		field, known := importColumns[title]
		if !known {
			return fail(fmt.Sprintf("Kolom %q tidak dikenal. Gunakan nama, email, telepon, organisasi", title))
		}
		if _, twice := column[field]; twice {
			return fail(fmt.Sprintf("Kolom %q ada dua kali", title))
		}
		column[field] = i
	}
	for _, need := range [][2]string{{"name", "nama"}, {"email", "email"}} {
		if _, ok := column[need[0]]; !ok {
			return fail(fmt.Sprintf("Kolom %q tidak ada di baris pertama", need[1]))
		}
	}

	var rows []importRow
	var problems []string
	firstLine := map[string]int{}
	for count := 0; ; {
		record, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			var parseErr *csv.ParseError
			if errors.As(err, &parseErr) {
				problems = append(problems, fmt.Sprintf("Baris %d: tanda kutip tidak lengkap", parseErr.StartLine))
				break
			}
			return nil, fmt.Errorf("read import file: %w", err)
		}
		if strings.TrimSpace(strings.Join(record, "")) == "" {
			continue // an emptied spreadsheet row
		}
		if count++; count > MaxImportRows {
			return fail(fmt.Sprintf("Maksimal %d pengguna per berkas. Bagi menjadi beberapa berkas", MaxImportRows))
		}
		line, _ := reader.FieldPos(0)
		if len(record) > len(header) {
			problems = append(problems, fmt.Sprintf("Baris %d: jumlah kolom lebih banyak daripada judulnya", line))
			continue
		}
		get := func(field string) string {
			if i, ok := column[field]; ok && i < len(record) {
				return record[i]
			}
			return ""
		}
		in := CreateInternalInput{
			FullName: get("name"), Email: get("email"), Phone: get("phone"), OrganizationName: get("org"),
			Roles: []string{web.RoleLearner},
		}
		if in.TempPassword, err = randomTempPassword(in.Email, strings.TrimSpace(in.FullName)); err != nil {
			return nil, err
		}
		if in, err = normalizeInternalInput(in); err != nil {
			problems = append(problems, fmt.Sprintf("Baris %d: %s", line, strings.TrimPrefix(err.Error(), ErrValidation.Error()+": ")))
			continue
		}
		key := strings.ToLower(in.Email)
		if before, twice := firstLine[key]; twice {
			problems = append(problems, fmt.Sprintf("Baris %d: email %s sama dengan baris %d", line, in.Email, before))
			continue
		}
		firstLine[key] = line
		rows = append(rows, importRow{line: line, in: in})
	}
	if len(problems) > 0 {
		return nil, &ImportError{Problems: problems}
	}
	if len(rows) == 0 {
		return fail("Tidak ada baris pengguna di bawah judul kolom")
	}
	return rows, nil
}

// randomTempPassword returns a password like "k7mq-x3vd-9hpt" (about 59 bits)
// without characters that are easily confused when copied by hand.
func randomTempPassword(email, fullName string) (string, error) {
	const alphabet = "abcdefghjkmnpqrstuvwxyz23456789"
	for {
		var b strings.Builder
		for i := range 12 {
			if i > 0 && i%4 == 0 {
				b.WriteByte('-')
			}
			n, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
			if err != nil {
				return "", fmt.Errorf("generate temp password: %w", err)
			}
			b.WriteByte(alphabet[n.Int64()])
		}
		// By chance it may contain a short name; then draw again.
		if auth.CheckPasswordGuessable(b.String(), email, fullName) == nil {
			return b.String(), nil
		}
	}
}
