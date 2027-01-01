package login

import (
	"context"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/yogasw/wick/internal/entity"
)

const (
	sensitiveTTL     = 5 * time.Minute
	advancedGrantTTL = 24 * time.Hour
)

var pluginGate = regexp.MustCompile("^plugin:[a-z0-9][a-z0-9_-]{0,63}$")

func builtinSensitiveGate(g string) bool {
	return g == "webtty" || g == "provider-terminal" || g == "admin-advanced" || g == "admin-policy"
}

func (m *Middleware) registeredSensitiveGate(g string) bool {
	if builtinSensitiveGate(g) {
		return true
	}
	m.sensitiveMu.Lock()
	defer m.sensitiveMu.Unlock()
	return m.sensitiveGates[g]
}

func sensitiveRouteGate(r *http.Request) string {
	p := path.Clean(r.URL.Path)
	// Returning from impersonation is not an admin operation; the handler
	// separately validates the signed return ticket. Never trap that session.
	if p == "/admin/impersonate/stop" && r.Method == http.MethodPost {
		return ""
	}
	if p == "/tools/webtty" || strings.HasPrefix(p, "/tools/webtty/") {
		return "webtty"
	}
	s := strings.Split(strings.TrimPrefix(p, "/"), "/")
	if len(s) >= 7 && s[0] == "tools" && s[1] == "agents" && s[2] == "api" && s[3] == "providers" {
		if s[6] == "terminal" && !(len(s) == 7 && r.Method == "GET") {
			return "provider-terminal"
		}
		if s[6] == "logintty" && len(s) >= 8 && (s[7] == "ws" || s[7] == "start" || s[7] == "extend" || s[7] == "kill" || s[7] == "logout" || s[7] == "apikey") {
			return "provider-terminal"
		}
	}
	if p == "/admin/advanced/authentication" || p == "/admin/advanced/sso" || strings.HasPrefix(p, "/admin/advanced/sso/") || p == "/admin/variables" || strings.HasPrefix(p, "/admin/variables/") {
		return "admin-policy"
	}
	if p == "/admin" || strings.HasPrefix(p, "/admin/") {
		return "admin-advanced"
	}
	return ""
}

// All admin routes (including policy and admin plugin pages) share a
// session-bound proof. Terminal scopes remain distinct and short-lived.
func sensitiveGrantScope(gate string) string {
	if gate == "admin-policy" || pluginGate.MatchString(gate) {
		return "admin-advanced"
	}
	return gate
}
func sensitiveGrantKey(r *http.Request, uid, gate string) string {
	return uid + "\x00" + sessionBinding(r) + "\x00" + sensitiveGrantScope(gate)
}
func (m *Middleware) sensitiveGrant(r *http.Request, uid, gate string) bool {
	if sessionBinding(r) == "" {
		return false
	}
	m.sensitiveMu.Lock()
	defer m.sensitiveMu.Unlock()
	k := sensitiveGrantKey(r, uid, gate)
	return time.Now().Before(m.sensitiveGrants[k])
}
func (m *Middleware) markSensitiveGrant(r *http.Request, uid, gate string) bool {
	if sessionBinding(r) == "" {
		return false
	}
	m.sensitiveMu.Lock()
	defer m.sensitiveMu.Unlock()
	if m.sensitiveGrants == nil {
		m.sensitiveGrants = map[string]time.Time{}
	}
	now := time.Now()
	for k, v := range m.sensitiveGrants {
		if !now.Before(v) {
			delete(m.sensitiveGrants, k)
		}
	}
	if len(m.sensitiveGrants) >= 10000 {
		return false
	}
	ttl := sensitiveTTL
	if sensitiveGrantScope(gate) == "admin-advanced" {
		ttl = advancedGrantTTL
	}
	m.sensitiveGrants[sensitiveGrantKey(r, uid, gate)] = now.Add(ttl)
	return true
}

