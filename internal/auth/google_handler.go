package auth

import (
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"inpartner-lms/internal/web"

	"github.com/go-chi/chi/v5"
)

// SetGoogleAuth turns Google sign-in on. Call it before RegisterRoutes; with
// nil the button stays hidden and the routes do not exist.
func (h *Handler) SetGoogleAuth(g *GoogleAuth) {
	h.google = g
}

// GoogleLimiter returns the per-IP limiter of failed Google callbacks for
// periodic cleanup.
func (h *Handler) GoogleLimiter() *web.RateLimiter {
	return h.googleLimiter
}

func (h *Handler) registerGoogleRoutes(r chi.Router) {
	if h.google == nil {
		return
	}
	r.Get("/login/google", h.startGoogle)
	r.Get(googleCallbackPath, h.googleCallback)
	r.Get("/login/google/link", h.showGoogleLink)
	r.Post("/login/google/link", h.submitGoogleLink)
	r.With(web.RequireAuth).Get("/profile/google", h.showGoogleSettings)
	r.With(web.RequireAuth).Post("/profile/google/unlink", h.unlinkGoogle)
}

func (h *Handler) googleFlowCookie() string { return h.cookieName + "_google" }
func (h *Handler) googleLinkCookie() string { return h.cookieName + "_google_link" }

// setGoogleCookie stores a sealed payload. Lax, not Strict: the browser comes
// back from Google through a cross-site navigation.
func (h *Handler) setGoogleCookie(w http.ResponseWriter, name string, key []byte, payload any) error {
	value, err := sealGoogleCookie(key, payload)
	if err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		MaxAge:   int(googleFlowTTL.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   h.isProd,
	})
	return nil
}

func (h *Handler) clearGoogleCookie(w http.ResponseWriter, name string) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Expires:  time.Unix(0, 0),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   h.isProd,
	})
}

func (h *Handler) pendingLink(r *http.Request) (pendingGoogleLink, bool) {
	if h.google == nil {
		return pendingGoogleLink{}, false
	}
	cookie, err := r.Cookie(h.googleLinkCookie())
	if err != nil {
		return pendingGoogleLink{}, false
	}
	return openGoogleCookie[pendingGoogleLink](h.google.linkKey, cookie.Value)
}

// linkAwaitingMFA returns the link that belongs to this MFA challenge, if any.
func (h *Handler) linkAwaitingMFA(r *http.Request, rawChallenge string) (googleStep, bool) {
	link, ok := h.pendingLink(r)
	if !ok || link.ChallengeHash == "" || link.ChallengeHash != hashToken(rawChallenge) {
		return googleStep{}, false
	}
	return googleStep{identity: &link.Identity, link: true}, true
}

// googleReturn sends the browser back to where the flow started, with a notice.
func googleReturn(w http.ResponseWriter, r *http.Request, notice, nextPath string) {
	if web.PrincipalFromContext(r.Context()) != nil {
		web.Redirect(w, r, "/profile/google?notice="+notice)
		return
	}
	q := url.Values{"notice": {notice}}
	if nextPath != "" {
		q.Set("next", nextPath)
	}
	web.Redirect(w, r, "/login?"+q.Encode())
}

