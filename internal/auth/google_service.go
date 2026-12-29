package auth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"inpartner-lms/internal/audit"
	"inpartner-lms/internal/database"
	"inpartner-lms/internal/web"

	"github.com/jackc/pgx/v5"
)

var (
	ErrGoogleNotLinked         = errors.New("akun Google ini belum terhubung ke akun LMS mana pun")
	ErrGoogleAdminAccount      = errors.New("akun administrator wajib masuk dengan email dan kata sandi, dan tidak dapat dihubungkan ke Google")
	ErrGoogleTemporaryPassword = errors.New("akun ini masih memakai kata sandi sementara. Masuk dengan email dan kata sandi, ganti kata sandinya, lalu hubungkan Google dari halaman Profil")
	ErrGoogleIdentityInUse     = errors.New("akun Google ini sudah terhubung ke akun LMS lain")
	ErrGoogleAlreadyLinked     = errors.New("akun LMS ini sudah terhubung ke akun Google lain. Putuskan dulu dari halaman Profil")
)

// googleRejectReason names a refusal in the audit log, "" for other errors.
func googleRejectReason(err error) string {
	switch {
	case errors.Is(err, ErrGoogleAdminAccount):
		return "admin_account"
	case errors.Is(err, ErrGoogleTemporaryPassword):
		return "temporary_password"
	case errors.Is(err, ErrGoogleIdentityInUse):
		return "identity_in_use"
	case errors.Is(err, ErrGoogleAlreadyLinked):
		return "account_already_linked"
	}
	return ""
}

// googleStep is the Google part of a sign-in. The zero value means a plain
// password sign-in.
type googleStep struct {
	identity *GoogleIdentity
	// link stores a new link; otherwise the link must already exist.
	link bool
}

func (g googleStep) auditMetadata() map[string]any {
	if g.identity == nil {
		return nil
	}
	return map[string]any{"method": googleProvider}
}

// apply runs inside the transaction that completes the sign-in. That
// transaction holds the audit chain lock, as does an admin password reset, so
// a reset that commits first is always seen here.
func (g googleStep) apply(ctx context.Context, tx pgx.Tx, userID int64, ip string) error {
	if g.identity == nil {
		return nil
	}
	if !g.link {
		var linked bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM user_identities
				WHERE provider = $1 AND subject = $2 AND user_id = $3
			)
		`, googleProvider, g.identity.Subject, userID).Scan(&linked); err != nil {
			return fmt.Errorf("recheck google link: %w", err)
		}
		if !linked {
			return ErrGoogleNotLinked
		}
		return nil
	}

	alreadyLinked, err := checkGoogleLinkable(ctx, tx, userID, g.identity.Subject)
	if err != nil || alreadyLinked {
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO user_identities (user_id, provider, subject, email)
		VALUES ($1, $2, $3, $4)
	`, userID, googleProvider, g.identity.Subject, g.identity.Email); err != nil {
		return fmt.Errorf("store google link: %w", err)
	}
	return audit.Write(ctx, tx, audit.Entry{
		ActorUserID: &userID,
		Action:      "auth.google_linked",
		EntityType:  "user",
		EntityID:    &userID,
		IPAddress:   ip,
	})
}

type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// checkGoogleLinkable reports whether this exact link exists already, or why
// the account must not be linked.
func checkGoogleLinkable(ctx context.Context, q rowQuerier, userID int64, subject string) (bool, error) {
	var (
		status        string
		mustChange    bool
		isAdmin       bool
		linkedSubject *string
		subjectOwner  *int64
	)
	if err := q.QueryRow(ctx, `
		SELECT u.status, u.must_change_password,
		       EXISTS (
		           SELECT 1 FROM user_roles ur JOIN roles r ON r.id = ur.role_id
		           WHERE ur.user_id = u.id AND r.code IN ($3, $4)
		       ),
		       (SELECT subject FROM user_identities WHERE user_id = u.id AND provider = $5),
		       (SELECT user_id FROM user_identities WHERE provider = $5 AND subject = $2)
		FROM users u
		WHERE u.id = $1
	`, userID, subject, web.RoleSuperAdmin, web.RoleLearningAdmin, googleProvider).Scan(
		&status, &mustChange, &isAdmin, &linkedSubject, &subjectOwner,
	); err != nil {
		return false, fmt.Errorf("check google link: %w", err)
	}
	switch {
	case status != "active":
		return false, ErrAccountInactive
	case isAdmin:
		return false, ErrGoogleAdminAccount
	case mustChange:
		return false, ErrGoogleTemporaryPassword
	case subjectOwner != nil && *subjectOwner != userID:
		return false, ErrGoogleIdentityInUse
	case linkedSubject != nil && *linkedSubject != subject:
		return false, ErrGoogleAlreadyLinked
	}
	return linkedSubject != nil, nil
}

// auditGoogleRejection records why Google sign-in or linking was refused.
func (s *Service) auditGoogleRejection(ctx context.Context, userID int64, reason error, ip string) {
	label := googleRejectReason(reason)
	if label == "" {
		return
	}
	slog.Warn("auth.google_rejected", "reason", label, "user_id", userID, "ip", ip)
	if !s.shouldAuditLoginFailure(fmt.Sprintf("google:%s:%s:%d", label, ip, userID), time.Now()) {
		return
	}
	if err := audit.Write(ctx, s.pool, audit.Entry{
		ActorUserID: &userID,
		Action:      "auth.google_rejected",
		EntityType:  "user",
		EntityID:    &userID,
		Metadata:    map[string]any{"failure_reason": label},
		IPAddress:   ip,
	}); err != nil {
		slog.Error("audit google rejection failed", "user_id", userID, "error", err)
	}
}

