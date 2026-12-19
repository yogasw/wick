package login

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/yogasw/wick/internal/appname"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/pkg/ui"
	"github.com/yogasw/wick/internal/sso"
)

type contextKey string

const contextKeyUser contextKey = "login_user"
const contextKeyUserTagIDs contextKey = "login_user_tag_ids"
const contextKeyScoped contextKey = "login_user_scoped"

// GetUser retrieves the authenticated user from context. Returns nil if not logged in.
func GetUser(ctx context.Context) *entity.User {
	u, _ := ctx.Value(contextKeyUser).(*entity.User)
	return u
}

// GetUserTagIDs retrieves the filter tag IDs for the authenticated user from
// context. Populated by the Session middleware from the encrypted cookie.
func GetUserTagIDs(ctx context.Context) []string {
	ids, _ := ctx.Value(contextKeyUserTagIDs).([]string)
	return ids
}

// WithUser stamps a user + filter-tag-ID set onto the context using
// the same keys the cookie-session middleware does. Useful for
// non-cookie auth paths (MCP bearer middleware, OAuth) that need
// downstream code (`login.GetUser`, `login.GetUserTagIDs`,
// `Service.CanAccessTool`) to behave identically.
func WithUser(ctx context.Context, user *entity.User, tagIDs []string) context.Context {
	ctx = context.WithValue(ctx, contextKeyUser, user)
	ctx = context.WithValue(ctx, contextKeyUserTagIDs, tagIDs)
	return ctx
}

// WithScopedUser is WithUser for a principal whose reach was deliberately
// NARROWED before it got here — today that means a sub-agent token, whose
// tag slice is already the intersection of its triggering user's tags with
// its profile's allow list.
//
// The distinction matters because tags are not the only way to reach a row:
// a row's creator reaches it by ownership too (see connectors.OwnsConnector).
// For the human who is chatting that is right — it is their own row. For a
// sub-agent it is not: the child would inherit every row its parent ever
// created regardless of the profile's allow list, which is precisely what
// the narrowing exists to prevent.
//
// So ownership-based access asks IsScopedPrincipal first. Absent marker =
// unscoped, which keeps every pre-existing caller behaving as before.
func WithScopedUser(ctx context.Context, user *entity.User, tagIDs []string) context.Context {
	return context.WithValue(WithUser(ctx, user, tagIDs), contextKeyScoped, true)
}

// IsScopedPrincipal reports whether this request's principal arrived with an
// already-narrowed reach, and must therefore NOT be widened by ownership.
func IsScopedPrincipal(ctx context.Context) bool {
	scoped, _ := ctx.Value(contextKeyScoped).(bool)
	return scoped
}

type machineCallerKey struct{}

// WithMachineCaller marks a request made in-process by a machine on a
// user's behalf — today a plugin calling wick's REST API through the Host
// API ("plugin:<key>"). Surfaces that treat token requests differently from
// the browser UI (the per-project ticket REST toggle, the "api" actor on
// webhooks) treat this mark like a bearer token. Only server code can set
// it: it lives on the context, never in a header.
func WithMachineCaller(ctx context.Context, label string) context.Context {
	return context.WithValue(ctx, machineCallerKey{}, label)
}

// MachineCaller returns the label WithMachineCaller set, if any.
func MachineCaller(ctx context.Context) (string, bool) {
	l, ok := ctx.Value(machineCallerKey{}).(string)
	return l, ok && l != ""
}

// SecretProvider is the minimal interface Middleware needs to read the
// current session-signing secret + first-login state. configs.Service
// satisfies it.
type SecretProvider interface {
	SessionSecret() string
	AdminPasswordChanged() bool
}

type Middleware struct {
	svc     *Service
	secrets SecretProvider
	sso     *sso.Service

	// passkeyOwners caches "does this user own a passkey" for the
	// re-verification gate, which runs on every request. Registration and
	// removal invalidate the entry; the TTL covers other writers.
	passkeyMu     sync.Mutex
	passkeyOwners map[string]passkeyOwnerEntry
}