func (h *Handler) startGoogle(w http.ResponseWriter, r *http.Request) {
	if p := web.PrincipalFromContext(r.Context()); p != nil && p.IsAdmin() {
		googleReturn(w, r, "google_admin", "")
		return
	}
	flow, authURL := h.google.begin(sanitizeNextPath(r.URL.Query().Get("next")))
	if err := h.setGoogleCookie(w, h.googleFlowCookie(), h.google.flowKey, flow); err != nil {
		slog.Error("start google sign-in failed", "error", err)
		googleReturn(w, r, "google_failed", flow.NextPath)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	web.Redirect(w, r, authURL)
}

func (h *Handler) googleCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var flow googleFlow
	ok := false
	if cookie, err := r.Cookie(h.googleFlowCookie()); err == nil {
		flow, ok = openGoogleCookie[googleFlow](h.google.flowKey, cookie.Value)
	}
	// One attempt per flow, whatever its result.
	h.clearGoogleCookie(w, h.googleFlowCookie())

	query := r.URL.Query()
	ip := web.ClientIP(r)
	if !ok || query.Get("state") != flow.State {
		slog.Warn("auth.google_failed", "reason", "invalid_state", "ip", ip)
		googleReturn(w, r, "google_expired", "")
		return
	}
	if reason := query.Get("error"); reason != "" {
		if reason == "access_denied" {
			googleReturn(w, r, "google_cancelled", flow.NextPath)
			return
		}
		slog.Warn("auth.google_failed", "reason", "provider_error", "code", truncateString(reason, 64), "ip", ip)
		googleReturn(w, r, "google_failed", flow.NextPath)
		return
	}

	// Its own quota: when Google is down, failed callbacks must not use up the
	// quota of people signing in with a password from the same office.
	limitKey := "google:" + web.RateLimitIP(ip)
	if !h.googleLimiter.TryAcquire(limitKey) {
		googleReturn(w, r, "google_busy", flow.NextPath)
		return
	}
	identity, err := h.google.exchange(r.Context(), query.Get("code"), flow)
	if err != nil {
		slog.Warn("auth.google_failed", "reason", "exchange", "ip", ip, "error", err)
		googleReturn(w, r, "google_failed", flow.NextPath)
		return
	}
	h.googleLimiter.Release(limitKey)

	if p := web.PrincipalFromContext(r.Context()); p != nil {
		owner, err := h.svc.GoogleOwner(r.Context(), identity.Subject)
		switch {
		case errors.Is(err, ErrGoogleNotLinked):
			h.askToLink(w, r, identity, "")
		case err != nil:
			slog.Error("find google owner failed", "user_id", p.UserID, "error", err)
			googleReturn(w, r, "google_failed", "")
		case owner == p.UserID:
			googleReturn(w, r, "google_linked", "")
		default:
			h.svc.auditGoogleRejection(r.Context(), p.UserID, ErrGoogleIdentityInUse, ip)
			googleReturn(w, r, "google_used", "")
		}
		return
	}

	outcome, err := h.svc.LoginWithGoogle(r.Context(), identity, ip, r.UserAgent(), flow.NextPath)
	switch {
	case errors.Is(err, ErrGoogleNotLinked):
		h.askToLink(w, r, identity, flow.NextPath)
	case errors.Is(err, ErrGoogleAdminAccount):
		googleReturn(w, r, "google_admin", flow.NextPath)
	case err != nil:
		status, msg := loginErrorResponse(err, "")
		web.Render(w, r, status, h.loginPage("", flow.NextPath, msg, ""))
	default:
		h.finishLogin(w, r, outcome, flow.NextPath)
	}
}

func (h *Handler) askToLink(w http.ResponseWriter, r *http.Request, identity GoogleIdentity, nextPath string) {
	err := h.setGoogleCookie(w, h.googleLinkCookie(), h.google.linkKey, pendingGoogleLink{
		Identity: identity,
		NextPath: nextPath,
		Expires:  time.Now().Add(googleFlowTTL),
	})
	if err != nil {
		slog.Error("store pending google link failed", "error", err)
		googleReturn(w, r, "google_failed", nextPath)
		return
	}
	web.Redirect(w, r, "/login/google/link")
}

// linkPageData prepares the linking form. For someone already signed in the
// account is fixed: they can only link their own.
func linkPageData(r *http.Request, link pendingGoogleLink, email, errMsg string) googleLinkVM {
	vm := googleLinkVM{GoogleEmail: link.Identity.Email, Email: email, ErrMsg: errMsg}
	if p := web.PrincipalFromContext(r.Context()); p != nil {
		vm.Email = p.Email
		vm.SignedIn = true
	}
	return vm
}

