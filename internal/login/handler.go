package login

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/initcreds"
	"github.com/yogasw/wick/internal/login/view"
	"github.com/yogasw/wick/internal/pkg/ui"
	"github.com/yogasw/wick/internal/sso"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"

	"golang.org/x/oauth2"
)

const stateCookieName = "_st_oauth_state"

// afterLoginCookie carries a same-origin URL set by callers that want
// the login flow to return the user to a specific page (e.g.
// /oauth/authorize). The cookie is one-shot — read and cleared on the
// next successful login. Path-only redirects are accepted; absolute
// URLs and protocol-relative URLs are rejected on read to avoid
// open-redirect.
const afterLoginCookie = "_st_after_login"

// SetAfterLoginRedirect stores a path the next successful login should
// land on, instead of "/". Paths must start with "/" and not "//".
// Used by /oauth/authorize when the user isn't logged in yet.
func SetAfterLoginRedirect(w http.ResponseWriter, r *http.Request, path string) {
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     afterLoginCookie,
		Value:    path,
		Path:     "/",
		MaxAge:   600,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   strings.HasPrefix(r.URL.Scheme, "https") || r.TLS != nil,
	})
}

// consumeAfterLogin reads the after-login redirect and immediately
// clears the cookie. Returns "/" when no cookie is set or the value
// would be unsafe (open-redirect protection).
func (h *Handler) consumeAfterLogin(w http.ResponseWriter, r *http.Request) string {
	c, err := r.Cookie(afterLoginCookie)
	if err != nil {
		return "/"
	}
	http.SetCookie(w, &http.Cookie{Name: afterLoginCookie, Path: "/", MaxAge: -1})
	if !strings.HasPrefix(c.Value, "/") || strings.HasPrefix(c.Value, "//") {
		return "/"
	}
	return c.Value
}

// appConfig is the subset of configs.Service the handler needs. Kept
// as an interface so tests can stub it, and to avoid a circular import
// between login and configs.
type appConfig interface {
	AppURL() string
	Set(ctx context.Context, key, value string) error
	AdminPasswordChanged() bool
}

type Handler struct {
	svc  *Service
	midd *Middleware
	sso  *sso.Service
	cfg  appConfig
}

// NewHandler wires the login routes. The handler reads SSO config from
// the sso.Service on every request so admin edits take effect without
// a restart.
func NewHandler(svc *Service, midd *Middleware, ssoSvc *sso.Service, cfg appConfig) *Handler {
	midd.sso = ssoSvc
	return &Handler{
		svc:  svc,
		midd: midd,
		sso:  ssoSvc,
		cfg:  cfg,
	}
}

type loginPolicy interface {
	SSORequired() bool
	PasskeyEnabled() bool
}

func (h *Handler) ssoRequired() bool {
	p, ok := h.cfg.(loginPolicy)
	return ok && p.SSORequired()
}

func (h *Handler) passkeyEnabled() bool {
	p, ok := h.cfg.(loginPolicy)
	return ok && p.PasskeyEnabled()
}

// passkeyLoginEnabled reports whether a passkey may be the only sign-in step
// (the login page button). Separate from passkeyEnabled, which also covers
// enrolment and re-verification of a session signed in another way.
func (h *Handler) passkeyLoginEnabled() bool {
	p, ok := h.cfg.(interface{ PasskeyLoginEnabled() bool })
	return ok && p.PasskeyLoginEnabled() && h.passkeyEnabled() && !h.ssoRequired()
}

func (h *Handler) renderLogin(w http.ResponseWriter, r *http.Request, message string) {
	_, google := h.googleOAuth()
	cloudflare := h.sso.Enabled(entity.SSOProviderCloudflare)
	view.LoginPage(message, google, cloudflare, h.ssoRequired(), h.passkeyLoginEnabled()).Render(r.Context(), w)
}

func (h *Handler) secureCookie() bool {
	return strings.HasPrefix(h.cfg.AppURL(), "https")
}