type passkeyOwnerEntry struct {
	has bool
	at  time.Time
}

func NewMiddleware(svc *Service, secrets SecretProvider) *Middleware {
	return &Middleware{svc: svc, secrets: secrets}
}

// sessionCookieName is per-app so two wick builds served from the same
// host but different ports (e.g. localhost:9425 wick-agent + localhost:9999
// wick-lab dev) don't share one session jar — cookies ignore port, so a
// shared name meant logging out of one logged out the other. Suffixing the
// resolved app brand keeps each instance's session independent. Computed
// lazily (not a package-init var) so it reads appname.Resolve() after the
// server has settled its working dir / ldflag rather than at import time.
func sessionCookieName() string {
	slug := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			return r
		default:
			return -1
		}
	}, appname.Resolve())
	if slug == "" {
		return "_st_sess"
	}
	return "_st_sess_" + slug
}

const guestThemeCookie = "_st_theme"

// Session decrypts the AES-GCM session cookie and populates the user and
// their filter tag IDs into the request context. Tampered or expired cookies
// are wiped. For guests (no session), it reads the guest theme cookie.
func (m *Middleware) Session(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie(sessionCookieName())
		if err != nil {
			var g ui.GuestTheme
			if tc, err2 := r.Cookie(guestThemeCookie); err2 == nil {
				g = parseGuestThemeCookie(tc.Value)
			} else {
				g = ui.GuestTheme{
					Current: ui.DefaultTheme,
					Light:   ui.DefaultLightTheme,
					Dark:    ui.DefaultDarkTheme,
				}
			}
			ctx := ui.WithGuestTheme(r.Context(), g)
			ctx = ui.WithTheme(ctx, g.Current)
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		payload, err := decryptSessionPayload(m.secrets.SessionSecret(), cookie.Value)
		if err != nil {
			clearCookie(w)
			next.ServeHTTP(w, r)
			return
		}
		if !m.sessionAllowed(r, payload.Auth) {
			// A Cloudflare-bound session that does not match THIS request
			// (no assertion on an Access-bypassed path, a sibling Access
			// application, a rotated token) is ignored, not wiped: wiping it
			// would log the user out of every other tab. The cookie cannot
			// authenticate without the matching assertion, and the next
			// Access-protected login replaces it.
			if payload.Auth.Method != "cloudflare" {
				clearCookie(w)
			}
			next.ServeHTTP(w, r)
			return
		}
		userID, tagIDs := payload.UID, payload.Tags

		user, err := m.svc.GetUserByID(r.Context(), userID)
		if err != nil || (payload.Auth.Method == "cloudflare" && (!user.Approved || !strings.EqualFold(user.Email, payload.Auth.Email))) {
			clearCookie(w)
			next.ServeHTTP(w, r)
			return
		}
		if m.passkeyReverifyDue(r.Context(), payload.Auth, user) && !passkeyGateExempt(r.URL.Path) {
			// The session is valid but its passkey proof is too old. Pages
			// go to the verify screen; anything else gets a plain 401 so a
			// fetch/htmx call does not render the verify page inside a widget.
			if r.Method == http.MethodGet && strings.Contains(r.Header.Get("Accept"), "text/html") {
				http.Redirect(w, r, "/auth/passkey/verify?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
				return
			}
			w.Header().Set("X-Wick-Passkey-Required", "1")
			http.Error(w, "passkey verification required", http.StatusUnauthorized)
			return
		}
		ctx := context.WithValue(r.Context(), contextKeyUser, user)
		ctx = context.WithValue(ctx, contextKeyUserTagIDs, tagIDs)
		ctx = ui.WithTheme(ctx, ui.EffectiveTheme(user.Metadata.Theme))
		ctx = ui.WithViewerID(ctx, user.ID)
		ctx = ui.WithUIScale(ctx, user.Metadata.UIScaleOrDefault())
		if b := user.Metadata.SkinButton; b != nil {
			ctx = ui.WithSkinButton(ctx, b.X, b.Y)
		}
		// Surface an active "view as" session so every page can warn about it.
		// An admin who forgets they switched misreads every permission and
		// every empty list they see, so the banner is not optional decoration.
		if c, cerr := r.Cookie(impersonatorCookieName); cerr == nil && c.Value != "" {
			ctx = ui.WithImpersonation(ctx, ui.ImpersonationInfo{
				Active:   true,
				ActingAs: displayNameOf(user),
			})
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// RequireAuth redirects to /auth/login if there is no authenticated, approved user.
//
// First-login enforcement: admins land on /profile/setup until they
// rotate the auto-generated password (admin_password_changed=false).
// The setup form itself + POST endpoint are exempt so the user can
// actually complete the flow.
func (m *Middleware) RequireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user := GetUser(r.Context())
		if user == nil {
			http.Redirect(w, r, "/auth/login", http.StatusFound)
			return
		}
		if !user.Approved {
			http.Redirect(w, r, "/auth/pending", http.StatusFound)
			return
		}
		if user.IsAdmin() && !m.secrets.AdminPasswordChanged() && !isSetupExempt(r.URL.Path) {
			http.Redirect(w, r, "/profile/setup", http.StatusFound)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// isSetupExempt covers the routes that must stay reachable while the
// admin is being forced through /profile/setup. Logout is included so
// a stuck admin can always escape; the setup endpoints themselves are
// the only way to clear the flag.
func isSetupExempt(path string) bool {
	switch path {
	case "/profile/setup", "/auth/logout":
		return true
	}
	return false
}

// ToolMeta is the minimal info RequireToolAccess needs about each tool.
// Declared here so the login package doesn't import ui (avoids a cycle).
type ToolMeta struct {
	Path              string
	DefaultVisibility entity.ToolVisibility
}

// RequireToolAccess enforces per-tool visibility on requests under /tools/.
// For each request it finds the tool whose Path is the longest prefix of
// the request URL, then calls Service.CanAccessTool. Public tools let
// anyone through; Private tools require an approved login, plus a
// matching tag when the tool has required tags set. Session must have
// already populated the user in context.
func (m *Middleware) RequireToolAccess(tools []ToolMeta) func(http.Handler) http.Handler {
	byPath := make(map[string]ToolMeta, len(tools))
	for _, t := range tools {
		byPath[t.Path] = t
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			user := GetUser(r.Context())
			tool, ok := matchTool(r.URL.Path, byPath, tools)
			if !ok {
				// Unknown /tools/... path: render the same custom 404
				// as the rest of the app instead of Go's default plain
				// text http.NotFound from toolsMux.
				ui.RenderNotFound(w, r, user, http.StatusNotFound)
				return
			}
			if m.svc.CanAccessTool(r.Context(), user, tool.Path, tool.DefaultVisibility) {
				next.ServeHTTP(w, r)
				return
			}
			if user == nil {
				http.Redirect(w, r, "/auth/login", http.StatusFound)
				return
			}
			if !user.Approved {
				http.Redirect(w, r, "/auth/pending", http.StatusFound)
				return
			}
			// Approved user without matching tags — render the same
			// 404 page as a missing tool so existence can't be inferred.
			ui.RenderNotFound(w, r, user, http.StatusNotFound)
		})
	}
}

func matchTool(urlPath string, byPath map[string]ToolMeta, tools []ToolMeta) (ToolMeta, bool) {
	if t, ok := byPath[urlPath]; ok {
		return t, true
	}
	var best ToolMeta
	var bestLen int
	for _, t := range tools {
		if len(t.Path) > bestLen && hasToolPrefix(urlPath, t.Path) {
			best = t
			bestLen = len(t.Path)
		}
	}
	return best, bestLen > 0
}

func hasToolPrefix(s, prefix string) bool {
	if len(s) <= len(prefix) {
		return false
	}
	if s[:len(prefix)] != prefix {
		return false
	}
	return s[len(prefix)] == '/'
}

// RequireJobAccess enforces per-job visibility on /jobs/{key} requests.
// It reuses the ToolPermission table (stored under "/jobs/{key}") and
// CanAccessTool logic. Session + RequireAuth must have run first.
func (m *Middleware) RequireJobAccess(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user := GetUser(r.Context())
		key := r.PathValue("key")
		if !m.svc.CanAccessTool(r.Context(), user, "/jobs/"+key, entity.VisibilityPrivate) {
			ui.RenderNotFound(w, r, user, http.StatusNotFound)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// RequireAdmin returns 403 if the user is not an admin.
func (m *Middleware) RequireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user := GetUser(r.Context())
		if user == nil || !user.IsAdmin() {
			http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// SetSessionCookie encrypts {userID, tagIDs} with AES-256-GCM and writes
// the result as an HttpOnly cookie. Callers should fetch filter tag IDs via
// svc.GetUserFilterTagIDs before calling this.
func (m *Middleware) SetSessionCookie(w http.ResponseWriter, userID string, tagIDs []string, secure bool) {
	m.setSessionCookie(w, userID, tagIDs, secure, sessionAuth{})
}

// SetSSOSessionCookie marks a session as established by a verified SSO provider.
func (m *Middleware) SetSSOSessionCookie(w http.ResponseWriter, userID string, tagIDs []string, secure bool) {
	m.setSessionCookie(w, userID, tagIDs, secure, sessionAuth{Method: "sso"})
}

func (m *Middleware) setSessionCookie(w http.ResponseWriter, userID string, tagIDs []string, secure bool, auth sessionAuth) {
	auth.LoginAt = time.Now().Unix()
	value, err := encryptSession(m.secrets.SessionSecret(), userID, tagIDs, sessionTTL, auth)
	if err != nil {
		return
	}
	m.writeSessionCookie(w, value, secure)
}

func (m *Middleware) writeSessionCookie(w http.ResponseWriter, value string, secure bool) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName(),
		Value:    value,
		Path:     "/",
		MaxAge:   int(sessionTTL.Seconds()),
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
}

// The assertion was verified at sign-in. Binding its hash and signed expiry
// into the encrypted Wick session prevents the cookie alone from authenticating
// a direct-origin request. Access token rotation requires a new sign-in.
func (m *Middleware) setCloudflareSession(w http.ResponseWriter, userID string, tagIDs []string, secure bool, assertion string, identity sso.AccessIdentity) {
	m.setSessionCookie(w, userID, tagIDs, secure, sessionAuth{Method: "cloudflare", AssertionHash: assertionHash(assertion), AssertionExpiry: identity.ExpiresAt.Unix(), Email: identity.Email, Issuer: identity.Issuer, Audience: identity.Audience})
}

func assertionHash(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func (m *Middleware) sessionAllowed(r *http.Request, auth sessionAuth) bool {
	if auth.Method == "cloudflare" {
		if m.sso != nil {
			p, ok := m.sso.Get(entity.SSOProviderCloudflare)
			if !ok || !m.sso.Enabled(entity.SSOProviderCloudflare) || p.CloudflareTeamDomain != auth.Issuer || p.CloudflareAudience != auth.Audience || !m.sso.IsEmailAllowed(entity.SSOProviderCloudflare, auth.Email) {
				return false
			}
		}
		raw := r.Header.Get("Cf-Access-Jwt-Assertion")
		return raw != "" && auth.AssertionExpiry > time.Now().Unix() && assertionHash(raw) == auth.AssertionHash
	}
	if auth.Method == "sso" && m.sso != nil && !m.sso.Enabled(entity.SSOProviderGoogle) {
		return false
	}
	if policy, ok := m.secrets.(interface{ SSORequired() bool }); ok && policy.SSORequired() {
		return auth.Method == "sso"
	}
	return true
}

// ClearSessionCookie wipes the session cookie.
func (m *Middleware) ClearSessionCookie(w http.ResponseWriter) { clearCookie(w) }

func clearCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: sessionCookieName(), MaxAge: -1, Path: "/"})
}

func parseGuestThemeCookie(value string) ui.GuestTheme {
	v, err := url.ParseQuery(value)
	if err != nil || v.Get("c") == "" {
		// Backwards compat: old cookie was a bare theme ID.
		return ui.GuestTheme{Current: value}
	}
	return ui.GuestTheme{Current: v.Get("c"), Light: v.Get("l"), Dark: v.Get("d")}
}

func encodeGuestThemeCookie(g ui.GuestTheme) string {
	v := url.Values{}
	if g.Current != "" {
		v.Set("c", g.Current)
	}
	if g.Light != "" {
		v.Set("l", g.Light)
	}
	if g.Dark != "" {
		v.Set("d", g.Dark)
	}
	return v.Encode()
}

// impersonatorCookieName mirrors the admin package's cookie name. Duplicated as
// a constant because internal/admin imports this package, so importing back
// would be a cycle; a test pins the two together.
const impersonatorCookieName = "wick_impersonator"

// ImpersonatorCookieNameForTest exposes the local copy so internal/admin can pin
// it against its own constant (that package imports this one, so the check
// cannot live on the other side).
func ImpersonatorCookieNameForTest() string { return impersonatorCookieName }

// displayNameOf prefers a real name, falling back to the email so the banner
// always identifies who the session currently is.
func displayNameOf(u *entity.User) string {
	if u == nil {
		return ""
	}
	if u.Name != "" {
		return u.Name
	}
	return u.Email
}

const passkeyOwnerTTL = time.Minute

// passkeyReverifyHours reads the policy from the config provider; 0 = off.
// The gate is also off while passkeys are disabled, so switching passkeys
// off can never lock anyone out.
func (m *Middleware) passkeyReverifyHours() int {
	p, ok := m.secrets.(interface {
		PasskeyEnabled() bool
		PasskeyReverifyHours() int
	})
	if !ok || !p.PasskeyEnabled() {
		return 0
	}
	return p.PasskeyReverifyHours()
}

// passkeyReverifyDue reports whether this session must prove a passkey
// before it may act. Only users who own at least one passkey are gated.
func (m *Middleware) passkeyReverifyDue(ctx context.Context, auth sessionAuth, user *entity.User) bool {
	hours := m.passkeyReverifyHours()
	if hours <= 0 || user == nil {
		return false
	}
	if auth.PasskeyAt > 0 && time.Since(time.Unix(auth.PasskeyAt, 0)) < time.Duration(hours)*time.Hour {
		return false
	}
	return m.userHasPasskey(ctx, user.ID)
}

func (m *Middleware) userHasPasskey(ctx context.Context, userID string) bool {
	m.passkeyMu.Lock()
	if e, ok := m.passkeyOwners[userID]; ok && time.Since(e.at) < passkeyOwnerTTL {
		m.passkeyMu.Unlock()
		return e.has
	}
	m.passkeyMu.Unlock()
	if m.svc == nil || m.svc.repo == nil {
		return false
	}
	var n int64
	if err := m.svc.repo.db.WithContext(ctx).Model(&entity.Passkey{}).Where("user_id = ?", userID).Count(&n).Error; err != nil {
		// Fail closed: a database error must not skip the second factor.
		return true
	}
	m.passkeyMu.Lock()
	if m.passkeyOwners == nil {
		m.passkeyOwners = map[string]passkeyOwnerEntry{}
	}
	m.passkeyOwners[userID] = passkeyOwnerEntry{has: n > 0, at: time.Now()}
	m.passkeyMu.Unlock()
	return n > 0
}

func (m *Middleware) forgetPasskeyOwner(userID string) {
	m.passkeyMu.Lock()
	delete(m.passkeyOwners, userID)
	m.passkeyMu.Unlock()
}

// passkeyGateExempt lists what a session awaiting re-verification may still
// reach: the verify flow itself, logout, and static assets.
func passkeyGateExempt(path string) bool {
	switch path {
	case "/auth/passkey/verify", "/auth/passkey/verify/begin", "/auth/passkey/verify/finish", "/auth/logout":
		return true
	}
	return strings.HasPrefix(path, "/public/")
}

// markPasskeyVerified rewrites the current session cookie with a fresh
// PasskeyAt, keeping its user, tags, sign-in binding and original expiry.
func (m *Middleware) markPasskeyVerified(w http.ResponseWriter, r *http.Request, secure bool) error {
	c, err := r.Cookie(sessionCookieName())
	if err != nil {
		return err
	}
	p, err := decryptSessionPayload(m.secrets.SessionSecret(), c.Value)
	if err != nil {
		return err
	}
	p.Auth.PasskeyAt = time.Now().Unix()
	value, err := encryptSessionUntil(m.secrets.SessionSecret(), p.UID, p.Tags, time.Unix(p.Exp, 0), p.Auth)
	if err != nil {
		return err
	}
	m.writeSessionCookie(w, value, secure)
	return nil
}

// SetVerifiedSessionCookie writes a plain session that already counts as
// passkey-verified. Used when the caller has just proved a passkey, or for an
// admin switching into another account (the admin passed their own gate).
func (m *Middleware) SetVerifiedSessionCookie(w http.ResponseWriter, userID string, tagIDs []string, secure bool) {
	m.setSessionCookie(w, userID, tagIDs, secure, sessionAuth{PasskeyAt: time.Now().Unix()})
}

// safeNext keeps a post-verification redirect on this site.
func safeNext(next string) string {
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.ContainsAny(next, "\\\r\n") {
		return "/"
	}
	return next
}

// ImpersonationTicket seals "admin A is acting as user B" for the return
// cookie. The cookie used to hold the bare admin ID, so any signed-in user
// who learned an admin's ID could set it and call "stop" to become that
// admin. The ticket is encrypted with the session secret, names the target
// it was issued for, and expires with the switch.
func (m *Middleware) ImpersonationTicket(adminID, targetID string, ttl time.Duration) (string, error) {
	return encryptSession(m.secrets.SessionSecret(), adminID, []string{targetID}, ttl, sessionAuth{Method: "impersonation"})
}

// OpenImpersonationTicket returns the admin ID sealed in a ticket, only when
// it is genuine, unexpired and was issued for currentUserID.
func (m *Middleware) OpenImpersonationTicket(ticket, currentUserID string) (string, bool) {
	p, err := decryptSessionPayload(m.secrets.SessionSecret(), ticket)
	if err != nil || p.Auth.Method != "impersonation" || len(p.Tags) != 1 || currentUserID == "" || p.Tags[0] != currentUserID || p.UID == "" {
		return "", false
	}
	return p.UID, true
}

// passkeyStepUpWindow is how recent a passkey proof must be before a user may
// add or remove passkeys. Without it, a stolen cookie inside the
// re-verification window could delete every passkey (and so switch the gate
// off for good) or enrol the attacker's own.
const passkeyStepUpWindow = 10 * time.Minute

func (m *Middleware) currentAuth(r *http.Request) (sessionAuth, bool) {
	c, err := r.Cookie(sessionCookieName())
	if err != nil {
		return sessionAuth{}, false
	}
	p, err := decryptSessionPayload(m.secrets.SessionSecret(), c.Value)
	if err != nil {
		return sessionAuth{}, false
	}
	return p.Auth, true
}

func within(unix int64, d time.Duration) bool {
	return unix > 0 && time.Since(time.Unix(unix, 0)) < d
}

// recentPasskeyProof reports whether this browser session proved a passkey
// within passkeyStepUpWindow.
func (m *Middleware) recentPasskeyProof(r *http.Request) bool {
	a, ok := m.currentAuth(r)
	return ok && within(a.PasskeyAt, passkeyStepUpWindow)
}

// recentLogin reports whether this browser session was signed in within
// passkeyStepUpWindow. Sessions from before LoginAt existed count as old.
func (m *Middleware) recentLogin(r *http.Request) bool {
	a, ok := m.currentAuth(r)
	return ok && within(a.LoginAt, passkeyStepUpWindow)
}