// RequireSensitivePasskey is called after authorization, including by
// dynamically mounted admin-only plugin routes. It does not confer admin
// access. Every request, including websocket upgrades, must pass this check.
func (m *Middleware) RequireSensitivePasskey(w http.ResponseWriter, r *http.Request, gate string) bool {
	u := GetUser(r.Context())
	if u == nil || !u.Approved || sessionBinding(r) == "" || IsScopedPrincipal(r.Context()) {
		http.Error(w, "Browser session required", 401)
		return false
	}
	if _, ok := MachineCaller(r.Context()); ok {
		http.Error(w, "Browser session required", 401)
		return false
	}
	if _, err := r.Cookie(impersonatorCookieName); err == nil {
		http.Error(w, "Sensitive access unavailable while impersonating", 403)
		return false
	}
	if !builtinSensitiveGate(gate) {
		if !pluginGate.MatchString(gate) {
			http.Error(w, "Invalid sensitive gate", 403)
			return false
		}
		m.sensitiveMu.Lock()
		if m.sensitiveGates == nil {
			m.sensitiveGates = map[string]bool{}
		}
		if len(m.sensitiveGates) >= 4096 && !m.sensitiveGates[gate] {
			m.sensitiveMu.Unlock()
			http.Error(w, "Sensitive gate unavailable", 503)
			return false
		}
		m.sensitiveGates[gate] = true
		m.sensitiveMu.Unlock()
	}
	// Only the existing explicit host-level recovery override can suspend this
	// step-up. A dashboard preference is not a recovery bypass.
	if recovery, ok := m.secrets.(interface{ SensitivePasskeyRecoveryOverride() bool }); ok && recovery.SensitivePasskeyRecoveryOverride() {
		return true
	}
	if m.svc == nil || m.svc.repo == nil {
		http.Error(w, "Passkey policy unavailable", 503)
		return false
	}
	var n int64
	if err := m.svc.repo.db.WithContext(r.Context()).Model(&entity.Passkey{}).Where("user_id = ?", u.ID).Count(&n).Error; err != nil {
		http.Error(w, "Passkey policy unavailable", 503)
		return false
	}
	if n == 0 {
		policy, ok := m.secrets.(interface{ SensitivePasskeyRequired(string) bool })
		// Once passkeys are enabled, all admin routes require enrollment.
		// A fresh installation with passkeys disabled must still let an
		// admin enable the feature before enrolling.
		passkeys, enabled := m.secrets.(interface{ PasskeyEnabled() bool })
		adminRequired := isAdminSensitiveGate(gate) && enabled && passkeys.PasskeyEnabled()
		if !adminRequired && (!ok || !policy.SensitivePasskeyRequired(gate)) {
			return true
		}
		w.Header().Set("Cache-Control", "no-store")
		if r.Method == "GET" && strings.Contains(r.Header.Get("Accept"), "text/html") && r.Header.Get("Upgrade") == "" {
			http.Redirect(w, r, "/profile/passkeys?required=1", http.StatusSeeOther)
			return false
		}
		w.Header().Set("X-Wick-Passkey-Enrol", "1")
		http.Error(w, "Register a passkey in Profile before using this feature", http.StatusPreconditionRequired)
		return false
	}
	if m.sensitiveGrant(r, u.ID, gate) {
		return true
	}
	next := r.URL.RequestURI()
	if r.Method != http.MethodGet {
		next = "/admin"
		if gate == "admin-policy" {
			next = "/admin/variables"
		}
		if gate == "webtty" {
			next = "/tools/webtty/"
		}
		if gate == "provider-terminal" {
			next = "/tools/agents/providers"
		}
	}
	verify := "/auth/passkey/verify?gate=" + url.QueryEscape(gate) + "&next=" + url.QueryEscape(safeNext(next))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Wick-Sensitive-Passkey", gate)
	w.Header().Set("X-Wick-Verify-URL", verify)
	if r.Method == "GET" && strings.Contains(r.Header.Get("Accept"), "text/html") && r.Header.Get("Upgrade") == "" {
		http.Redirect(w, r, verify, http.StatusSeeOther)
		return false
	}
	http.Error(w, "Fresh passkey verification required for "+gate, http.StatusPreconditionRequired)
	return false
}

type sensitiveCheckedKey struct{}

func SensitiveGateChecked(ctx context.Context, gate string) bool {
	v, _ := ctx.Value(sensitiveCheckedKey{}).(string)
	return v == gate
}

func isAdminSensitiveGate(gate string) bool {
	return gate == "admin-policy" || gate == "admin-advanced"
}

func AdminSensitiveGate(r *http.Request) string {
	gate := sensitiveRouteGate(r)
	if isAdminSensitiveGate(gate) {
		return gate
	}
	return ""
}