// googleOAuth returns the current Google oauth2.Config built from DB
// state + the current app_url. (nil, false) means Google login is
// currently disabled — callers should redirect back to /auth/login.
func (h *Handler) googleOAuth() (*oauth2.Config, bool) {
	return h.sso.OAuthConfig(entity.SSOProviderGoogle, h.cfg.AppURL())
}

func (h *Handler) Register(mux *http.ServeMux, sessionMidd *Middleware) {
	mux.Handle("GET /auth/login", http.HandlerFunc(h.loginPage))
	mux.Handle("GET /auth/login-google", http.HandlerFunc(h.loginGoogle))
	mux.Handle("POST /auth/login-cloudflare", http.HandlerFunc(h.loginCloudflare))
	h.registerPasskeyRoutes(mux, sessionMidd)
	h.registerDeviceRoutes(mux, sessionMidd)
	mux.Handle("GET /auth/callback", http.HandlerFunc(h.callback))
	mux.Handle("POST /auth/login-password", http.HandlerFunc(h.loginPassword))
	mux.Handle("POST /auth/logout", http.HandlerFunc(h.logout))
	mux.Handle("GET /auth/pending", http.HandlerFunc(h.pending))
	mux.Handle("GET /profile", sessionMidd.RequireAuth(http.HandlerFunc(h.profilePage)))
	mux.Handle("GET /profile/setup", sessionMidd.RequireAuth(http.HandlerFunc(h.setupPage)))
	mux.Handle("POST /profile/setup", sessionMidd.RequireAuth(http.HandlerFunc(h.setupSubmit)))
	mux.Handle("POST /profile/email", sessionMidd.RequireAuth(http.HandlerFunc(h.changeProfileEmail)))
	mux.Handle("POST /profile/password", sessionMidd.RequireAuth(http.HandlerFunc(h.changePassword)))
	mux.Handle("POST /profile/preferences", sessionMidd.RequireAuth(http.HandlerFunc(h.updatePreferences)))
	mux.Handle("POST /profile/credential-pause", sessionMidd.RequireAuth(http.HandlerFunc(h.updateCredentialIdleDays)))
	mux.Handle("POST /profile/skin-button", sessionMidd.RequireAuth(http.HandlerFunc(h.updateSkinButton)))
	mux.Handle("POST /theme", http.HandlerFunc(h.updateTheme))
}

