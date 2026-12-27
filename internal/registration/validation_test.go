package registration

import (
	"context"
	"errors"
	"testing"
)

// Validation happens before any database access, so a nil pool is safe here.
func TestRegisterExternalRejectsDisplayNameEmail(t *testing.T) {
	svc := NewService(nil)
	_, err := svc.RegisterExternal(context.Background(), RegisterInput{
		FullName: "Budi", Email: "Budi <budi@example.com>",
		Password: "sandi-uji-4821", PasswordConfirm: "sandi-uji-4821", // gitleaks:allow
	}, "127.0.0.1")
	if !errors.Is(err, ErrValidation) {
		t.Errorf("err = %v, want ErrValidation", err)
	}
}