// GoogleOwner returns the LMS account linked to a Google account.
func (s *Service) GoogleOwner(ctx context.Context, subject string) (int64, error) {
	var userID int64
	err := s.pool.QueryRow(ctx, `
		SELECT user_id FROM user_identities WHERE provider = $1 AND subject = $2
	`, googleProvider, subject).Scan(&userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrGoogleNotLinked
	}
	if err != nil {
		return 0, fmt.Errorf("find google link: %w", err)
	}
	return userID, nil
}

// LoginWithGoogle signs in the account linked to a proven Google identity.
// Status and roles are checked every time, so a learner promoted to admin
// loses Google sign-in at once.
func (s *Service) LoginWithGoogle(ctx context.Context, identity GoogleIdentity, ip, userAgent, nextPath string) (LoginOutcome, error) {
	userID, err := s.GoogleOwner(ctx, identity.Subject)
	if err != nil {
		return LoginOutcome{}, err
	}
	u := verifiedLoginUser{userID: userID}
	if err := s.pool.QueryRow(ctx, `
		SELECT email, full_name, category, status, must_change_password
		FROM users
		WHERE id = $1
	`, userID).Scan(&u.email, &u.fullName, &u.category, &u.status, &u.mustChangePassword); err != nil {
		return LoginOutcome{}, fmt.Errorf("load google user: %w", err)
	}
	if err := s.checkLoginStatus(ctx, userID, u.status, ip); err != nil {
		return LoginOutcome{}, err
	}
	roles, err := loadUserRoles(ctx, s.pool, userID)
	if err != nil {
		return LoginOutcome{}, err
	}
	if (&web.Principal{Roles: roles}).IsAdmin() {
		s.auditGoogleRejection(ctx, userID, ErrGoogleAdminAccount, ip)
		return LoginOutcome{}, ErrGoogleAdminAccount
	}
	return s.completeLogin(ctx, u, ip, userAgent, nextPath, googleStep{identity: &identity})
}

// LinkGoogle proves ownership of the LMS account with its password, links the
// Google identity to it and signs in. With MFA on, the outcome is a challenge
// and the link is stored only after the code is accepted.
func (s *Service) LinkGoogle(ctx context.Context, email, password string, identity GoogleIdentity, ip, userAgent, nextPath string) (LoginOutcome, error) {
	u, err := s.verifyLoginCredentials(ctx, email, password, ip)
	if err != nil {
		return LoginOutcome{}, err
	}
	// Checked again in the transaction; asking here first avoids an MFA step
	// that could only end in a refusal.
	if _, err := checkGoogleLinkable(ctx, s.pool, u.userID, identity.Subject); err != nil {
		s.auditGoogleRejection(ctx, u.userID, err, ip)
		return LoginOutcome{}, err
	}
	return s.completeLogin(ctx, u, ip, userAgent, nextPath, googleStep{identity: &identity, link: true})
}

// GoogleLinkStatus describes the Google account linked to a user, if any.
type GoogleLinkStatus struct {
	Linked   bool
	Email    string
	LinkedAt time.Time
}

// GetGoogleLink returns the user's Google link.
func (s *Service) GetGoogleLink(ctx context.Context, userID int64) (GoogleLinkStatus, error) {
	st := GoogleLinkStatus{Linked: true}
	err := s.pool.QueryRow(ctx, `
		SELECT email, created_at FROM user_identities WHERE user_id = $1 AND provider = $2
	`, userID, googleProvider).Scan(&st.Email, &st.LinkedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return GoogleLinkStatus{}, nil
	}
	if err != nil {
		return GoogleLinkStatus{}, fmt.Errorf("load google link: %w", err)
	}
	return st, nil
}

// UnlinkGoogle removes the user's Google link after checking the password, and
// ends other sessions since any of them may have come from that Google account.
func (s *Service) UnlinkGoogle(ctx context.Context, userID, currentSessionID int64, currentPassword, ip string) error {
	if err := s.verifyUserPassword(ctx, userID, currentPassword); err != nil {
		return err
	}
	return database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM user_identities WHERE user_id = $1 AND provider = $2`, userID, googleProvider)
		if err != nil {
			return fmt.Errorf("delete google link: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrGoogleNotLinked
		}
		if _, err := tx.Exec(ctx, `DELETE FROM mfa_challenges WHERE user_id = $1`, userID); err != nil {
			return fmt.Errorf("delete mfa challenges: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE sessions
			SET revoked_at = NOW()
			WHERE user_id = $1 AND id <> $2 AND revoked_at IS NULL
		`, userID, currentSessionID); err != nil {
			return fmt.Errorf("revoke other sessions on google unlink: %w", err)
		}
		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &userID,
			Action:      "auth.google_unlinked",
			EntityType:  "user",
			EntityID:    &userID,
			IPAddress:   ip,
		})
	})
}

// retireSession ends the session a new sign-in in the same browser replaces.
func (s *Service) retireSession(ctx context.Context, sessionID int64) {
	if _, err := s.pool.Exec(ctx, `UPDATE sessions SET revoked_at = NOW() WHERE id = $1 AND revoked_at IS NULL`, sessionID); err != nil {
		slog.Error("retire replaced session failed", "session_id", sessionID, "error", err)
	}
}
