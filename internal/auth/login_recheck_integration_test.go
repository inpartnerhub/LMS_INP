package auth

import (
	"context"
	"errors"
	"testing"
	"time"

	"inpartner-lms/internal/audit"
)

// A sign-in is finished against the account as it is at that moment, not as it
// was when the password was checked.
func TestSignInRechecksAccountIntegration(t *testing.T) {
	const oldPassword, newPassword = "SandiLama#2026", "SandiBaru#2026" // gitleaks:allow (fake)
	env := setupMFATestEnv(t, true)
	ctx := context.Background()
	newHash, err := HashPassword(ctx, newPassword)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		change string
		args   []any
		mfa    bool
		want   error
	}{
		"password":          {`UPDATE users SET password_hash = $2 WHERE id = $1`, []any{newHash}, false, ErrInvalidCredentials},
		"password with MFA": {`UPDATE users SET password_hash = $2 WHERE id = $1`, []any{newHash}, true, ErrInvalidCredentials},
		"suspended":         {`UPDATE users SET status = 'suspended' WHERE id = $1`, nil, false, ErrAccountSuspended},
		"inactive with MFA": {`UPDATE users SET status = 'inactive' WHERE id = $1`, nil, true, ErrAccountInactive},
		"nothing":           {`UPDATE users SET phone = '0812' WHERE id = $1`, nil, false, nil},
	} {
		t.Run(name, func(t *testing.T) {
			userID, email := env.createUser(t, "recheck_"+time.Now().Format("150405.000000000"), oldPassword)
			if tc.mfa {
				if _, err := env.pool.Exec(ctx, `INSERT INTO user_mfa (user_id, secret_ciphertext, enabled) VALUES ($1, '\x00', TRUE)`, userID); err != nil {
					t.Fatal(err)
				}
			}
			u, err := env.svc.verifyLoginCredentials(ctx, email, oldPassword, "")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := env.pool.Exec(ctx, tc.change, append([]any{userID}, tc.args...)...); err != nil {
				t.Fatal(err)
			}
			if _, err := env.svc.completeLogin(ctx, u, "", "", "", googleStep{}); !errors.Is(err, tc.want) {
				t.Errorf("completeLogin = %v, want %v", err, tc.want)
			}
			var left int
			if err := env.pool.QueryRow(ctx, `SELECT (SELECT COUNT(*) FROM sessions WHERE user_id = $1) + (SELECT COUNT(*) FROM mfa_challenges WHERE user_id = $1)`, userID).Scan(&left); err != nil {
				t.Fatal(err)
			}
			if want := map[bool]int{true: 1, false: 0}[tc.want == nil]; left != want {
				t.Errorf("%d sessions and challenges, want %d", left, want)
			}
		})
	}
}

// A password change that waits behind another one must not overwrite it.
func TestChangePasswordRechecksCurrentIntegration(t *testing.T) {
	const oldPassword, resetPassword = "SandiLama#2026", "SandiReset#2026" // gitleaks:allow (fake)
	env := setupMFATestEnv(t, false)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	userID, email := env.createUser(t, "change", oldPassword)
	resetHash, err := HashPassword(ctx, resetPassword)
	if err != nil {
		t.Fatal(err)
	}

	tx, err := env.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := audit.AcquireChainLock(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE users SET password_hash = $2 WHERE id = $1`, userID, resetHash); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- env.svc.ChangePassword(ctx, userID, 0, oldPassword, "SandiPilihan#2026", "") }()
	for waiting := false; !waiting; time.Sleep(20 * time.Millisecond) {
		if err := env.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE locktype = 'advisory' AND NOT granted
			AND database = (SELECT oid FROM pg_database WHERE datname = current_database()))`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("change with a replaced password = %v, want ErrInvalidCredentials", err)
	}
	if _, err := env.svc.verifyLoginCredentials(ctx, email, resetPassword, ""); err != nil {
		t.Errorf("the reset password must still work: %v", err)
	}
}

// MFA switched on while a sign-in is running: that sign-in needs the code too.
func TestSignInRechecksMFAIntegration(t *testing.T) {
	const password = "SandiLama#2026" // gitleaks:allow (fake)
	env := setupMFATestEnv(t, true)
	ctx := context.Background()
	userID, email := env.createUser(t, "mfa_on", password)
	u, err := env.svc.verifyLoginCredentials(ctx, email, password, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.pool.Exec(ctx, `INSERT INTO user_mfa (user_id, secret_ciphertext, enabled) VALUES ($1, '\x00', TRUE)`, userID); err != nil {
		t.Fatal(err)
	}
	// As if the first MFA check had run before the line above.
	if _, _, err := env.svc.createSessionAndPrincipal(ctx, u, "", "", googleStep{}); !errors.Is(err, ErrMFARequired) {
		t.Errorf("session without a code = %v, want ErrMFARequired", err)
	}
	if out, err := env.svc.completeLogin(ctx, u, "", "", "", googleStep{}); err != nil || out.MFAChallengeToken == "" || out.SessionToken != "" {
		t.Errorf("completeLogin = %+v, %v, want only a challenge", out, err)
	}
}
