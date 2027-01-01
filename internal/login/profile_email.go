package login

import (
	"context"
	"errors"
	"net/http"
	"net/mail"
	"strings"

	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/login/view"
	"github.com/yogasw/wick/internal/pkg/ui"
)

// profileEmailMode distinguishes a local login identifier from an email that
// can be used as an SSO identity. Never let a password user claim an unverified
// external identity while SSO is configured.
func (h *Handler) profileEmailMode() string {
	if h.sso != nil && h.sso.Enabled(entity.SSOProviderCloudflare) {
		return "cloudflare"
	}
	if h.ssoRequired() || (h.sso != nil && h.sso.Enabled(entity.SSOProviderGoogle)) {
		return "managed"
	}
	return "local"
}

func normalizeProfileEmail(raw string) (string, error) {
	email := strings.ToLower(strings.TrimSpace(raw))
	address, err := mail.ParseAddress(email)
	if err != nil || len(email) > 254 || address.Address != email {
		return "", errors.New("Enter a valid email address.")
	}
	return email, nil
}

// authenticateEmailChange checks current credentials against the same account,
// rather than accepting an identity or user ID supplied by the form.
func (s *Service) authenticateEmailChange(ctx context.Context, user *entity.User, password string) (*entity.User, error) {
	if user == nil || !user.Approved || password == "" {
		return nil, ErrInvalidCredentials
	}
	current, err := s.LoginWithPassword(ctx, user.Email, password)
	if err != nil || current.ID != user.ID || !current.Approved {
		return nil, ErrInvalidCredentials
	}
	return current, nil
}

// saveProfileEmail only updates the login address of the re-authenticated
// account. The optimistic predicate prevents overwriting a concurrent
// password, role, approval or email change. The unique index is the final
// duplicate-email guard even when two updates race.
func (s *Service) saveProfileEmail(ctx context.Context, current *entity.User, email string) error {
	if s.adminEmails[email] && !current.IsAdmin() {
		return errors.New("That email is reserved for an administrator.")
	}
	var duplicates int64
	if err := s.repo.db.WithContext(ctx).Model(&entity.User{}).
		Where("LOWER(email) = ? AND id <> ?", email, current.ID).Count(&duplicates).Error; err != nil {
		return errors.New("Unable to check the new email. Try again.")
	}
	if duplicates != 0 {
		return errors.New("That email is already in use.")
	}
	result := s.repo.db.WithContext(ctx).Model(&entity.User{}).
		Where("id = ? AND email = ? AND updated_at = ? AND approved = ?", current.ID, current.Email, current.UpdatedAt, true).
		Update("email", email)
	if result.Error != nil || result.RowsAffected != 1 {
		return errors.New("Unable to change email. The account or address may have changed; reload and try again.")
	}
	return nil
}

func (h *Handler) changeProfileEmail(w http.ResponseWriter, r *http.Request) {
	if err := http.NewCrossOriginProtection().Check(r); err != nil {
		http.Error(w, "cross-site request refused", http.StatusForbidden)
		return
	}
	if _, err := r.Cookie(impersonatorCookieName); err == nil {
		http.Error(w, "Email changes are unavailable while impersonating.", http.StatusForbidden)
		return
	}
	user := GetUser(r.Context())
	if user == nil || !user.Approved {
		http.Error(w, "authentication required", http.StatusForbidden)
		return
	}
	opts := h.profileOptions(r, ui.ProfileTabAccount)
	opts.EditEmail = true
	showError := func(message string) {
		opts.EmailError = message
		w.Header().Set("Cache-Control", "no-store")
		view.ProfilePage(user, opts).Render(r.Context(), w)
	}
	email, err := normalizeProfileEmail(r.FormValue("email"))
	if err != nil {
		showError(err.Error())
		return
	}
	opts.NewEmail = email
	current, err := h.svc.authenticateEmailChange(r.Context(), user, r.FormValue("current_password"))
	if err != nil {
		showError("Current Wick password is incorrect or not set.")
		return
	}
	if email == current.Email {
		showError("Enter a different email address.")
		return
	}
	switch h.profileEmailMode() {
	case "cloudflare":
		// The new email must come from the signed application assertion,
		// never an email from a request header or the form alone.
		identity, err := h.sso.CloudflareEmail(r.Context(), r.Header.Get("Cf-Access-Jwt-Assertion"))
		if err != nil || identity.Email != email || !h.sso.IsEmailAllowed(entity.SSOProviderCloudflare, email) {
			showError("The new email must match your verified Cloudflare Access identity and allowed domains.")
			return
		}
	case "managed":
		showError("A verified new SSO identity is required. Contact your administrator.")
		return
	}
	if err := h.svc.saveProfileEmail(r.Context(), current, email); err != nil {
		showError(err.Error())
		return
	}
	http.Redirect(w, r, "/profile?email=1", http.StatusSeeOther)
}