func (h *Handler) loginPage(w http.ResponseWriter, r *http.Request) {
	user := GetUser(r.Context())
	if user != nil && user.Approved {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	errMsg := r.URL.Query().Get("error")
	if errMsg == "" && r.URL.Query().Get("method") != "choose" && h.sso.Enabled(entity.SSOProviderCloudflare) && r.Header.Get("Cf-Access-Jwt-Assertion") != "" {
		h.loginCloudflare(w, r)
		return
	}
	// Name this browser before it signs in (see device.go).
	h.midd.ensureDeviceID(w, r, h.secureCookie())
	h.renderLogin(w, r, errMsg)
}

func (h *Handler) loginGoogle(w http.ResponseWriter, r *http.Request) {
	user := GetUser(r.Context())
	if user != nil && user.Approved {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	oauthCfg, ok := h.googleOAuth()
	if !ok {
		http.Redirect(w, r, "/auth/login?error=Google+login+is+disabled.", http.StatusFound)
		return
	}
	state := randomHex(16)
	http.SetCookie(w, &http.Cookie{
		Name:     stateCookieName,
		Value:    state,
		Path:     "/",
		MaxAge:   600,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   h.secureCookie(),
	})
	url := oauthCfg.AuthCodeURL(state, oauth2.AccessTypeOnline)
	http.Redirect(w, r, url, http.StatusFound)
}

func (h *Handler) loginPassword(w http.ResponseWriter, r *http.Request) {
	if h.ssoRequired() {
		http.Error(w, "SSO is required", http.StatusForbidden)
		return
	}
	email := strings.TrimSpace(r.FormValue("email"))
	password := r.FormValue("password")

	user, err := h.svc.LoginWithPassword(r.Context(), email, password)
	if err != nil {
		if errors.Is(err, ErrInvalidCredentials) {
			h.renderLogin(w, r, "Invalid email or password.")
			return
		}
		h.renderLogin(w, r, "Something went wrong. Please try again.")
		return
	}

	tagIDs := h.svc.GetUserFilterTagIDs(r.Context(), user.ID)
	if err := h.midd.SetSessionCookie(w, r, user.ID, tagIDs, h.secureCookie()); err != nil {
		h.renderLogin(w, r, "Could not start your session. Please try again.")
		return
	}
	h.svc.RecordLogin(r.Context(), user.ID)
	h.syncThemeCookie(w, user)

	if !user.Approved {
		http.Redirect(w, r, "/auth/pending", http.StatusFound)
		return
	}
	// First-login: admin still on the auto-generated password lands on
	// the setup form before anything else. Home (/) isn't auth-gated so
	// the RequireAuth redirect would never fire for this case.
	if user.IsAdmin() && !h.cfg.AdminPasswordChanged() {
		http.Redirect(w, r, "/profile/setup", http.StatusFound)
		return
	}
	http.Redirect(w, r, h.consumeAfterLogin(w, r), http.StatusFound)
}

func (h *Handler) callback(w http.ResponseWriter, r *http.Request) {
	stateCookie, err := r.Cookie(stateCookieName)
	if err != nil || stateCookie.Value != r.URL.Query().Get("state") {
		http.Error(w, "invalid oauth state", http.StatusBadRequest)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: stateCookieName, MaxAge: -1, Path: "/"})

	oauthCfg, ok := h.googleOAuth()
	if !ok {
		http.Error(w, "Google login is disabled", http.StatusBadRequest)
		return
	}
	code := r.URL.Query().Get("code")
	token, err := oauthCfg.Exchange(context.Background(), code)
	if err != nil {
		http.Error(w, "failed to exchange token: "+err.Error(), http.StatusInternalServerError)
		return
	}

	info, err := googleUserInfo(oauthCfg, token)
	if err != nil {
		http.Error(w, "failed to get user info: "+err.Error(), http.StatusInternalServerError)
		return
	}

	if !info.VerifiedEmail {
		http.Error(w, "Google email is not verified", http.StatusForbidden)
		return
	}
	h.completeSSO(w, r, entity.SSOProviderGoogle, info.Email, info.Name, info.Picture)
}

func (h *Handler) completeSSO(w http.ResponseWriter, r *http.Request, provider, email, name, picture string) {
	if !h.sso.Enabled(provider) || !h.sso.IsEmailAllowed(provider, email) {
		http.Redirect(w, r, "/auth/login?error=Your+email+domain+is+not+allowed.", http.StatusFound)
		return
	}

	policy := h.sso.SignupPolicy(provider, email)
	user, err := h.svc.UpsertSSOUser(r.Context(), email, name, picture, policy.AllowCreate, policy.AutoApprove, SplitIDs(policy.Tags))
	if errors.Is(err, ErrRegistrationClosed) {
		http.Redirect(w, r, "/auth/login?error=No+account+for+this+email.+Ask+an+admin+to+add+you.", http.StatusFound)
		return
	}
	if err != nil {
		http.Error(w, "failed to save user: "+err.Error(), http.StatusInternalServerError)
		return
	}

	h.finishSSOLogin(w, r, user)
}

func (h *Handler) finishSSOLogin(w http.ResponseWriter, r *http.Request, user *entity.User) {
	tagIDs := h.svc.GetUserFilterTagIDs(r.Context(), user.ID)
	if err := h.midd.SetSSOSessionCookie(w, r, user.ID, tagIDs, h.secureCookie()); err != nil {
		h.renderLogin(w, r, "Could not start your session. Please try again.")
		return
	}
	h.svc.RecordLogin(r.Context(), user.ID)
	h.syncThemeCookie(w, user)
	if !user.Approved {
		http.Redirect(w, r, "/auth/pending", http.StatusFound)
		return
	}
	http.Redirect(w, r, h.consumeAfterLogin(w, r), http.StatusFound)
}

func (h *Handler) syncThemeCookie(w http.ResponseWriter, user *entity.User) {
	http.SetCookie(w, &http.Cookie{
		Name:     guestThemeCookie,
		Value:    encodeGuestThemeCookie(ui.GuestTheme{Current: user.Metadata.Theme, Light: user.Metadata.LightTheme, Dark: user.Metadata.DarkTheme}),
		Path:     "/",
		MaxAge:   365 * 24 * 60 * 60,
		HttpOnly: true,
		Secure:   h.secureCookie(),
		SameSite: http.SameSiteLaxMode,
	})
}

func (h *Handler) logout(w http.ResponseWriter, r *http.Request) {
	if err := http.NewCrossOriginProtection().Check(r); err != nil {
		http.Error(w, "cross-site request refused", http.StatusForbidden)
		return
	}
	h.midd.EndSession(w, r)
	if r.Header.Get("Cf-Access-Jwt-Assertion") != "" {
		http.Redirect(w, r, "/cdn-cgi/access/logout", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/auth/login", http.StatusSeeOther)
}

func (h *Handler) pending(w http.ResponseWriter, r *http.Request) {
	user := GetUser(r.Context())
	if user == nil {
		http.Redirect(w, r, "/auth/login", http.StatusFound)
		return
	}
	if user.Approved {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	view.PendingPage(user).Render(r.Context(), w)
}

func (h *Handler) profileOptions(r *http.Request, section ui.ProfileTabKey) view.ProfileOptions {
	opts := view.ProfileOptions{
		Section: section, MinPasswordLen: minPasswordLen(), Passkeys: h.passkeyEnabled(),
		SSORequired: h.ssoRequired(), EmailMode: h.profileEmailMode(),
		ReverifyHours: h.passkeyReverifyHours(),
	}
	// The Security card shows the viewer's own passkey state, so "Available"
	// is never shown to someone who has not registered any.
	if section == ui.ProfileTabSecurity && opts.Passkeys && h.svc != nil && h.svc.repo != nil {
		if u := GetUser(r.Context()); u != nil {
			var n int64
			if err := h.svc.repo.db.WithContext(r.Context()).Model(&entity.Passkey{}).Where("user_id = ?", u.ID).Count(&n).Error; err == nil {
				opts.PasskeyCount = int(n)
			}
		}
	}
	return opts
}

func (h *Handler) profilePage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	section := ui.ProfileTabKey(q.Get("section"))
	switch section {
	case ui.ProfileTabAccount, ui.ProfileTabSecurity, ui.ProfileTabAppearance, ui.ProfileTabNotifications:
	default:
		// Keep old password/preference success links working.
		section = ui.ProfileTabAccount
		if q.Get("success") == "1" {
			section = ui.ProfileTabSecurity
		} else if q.Get("prefs") == "1" {
			section = ui.ProfileTabAppearance
		}
	}
	opts := h.profileOptions(r, section)
	opts.EditEmail = q.Get("edit") == "email"
	opts.EmailSaved = q.Get("email") == "1"
	opts.PasswordSaved = q.Get("success") == "1"
	opts.PrefsSaved = q.Get("prefs") == "1"
	w.Header().Set("Cache-Control", "no-store")
	view.ProfilePage(GetUser(r.Context()), opts).Render(r.Context(), w)
}

func (h *Handler) updateTheme(w http.ResponseWriter, r *http.Request) {
	user := GetUser(r.Context())
	themeID := r.FormValue("theme")
	t := ui.ThemeByID(themeID)
	if !skinAllowed(themeID, t, user) {
		http.Error(w, "that skin is not available", http.StatusBadRequest)
		return
	}

	var light, dark string
	if user != nil {
		light, dark = user.Metadata.LightTheme, user.Metadata.DarkTheme
		if err := h.svc.SetTheme(r.Context(), user.ID, themeID); err != nil {
			http.Error(w, "failed to save theme", http.StatusInternalServerError)
			return
		}
	} else {
		g := ui.GuestThemeFromContext(r.Context())
		light, dark = g.Light, g.Dark
	}
	if t.ID != "" {
		if t.IsDark {
			dark = t.ID
		} else {
			light = t.ID
		}
	}
	http.SetCookie(w, &http.Cookie{
		Name:     guestThemeCookie,
		Value:    encodeGuestThemeCookie(ui.GuestTheme{Current: themeID, Light: light, Dark: dark}),
		Path:     "/",
		MaxAge:   365 * 24 * 60 * 60,
		HttpOnly: true,
		Secure:   h.secureCookie(),
		SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, themeRedirect(r), http.StatusSeeOther)
}

// skinAllowed refuses a skin id that does not resolve to that skin (removed,
// broken, or skins switched off) and a personal skin of someone else — a
// guest can pick global skins only. Built-in ids and "" pass untouched.
func skinAllowed(id string, t ui.Theme, user *entity.User) bool {
	if !strings.HasPrefix(id, "skin:") {
		return true
	}
	if t.ID != id {
		return false
	}
	if rest, ok := strings.CutPrefix(id, "skin:u:"); ok {
		return user != nil && strings.HasPrefix(rest, user.ID+":")
	}
	return true
}

// themeRedirect decides where switching the theme lands you. The picker
// sits in the navbar of EVERY page, so "/" is almost never the page you
// were on — flipping to dark while reading a tool or a session used to
// throw the page away and drop you back at home. The form may say where
// it came from; when it does not, the Referer does, and it is the same
// request the browser already sends for a same-origin form post.
//
// Both sources are treated as untrusted input: only a same-origin path
// is accepted, and "//host" is rejected as well as an absolute URL —
// otherwise the theme form would be an open redirect.
func themeRedirect(r *http.Request) string {
	if p := safeLocalPath(r.FormValue("redirect")); p != "" {
		return p
	}
	ref, err := url.Parse(r.Referer())
	if err != nil || ref.Host != r.Host {
		return "/"
	}
	target := ref.EscapedPath()
	if ref.RawQuery != "" {
		target += "?" + ref.RawQuery
	}
	if p := safeLocalPath(target); p != "" {
		return p
	}
	return "/"
}

// safeLocalPath returns v when it is a path on this site, else "".
func safeLocalPath(v string) string {
	if !strings.HasPrefix(v, "/") || strings.HasPrefix(v, "//") {
		return ""
	}
	// A backslash is read as a slash by some browsers, so "/\evil.com"
	// would leave the site despite starting with one slash.
	if strings.Contains(v, "\\") {
		return ""
	}
	if v == "/theme" || strings.HasPrefix(v, "/theme?") {
		return "/" // never bounce back into the POST-only endpoint
	}
	return v
}

// updateSkinButton stores where the floating skin button was dragged to:
// JSON {"x":0..1,"y":0..1}, viewport fractions. Same-site only.
func (h *Handler) updateSkinButton(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		http.Error(w, "cross-site request refused", http.StatusForbidden)
		return
	}
	var in struct {
		X float64 `json:"x"`
		Y float64 `json:"y"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&in); err != nil {
		http.Error(w, "send {x, y}", http.StatusBadRequest)
		return
	}
	user := GetUser(r.Context())
	if err := h.svc.SetSkinButton(r.Context(), user.ID, in.X, in.Y); err != nil {
		http.Error(w, "failed to save", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) updateCredentialIdleDays(w http.ResponseWriter, r *http.Request) {
	if err := http.NewCrossOriginProtection().Check(r); err != nil {
		http.Error(w, "cross-site request refused", http.StatusForbidden)
		return
	}
	days, err := strconv.Atoi(r.FormValue("idle_days"))
	if err != nil || days < 0 || days > entity.MaxCredentialIdleDays {
		http.Error(w, "invalid inactivity period", http.StatusBadRequest)
		return
	}
	user := GetUser(r.Context())
	if err := h.svc.SetCredentialIdleDays(r.Context(), user.ID, days); err != nil {
		http.Error(w, "failed to save automatic pause settings", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/profile?section=security&prefs=1#credential-pause", http.StatusSeeOther)
}

func (h *Handler) updatePreferences(w http.ResponseWriter, r *http.Request) {
	user := GetUser(r.Context())
	if err := h.svc.SetHomeView(r.Context(), user.ID, r.FormValue("home_view")); err != nil {
		http.Error(w, "failed to save preferences", http.StatusInternalServerError)
		return
	}
	if v := r.FormValue("ui_scale"); v != "" {
		pct, _ := strconv.Atoi(v)
		if err := h.svc.SetUIScale(r.Context(), user.ID, pct); err != nil {
			http.Error(w, "failed to save preferences", http.StatusInternalServerError)
			return
		}
	}
	// Absent on the profile's other forms, so only the preferences form
	// touches it. Anything but the two radio values is ignored rather than
	// read as Icons, so a stray value cannot switch the rail off.
	if v := r.FormValue("rail_labels"); v == entity.RailStyleIcons || v == entity.RailStyleLabels {
		if err := h.svc.SetRailLabels(r.Context(), user.ID, v == entity.RailStyleLabels); err != nil {
			http.Error(w, "failed to save preferences", http.StatusInternalServerError)
			return
		}
	}
	// Clearing a "don't ask again" lives on the same form, so a remembered
	// answer stays reversible from the place it is displayed.
	if r.FormValue("reset_ticket_prompts") != "" {
		if err := h.svc.SetAutoDeleteEmptyTickets(r.Context(), user.ID, entity.AutoDeleteEmptyAsk); err != nil {
			http.Error(w, "failed to save preferences", http.StatusInternalServerError)
			return
		}
	}
	http.Redirect(w, r, "/profile?section=appearance&prefs=1", http.StatusFound)
}

// setupPage renders the first-login setup form. Reachable for any
// authenticated admin while admin_password_changed is still false; the
// middleware redirects there from anywhere else, so this handler does
// not have to gate access — RequireAuth already covers the unauth case.
func (h *Handler) setupPage(w http.ResponseWriter, r *http.Request) {
	user := GetUser(r.Context())
	if user == nil {
		http.Redirect(w, r, "/auth/login", http.StatusFound)
		return
	}
	// Once setup is complete, /profile/setup is dead UI — bounce to /profile.
	if h.cfg.AdminPasswordChanged() {
		http.Redirect(w, r, "/profile", http.StatusFound)
		return
	}
	view.SetupPage(user, "", minPasswordLen()).Render(r.Context(), w)
}

// setupSubmit applies the first-login changes atomically from the
// caller's POV: validate everything first, then password, then email,
// then mark setup complete + clear INITIAL_CREDENTIALS. If the email
// rename fails (UNIQUE conflict) the password change still stands —
// re-rendering the page lets the admin pick another address without
// losing the new password.
func (h *Handler) setupSubmit(w http.ResponseWriter, r *http.Request) {
	user := GetUser(r.Context())
	if user == nil {
		http.Redirect(w, r, "/auth/login", http.StatusFound)
		return
	}
	if h.cfg.AdminPasswordChanged() {
		http.Redirect(w, r, "/profile", http.StatusFound)
		return
	}
	email := strings.TrimSpace(r.FormValue("email"))
	current := r.FormValue("current_password")
	newPw := r.FormValue("new_password")
	confirm := r.FormValue("confirm_password")

	if email == "" || !strings.Contains(email, "@") {
		view.SetupPage(user, "Enter a valid email address.", minPasswordLen()).Render(r.Context(), w)
		return
	}
	if newPw != confirm {
		view.SetupPage(user, "New passwords do not match.", minPasswordLen()).Render(r.Context(), w)
		return
	}
	min := minPasswordLen()
	if len(newPw) < min {
		view.SetupPage(user, fmt.Sprintf("Password must be at least %d characters.", min), min).Render(r.Context(), w)
		return
	}

	if err := h.svc.SetPassword(r.Context(), user.ID, current, newPw); err != nil {
		view.SetupPage(user, err.Error(), minPasswordLen()).Render(r.Context(), w)
		return
	}
	if !strings.EqualFold(email, user.Email) {
		if err := h.svc.SetEmail(r.Context(), user.ID, email); err != nil {
			view.SetupPage(user, "Could not update email — that address may already be in use.", minPasswordLen()).Render(r.Context(), w)
			return
		}
	}
	_ = h.cfg.Set(r.Context(), "admin_password_changed", "true")
	clearInitialCredentials()
	http.Redirect(w, r, "/", http.StatusFound)
}

// minPasswordLen returns the password-length floor for the setup
// form. Tray builds spawn the server in-process and set WICK_TRAY=1 to
// flag a local single-user install; we relax to 1 char there because
// "admin1" on a laptop is a UX hassle, not a real attack surface. CLI
// `wick server` runs (multi-user, network-reachable) keep the 8-char
// floor.
func minPasswordLen() int {
	if os.Getenv("WICK_TRAY") == "1" {
		return 1
	}
	return 8
}

// clearInitialCredentials removes ~/.<appName>/INITIAL_CREDENTIALS.txt
// when present. APP_NAME is set by the system tray (and by `wick run`
// for CLI installs); empty means "fall back to binary basename" —
// initcreds.Clear handles both via userconfig.Dir.
func clearInitialCredentials() {
	appName := strings.TrimSpace(os.Getenv("APP_NAME"))
	if err := initcreds.Clear(appName); err != nil {
		// File-system errors are non-fatal — at worst the operator
		// sees a stale credentials file with a password that no
		// longer works.
		_ = err
	}
}

func (h *Handler) changePassword(w http.ResponseWriter, r *http.Request) {
	if err := http.NewCrossOriginProtection().Check(r); err != nil {
		http.Error(w, "cross-site request refused", http.StatusForbidden)
		return
	}
	if _, err := r.Cookie(impersonatorCookieName); err == nil {
		http.Error(w, "Password changes are unavailable while impersonating.", http.StatusForbidden)
		return
	}
	user := GetUser(r.Context())
	current := r.FormValue("current_password")
	newPw := r.FormValue("new_password")
	confirm := r.FormValue("confirm_password")
	showError := func(message string) {
		opts := h.profileOptions(r, ui.ProfileTabSecurity)
		opts.PasswordError = message
		w.Header().Set("Cache-Control", "no-store")
		view.ProfilePage(user, opts).Render(r.Context(), w)
	}

	if newPw != confirm {
		showError("New passwords do not match.")
		return
	}
	min := minPasswordLen()
	if len(newPw) < min {
		showError(fmt.Sprintf("Password must be at least %d characters.", min))
		return
	}

	if err := h.svc.SetPassword(r.Context(), user.ID, current, newPw); err != nil {
		showError(err.Error())
		return
	}
	_ = h.cfg.Set(r.Context(), "admin_password_changed", "true")
	clearInitialCredentials()
	http.Redirect(w, r, "/profile?section=security&success=1", http.StatusSeeOther)
}

type googleUserInfoResponse struct {
	Email         string `json:"email"`
	VerifiedEmail bool   `json:"verified_email"`
	Name          string `json:"name"`
	Picture       string `json:"picture"`
}

func googleUserInfo(cfg *oauth2.Config, token *oauth2.Token) (*googleUserInfoResponse, error) {
	client := cfg.Client(context.Background(), token)
	resp, err := client.Get("https://www.googleapis.com/oauth2/v2/userinfo")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("google api error: %s", body)
	}
	var info googleUserInfoResponse
	if err := json.Unmarshal(body, &info); err != nil {
		return nil, err
	}
	return &info, nil
}

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}