func (h *Handler) showGoogleLink(w http.ResponseWriter, r *http.Request) {
	link, ok := h.pendingLink(r)
	if !ok {
		googleReturn(w, r, "google_expired", "")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	web.Render(w, r, http.StatusOK, GoogleLinkPage(linkPageData(r, link, link.Identity.Email, "")))
}

func (h *Handler) submitGoogleLink(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	link, ok := h.pendingLink(r)
	if !ok {
		googleReturn(w, r, "google_expired", "")
		return
	}
	if err := r.ParseForm(); err != nil {
		web.Render(w, r, http.StatusBadRequest, GoogleLinkPage(linkPageData(r, link, "", "Permintaan tidak valid.")))
		return
	}
	email := strings.ToLower(strings.TrimSpace(r.FormValue("email")))
	nextPath := link.NextPath
	principal := web.PrincipalFromContext(r.Context())
	if principal != nil {
		email = principal.Email
		nextPath = "/profile/google?notice=google_linked"
	}

	release, ok := h.acquireLoginQuota(w, r, email)
	if !ok {
		web.Render(w, r, http.StatusTooManyRequests, GoogleLinkPage(linkPageData(r, link, email, loginLimitedMessage)))
		return
	}
	outcome, err := h.svc.LinkGoogle(r.Context(), email, r.FormValue("password"), link.Identity, web.ClientIP(r), r.UserAgent(), nextPath)
	if err != nil {
		status, msg := loginErrorResponse(err, email)
		web.Render(w, r, status, GoogleLinkPage(linkPageData(r, link, email, msg)))
		return
	}
	release()

	if outcome.MFAChallengeToken != "" {
		link.ChallengeHash = hashToken(outcome.MFAChallengeToken)
		if err := h.setGoogleCookie(w, h.googleLinkCookie(), h.google.linkKey, link); err != nil {
			slog.Error("store pending google link failed", "error", err)
			googleReturn(w, r, "google_failed", link.NextPath)
			return
		}
	} else {
		h.clearGoogleCookie(w, h.googleLinkCookie())
	}
	h.finishLogin(w, r, outcome, nextPath)
}

// googleNotices are the messages behind ?notice=google_*, shared by the login
// page and the profile page.
func googleNotice(code string) (errMsg, notice string) {
	switch code {
	case "google_linked":
		return "", "Akun Google berhasil terhubung. Selanjutnya Anda cukup memilih Masuk dengan Google."
	case "google_cancelled":
		return "", "Proses dengan Google dibatalkan. Tidak ada yang berubah pada akun Anda."
	case "google_expired":
		return "Proses dengan Google sudah kedaluwarsa atau tidak valid. Silakan coba lagi.", ""
	case "google_failed":
		return "Google sedang tidak dapat dihubungi. Coba lagi nanti; email dan kata sandi tetap dapat dipakai untuk masuk.", ""
	case "google_busy":
		return "Terlalu banyak percobaan lewat Google yang gagal. Tunggu beberapa menit, atau masuk dengan email dan kata sandi.", ""
	case "google_admin":
		return "Akun administrator wajib masuk dengan email dan kata sandi, dan tidak dapat dihubungkan ke Google.", ""
	case "google_used":
		return "Akun Google tersebut sudah terhubung ke akun LMS lain.", ""
	}
	return "", ""
}

func (h *Handler) renderGoogleSettings(w http.ResponseWriter, r *http.Request, status int, errMsg, successMsg string) {
	p := web.PrincipalFromContext(r.Context())
	st, err := h.svc.GetGoogleLink(r.Context(), p.UserID)
	if err != nil {
		slog.Error("load google link failed", "user_id", p.UserID, "error", err)
		web.Render(w, r, http.StatusInternalServerError, web.ErrorPage("500: Kesalahan Sistem", "Gagal memuat status akun Google.", "/profile"))
		return
	}
	web.Render(w, r, status, GoogleSettingsPage(st, p.IsAdmin(), errMsg, successMsg))
}

func (h *Handler) showGoogleSettings(w http.ResponseWriter, r *http.Request) {
	errMsg, notice := googleNotice(r.URL.Query().Get("notice"))
	h.renderGoogleSettings(w, r, http.StatusOK, errMsg, notice)
}

// googleStillLinkedNote warns after a password change that the linked Google
// account keeps working. Someone who knew the old password could have linked
// their own, and a new password alone would not lock them out.
func (h *Handler) googleStillLinkedNote(r *http.Request, userID int64) string {
	if h.google == nil {
		return ""
	}
	st, err := h.svc.GetGoogleLink(r.Context(), userID)
	if err != nil {
		slog.Error("load google link failed", "user_id", userID, "error", err)
		return ""
	}
	if !st.Linked {
		return ""
	}
	account := "Akun Google"
	if st.Email != "" {
		account += " " + st.Email
	}
	return " " + account + " masih terhubung dan bisa dipakai untuk masuk. Bila bukan milik Anda, putuskan dari halaman Profil."
}

func (h *Handler) unlinkGoogle(w http.ResponseWriter, r *http.Request) {
	p := web.PrincipalFromContext(r.Context())
	if err := r.ParseForm(); err != nil {
		h.renderGoogleSettings(w, r, http.StatusBadRequest, "Permintaan tidak valid.", "")
		return
	}
	ip := web.ClientIP(r)
	limitKey := "google_unlink:" + web.RateLimitIP(ip) + ":" + strconv.FormatInt(p.UserID, 10)
	if !h.changeLimiter.TryAcquire(limitKey) {
		w.Header().Set("Retry-After", strconv.Itoa(int(h.changeLimiter.RetryAfter(limitKey).Seconds())+1))
		h.renderGoogleSettings(w, r, http.StatusTooManyRequests, "Terlalu banyak percobaan verifikasi keamanan. Silakan tunggu beberapa menit.", "")
		return
	}
	if err := h.svc.UnlinkGoogle(r.Context(), p.UserID, p.SessionID, r.FormValue("current_password"), ip); err != nil {
		status := http.StatusUnprocessableEntity
		msg := "Kata sandi saat ini tidak sesuai."
		switch {
		case errors.Is(err, ErrInvalidCredentials):
		case errors.Is(err, ErrGoogleNotLinked):
			msg = "Tidak ada akun Google yang terhubung."
		default:
			slog.Error("unlink google failed", "user_id", p.UserID, "error", err)
			status = http.StatusInternalServerError
			msg = "Gagal memutus akun Google."
		}
		h.renderGoogleSettings(w, r, status, msg, "")
		return
	}
	h.changeLimiter.Reset(limitKey)
	h.renderGoogleSettings(w, r, http.StatusOK, "", "Akun Google telah diputus dan sesi di perangkat lain diakhiri. Gunakan email dan kata sandi untuk masuk berikutnya.")
}
