package admin

import (
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/yogasw/wick/internal/admin/view"
	"github.com/yogasw/wick/internal/configs"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/login"
	serviceplugin "github.com/yogasw/wick/internal/services/plugin"
	"github.com/yogasw/wick/internal/sso"

	"github.com/rs/zerolog/log"
)

// ── Configs hub ──────────────────────────────────────────────

func (h *Handler) configsHubPage(w http.ResponseWriter, r *http.Request) {
	view.ConfigsHubPage(login.GetUser(r.Context()), isTermuxHost(), serviceplugin.Default().AdminPages()).Render(r.Context(), w)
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
	tab := r.URL.Query().Get("tab")
	ready := make(map[string]bool, len(rows))
	for _, row := range rows {
		ready[row.Provider] = h.sso.Enabled(row.Provider)
	}
	if _, ok := ready[tab]; !ok {
		tab = "overview"
	}
	var policy []entity.Config
	for _, row := range h.configs.List() {
		switch row.Key {
		case configs.KeySSORequired:
			row.Value = strconv.FormatBool(h.configs.SSORequired())
		case configs.KeyPasskeyEnabled:
			row.Value = strconv.FormatBool(h.configs.PasskeyEnabled())
		default:
			continue
		}
		policy = append(policy, row)
	}
	view.SSOPage(rows, callbackURL, login.GetUser(r.Context()), tags, view.SSOSettings{
		Tab: tab, Policy: policy, Ready: ready, Required: h.configs.SSORequired(),
		CanRequire: h.sso.AnyEnabled(), Saved: r.URL.Query().Get("saved") == "1",
		PasskeyEnabled: h.configs.PasskeyEnabled(), ReverifyHours: h.configs.PasskeyReverifyHours(),
		PeriodicReverify: h.configs.PasskeyPeriodicReverify(),
		PasskeyRequired:  h.configs.PasskeyRequired(), PasskeyRequiredEnv: passkeyRequiredEnv(),
		PasskeyLogin: h.configs.PasskeyLoginEnabled(),
		Error:        r.URL.Query().Get("error"),
	}).Render(r.Context(), w)
}

func passkeyRequiredEnv() string {
	if name, _, ok := configs.EnvOverrideFor(configs.KeyPasskeyRequired); ok {
		return name
	}
	return ""
}

func (h *Handler) updateSSOPolicy(w http.ResponseWriter, r *http.Request) {
	if err := http.NewCrossOriginProtection().Check(r); err != nil {
		http.Error(w, "cross-site request refused", http.StatusForbidden)
		return
	}
	key, value := r.FormValue("key"), strings.TrimSpace(r.FormValue("value"))
	if key == configs.KeyPasskeyReverifyHours {
		if value == "" {
			value = strconv.Itoa(configs.DefaultPasskeyReverifyHours)
		}
	} else if (key != configs.KeySSORequired && key != configs.KeyPasskeyEnabled && key != configs.KeyPasskeyRequired && key != configs.KeyPasskeyLogin && key != configs.KeyPasskeyPeriodicReverify) || (value != "true" && value != "false") {
		http.Error(w, "invalid sign-in setting", http.StatusBadRequest)
		return
	}
	if err := h.setAdminVariable(r, key, value); err != nil {
		if key == configs.KeyPasskeyRequired || key == configs.KeyPasskeyLogin {
			// Shown on the page next to the switch rather than as a bare 400.
			http.Redirect(w, r, "/admin/advanced/authentication?tab=overview&error="+url.QueryEscape(err.Error()), http.StatusSeeOther)
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/admin/advanced/authentication?tab=overview&saved=1", http.StatusSeeOther)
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
	// Do not let an administrator disable the last configured provider
	// while the effective policy requires SSO.
	if h.configs.SSORequired() && h.sso.Enabled(provider) {
		other := entity.SSOProviderGoogle
		if provider == entity.SSOProviderGoogle {
			other = entity.SSOProviderCloudflare
		}
		removesProvider := !enabled || (provider == entity.SSOProviderGoogle && (clientID == "" || clientSecret == ""))
		if removesProvider && !h.sso.Enabled(other) {
			http.Error(w, "make SSO optional before disabling the last configured provider", http.StatusBadRequest)
			return
		}
	}
	if err := h.sso.Update(r.Context(), provider, in); err != nil {
		log.Ctx(r.Context()).Error().Msgf("update sso %s: %s", provider, err.Error())
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, "/admin/advanced/authentication?tab="+provider+"&saved=1", http.StatusSeeOther)
}
