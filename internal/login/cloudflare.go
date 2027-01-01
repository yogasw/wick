package login

import (
	"context"
	"errors"
	"net/http"

	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/login/view"
)

// WithCloudflareLogin redirects a browser arriving at Wick's home after
// Cloudflare Access authentication to the same verified login flow. API and
// public plugin routes are not converted into browser sessions.
func (h *Handler) WithCloudflareLogin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/" && GetUser(r.Context()) == nil &&
			h.sso.Enabled(entity.SSOProviderCloudflare) && r.Header.Get("Cf-Access-Jwt-Assertion") != "" {
			http.Redirect(w, r, "/auth/login", http.StatusFound)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (h *Handler) loginCloudflare(w http.ResponseWriter, r *http.Request) {
	if err := http.NewCrossOriginProtection().Check(r); err != nil {
		http.Error(w, "cross-site request refused", http.StatusForbidden)
		return
	}
	assertion := r.Header.Get("Cf-Access-Jwt-Assertion")
	identity, err := h.sso.CloudflareEmail(r.Context(), assertion)
	if err != nil {
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusUnauthorized)
		h.renderLogin(w, r, "Cloudflare Access authentication failed. Sign in through the protected domain.")
		return
	}
	if !h.sso.Enabled(entity.SSOProviderCloudflare) || !h.sso.IsEmailAllowed(entity.SSOProviderCloudflare, identity.Email) {
		h.cloudflareDenied(w, r, identity.Email)
		return
	}
	// Cloudflare is an identity proof only. No signup, role change or automatic
	// approval: Wick's existing account and approval state are authoritative.
	user, err := h.approvedCloudflareUser(r.Context(), identity.Email)
	if err != nil || user == nil || !user.Approved {
		h.cloudflareDenied(w, r, identity.Email)
		return
	}
	if err := h.midd.setCloudflareSession(w, r, user.ID, h.svc.GetUserFilterTagIDs(r.Context(), user.ID), h.secureCookie(), assertion, identity); err != nil {
		h.renderLogin(w, r, "Could not start your session. Please try again.")
		return
	}
	h.svc.RecordLogin(r.Context(), user.ID)
	h.syncThemeCookie(w, user)
	http.Redirect(w, r, h.consumeAfterLogin(w, r), http.StatusSeeOther)
}

func (h *Handler) approvedCloudflareUser(ctx context.Context, email string) (*entity.User, error) {
	user, err := h.svc.GetUserByEmail(ctx, email)
	if err != nil || user == nil || !user.Approved {
		return nil, errors.New("account not approved")
	}
	return user, nil
}

func (h *Handler) cloudflareDenied(w http.ResponseWriter, r *http.Request, verifiedEmail string) {
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusForbidden)
	_, googleEnabled := h.googleOAuth()
	view.CloudflareDeniedPage(verifiedEmail, !h.ssoRequired(), googleEnabled).Render(r.Context(), w)
}
