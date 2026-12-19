package admin

import (
	"github.com/yogasw/wick/internal/admin/view"
	"github.com/yogasw/wick/internal/login"
	"github.com/yogasw/wick/internal/sso"
	"net/http"
	"os"
	"strings"

	"github.com/rs/zerolog/log"
)

// ── Configs hub ──────────────────────────────────────────────

func (h *Handler) configsHubPage(w http.ResponseWriter, r *http.Request) {
	view.ConfigsHubPage(login.GetUser(r.Context()), isTermuxHost()).Render(r.Context(), w)
}

func isTermuxHost() bool {
	if os.Getenv("PREFIX") == "" {
		return false
	}
	_, err := os.Stat("/data/data/com.termux/files/usr")
	return err == nil
}

// ── SSO ──────────────────────────────────────────────────────

func (h *Handler) ssoPage(w http.ResponseWriter, r *http.Request) {
	rows := h.sso.List()
	callbackURL := h.configs.AppURL() + sso.CallbackPath
	tags, _ := h.repo.ListTags(r.Context())
	view.SSOPage(rows, callbackURL, login.GetUser(r.Context()), tags).Render(r.Context(), w)
}

func (h *Handler) updateSSO(w http.ResponseWriter, r *http.Request) {
	if err := http.NewCrossOriginProtection().Check(r); err != nil {
		http.Error(w, "cross-site request refused", http.StatusForbidden)
		return
	}
	provider := r.PathValue("provider")
	clientID := r.FormValue("client_id")
	enabled := r.FormValue("enabled") == "true"
	clientSecret := r.FormValue("client_secret")
	allowedDomains := r.FormValue("allowed_domains")

	// Empty client_secret means "keep the current value" — don't blank
	// out a stored secret just because the form submitted blank.
	if clientSecret == "" {
		if existing, ok := h.sso.Get(provider); ok {
			clientSecret = existing.ClientSecret
		}
	}

	in := sso.UpdateInput{
		ClientID:             clientID,
		CloudflareTeamDomain: r.FormValue("cloudflare_team_domain"),
		CloudflareAudience:   r.FormValue("cloudflare_audience"),
		ClientSecret:         clientSecret,
		Enabled:              enabled,
		AllowedDomains:       allowedDomains,
		AutoApproveDomains:   r.FormValue("auto_approve_domains"),
		AutoApproveTags:      strings.Join(r.Form["auto_approve_tags"], ","),
		DisableAutoRegister:  r.FormValue("auto_register") != "true",
	}
	if err := h.sso.Update(r.Context(), provider, in); err != nil {
		log.Ctx(r.Context()).Error().Msgf("update sso %s: %s", provider, err.Error())
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/admin/advanced/sso", http.StatusFound)
}
