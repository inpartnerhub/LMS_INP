package auth

import (
	"context"
	"errors"
	"testing"
)

func TestCheckPasswordGuessable(t *testing.T) {
	const email, name = "budi.santoso@example.test", "Budi Santoso"
	for _, pw := range []string{
		"12345678", "password", "PASSWORD", "Password123!", "Password2026!", "qwerty123", "Qwerty2026",
		"bismillah", "Rahasia123", "Inpartner2026!", "admin123", "  12345678  ",
		"budi.santoso@example.test", "Budi.Santoso1", "budisantoso", "Budi Santoso", "Santoso123", "budi2026",
	} {
		if err := CheckPasswordGuessable(pw, email, name); !errors.Is(err, ErrCommonPassword) {
			t.Errorf("%q: err = %v, want ErrCommonPassword", pw, err)
		}
	}
	for _, pw := range []string{
		"kopi-pagi-di-teras", "x7#Lq9vT2m", "password-kucing-oren", "santoso8371625", // gitleaks:allow
	} {
		if err := CheckPasswordGuessable(pw, email, name); err != nil {
			t.Errorf("%q: err = %v, want nil", pw, err)
		}
	}
	// A very short name must not block unrelated passwords, and an account
	// without a name or email must still work.
	for _, id := range [][2]string{{"al@example.test", "Al"}, {"", ""}} {
		if err := CheckPasswordGuessable("al-7392-zq", id[0], id[1]); err != nil {
			t.Errorf("identity %v: err = %v, want nil", id, err)
		}
	}
}

// The check runs before the current password is looked up, so a nil pool is
// safe here.
func TestChangePasswordRejectsCommonPasswordBeforeDB(t *testing.T) {
	svc := NewService(nil, 0, 0)
	if err := svc.ChangePassword(context.Background(), 1, 1, "sandi-lama-saya", "12345678", ""); !errors.Is(err, ErrCommonPassword) {
		t.Fatalf("err = %v, want ErrCommonPassword", err)
	}
}
