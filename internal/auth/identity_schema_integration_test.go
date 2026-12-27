package auth

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// The linking rules of issue #83 rest on these constraints, so a race between
// two link requests is refused by the database and not only by Go code.
func TestUserIdentitiesConstraintsIntegration(t *testing.T) {
	env := setupMFATestEnv(t, false)
	ctx := context.Background()
	first, _ := env.createUser(t, "identity_a", "SandiPeserta#2026")
	second, _ := env.createUser(t, "identity_b", "SandiPeserta#2026")

	link := func(userID int64, provider, subject string) error {
		_, err := env.pool.Exec(ctx,
			`INSERT INTO user_identities (user_id, provider, subject) VALUES ($1, $2, $3)`,
			userID, provider, subject)
		return err
	}

	subject := env.prefix + "sub"
	if err := link(first, "google", subject); err != nil {
		t.Fatalf("link first account: %v", err)
	}

	for _, tc := range []struct {
		name              string
		userID            int64
		provider, subject string
		constraint        string
	}{
		{"same Google account on another user", second, "google", subject, "uq_user_identities_provider_subject"},
		{"second Google account on the same user", first, "google", subject + "_2", "uq_user_identities_user_provider"},
		{"unknown provider", second, "microsoft", subject, "chk_user_identities_provider"},
		{"blank subject", second, "google", " ", "chk_user_identities_subject"},
		{"oversized subject", second, "google", strings.Repeat("1", 256), "chk_user_identities_subject"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := link(tc.userID, tc.provider, tc.subject)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.ConstraintName != tc.constraint {
				t.Fatalf("want violation of %s, got %v", tc.constraint, err)
			}
		})
	}

	if _, err := env.pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, first); err != nil {
		t.Fatalf("delete user: %v", err)
	}
	if err := link(second, "google", subject); err != nil {
		t.Fatalf("identity must be free again after its user is deleted: %v", err)
	}
}
