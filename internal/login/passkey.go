package login

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/rs/zerolog/log"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/login/view"
)

const ceremonyTTL = 5 * time.Minute
const passkeyCookie = "_wick_passkey"

type passkeyUser struct {
	user  *entity.User
	creds []webauthn.Credential
	rows  map[string]entity.Passkey
}

func (u *passkeyUser) WebAuthnID() []byte                         { return []byte(u.user.ID) }
func (u *passkeyUser) WebAuthnName() string                       { return u.user.Email }
func (u *passkeyUser) WebAuthnDisplayName() string                { return u.user.Email }
func (u *passkeyUser) WebAuthnCredentials() []webauthn.Credential { return u.creds }

func credentialID(id []byte) string {
	// Fixed-size unique index works even on PostgreSQL with unusually large
	// credential IDs; the original ID remains in the verified credential.
	sum := sha256.Sum256(id)
	return hex.EncodeToString(sum[:])
}

func (h *Handler) loadPasskeyUser(ctx context.Context, user *entity.User) (*passkeyUser, error) {
	if user == nil || !user.Approved {
		return nil, errors.New("account unavailable")
	}
	var rows []entity.Passkey
	if err := h.svc.repo.db.WithContext(ctx).Where("user_id = ?", user.ID).Find(&rows).Error; err != nil {
		return nil, err
	}
	u := &passkeyUser{user: user, rows: make(map[string]entity.Passkey)}
	for _, row := range rows {
		var c webauthn.Credential
		if err := json.Unmarshal([]byte(row.Credential), &c); err != nil {
			return nil, err
		}
		u.creds = append(u.creds, c)
		u.rows[row.ID] = row
	}
	return u, nil
}

func passkeyRP(appURL string) (*webauthn.WebAuthn, error) {
	u, err := url.Parse(appURL)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, errors.New("invalid app URL")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && u.Hostname() == "localhost") {
		return nil, errors.New("passkeys require HTTPS or localhost")
	}
	return webauthn.New(&webauthn.Config{
		RPID: u.Hostname(), RPDisplayName: "Wick", RPOrigins: []string{u.Scheme + "://" + u.Host},
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			ResidentKey:      protocol.ResidentKeyRequirementRequired,
			UserVerification: protocol.VerificationRequired,
		},
		Timeouts: webauthn.TimeoutsConfig{
			Login:        webauthn.TimeoutConfig{Enforce: true, Timeout: ceremonyTTL},
			Registration: webauthn.TimeoutConfig{Enforce: true, Timeout: ceremonyTTL},
		},
	})
}

func (h *Handler) registerPasskeyRoutes(mux *http.ServeMux, midd *Middleware) {
	mux.Handle("POST /auth/passkey/begin", http.HandlerFunc(h.beginPasskeyLogin))
	mux.Handle("POST /auth/passkey/finish", http.HandlerFunc(h.finishPasskeyLogin))
	// Re-verification for a signed-in session (passkey_reverify_hours).
	// Not behind RequireAuth: the Session middleware already exempts these
	// paths from the passkey gate and populates the user for them.
	mux.Handle("GET /auth/passkey/verify", http.HandlerFunc(h.passkeyVerifyPage))
	mux.Handle("POST /auth/passkey/verify/begin", http.HandlerFunc(h.beginPasskeyVerify))
	mux.Handle("POST /auth/passkey/verify/finish", http.HandlerFunc(h.finishPasskeyVerify))
	mux.Handle("GET /profile/passkeys", midd.RequireAuth(http.HandlerFunc(h.passkeyPage)))
	mux.Handle("POST /profile/passkeys/begin", midd.RequireAuth(http.HandlerFunc(h.beginPasskeyRegistration)))
	mux.Handle("POST /profile/passkeys/finish", midd.RequireAuth(http.HandlerFunc(h.finishPasskeyRegistration)))
	mux.Handle("POST /profile/passkeys/delete", midd.RequireAuth(http.HandlerFunc(h.deletePasskey)))
}

func (h *Handler) passkeyAllowed(w http.ResponseWriter, r *http.Request, login bool) bool {
	if !h.passkeyEnabled() || (login && !h.passkeyLoginEnabled()) {
		http.Error(w, "Passkey authentication unavailable", http.StatusForbidden)
		return false
	}
	if err := http.NewCrossOriginProtection().Check(r); err != nil {
		http.Error(w, "Cross-site request refused", http.StatusForbidden)
		return false
	}
	// Never enroll credentials while viewing another user's account.
	if _, err := r.Cookie(impersonatorCookieName); !login && err == nil {
		http.Error(w, "Passkey changes are unavailable while impersonating", http.StatusForbidden)
		return false
	}
	return true
}

func sessionBinding(r *http.Request) string {
	c, err := r.Cookie(sessionCookieName())
	if err != nil {
		return ""
	}
	sum := sha256.Sum256([]byte(c.Value))
	return hex.EncodeToString(sum[:])
}

func (h *Handler) saveCeremony(w http.ResponseWriter, r *http.Request, kind, uid string, data *webauthn.SessionData, options any) {
	encoded, err := json.Marshal(data)
	if err != nil {
		http.Error(w, "Passkey setup failed", 500)
		return
	}
	db := h.svc.repo.db.WithContext(r.Context())
	if err := db.Where("expires_at <= ?", time.Now()).Delete(&entity.PasskeyCeremony{}).Error; err != nil {
		http.Error(w, "Passkey setup failed", 500)
		return
	}
	var count int64
	if err := db.Model(&entity.PasskeyCeremony{}).Count(&count).Error; err != nil || count >= 10000 {
		http.Error(w, "Too many authentication requests", 429)
		return
	}
	// Only one outstanding ceremony per browser is retained.
	if old, err := r.Cookie(passkeyCookie); err == nil {
		if err := db.Where("id = ?", credentialID([]byte(old.Value))).Delete(&entity.PasskeyCeremony{}).Error; err != nil {
			http.Error(w, "Passkey setup failed", 500)
			return
		}
	}
	token := randomHex(32)
	row := entity.PasskeyCeremony{ID: credentialID([]byte(token)), Kind: kind, UserID: uid, Data: string(encoded), ExpiresAt: time.Now().Add(ceremonyTTL)}
	if kind != "login" {
		row.SessionBinding = sessionBinding(r)
	}
	if err := db.Create(&row).Error; err != nil {
		http.Error(w, "Passkey setup failed", 500)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: passkeyCookie, Value: token, Path: "/", HttpOnly: true, Secure: h.secureCookie(), SameSite: http.SameSiteStrictMode, MaxAge: int(ceremonyTTL.Seconds())})
	writePasskeyJSON(w, options)
}

func (h *Handler) consumeCeremony(w http.ResponseWriter, r *http.Request, kind, uid string) (webauthn.SessionData, error) {
	var data webauthn.SessionData
	c, err := r.Cookie(passkeyCookie)
	if err != nil {
		return data, err
	}
	http.SetCookie(w, &http.Cookie{Name: passkeyCookie, Path: "/", MaxAge: -1, HttpOnly: true, Secure: h.secureCookie(), SameSite: http.SameSiteStrictMode})
	db := h.svc.repo.db.WithContext(r.Context())
	var row entity.PasskeyCeremony
	if err := db.Where("id = ? AND kind = ? AND user_id = ? AND expires_at > ?", credentialID([]byte(c.Value)), kind, uid, time.Now()).First(&row).Error; err != nil {
		return data, err
	}
	if kind != "login" && (row.SessionBinding == "" || row.SessionBinding != sessionBinding(r)) {
		return data, errors.New("session changed")
	}
	result := db.Where("id = ?", row.ID).Delete(&entity.PasskeyCeremony{})
	if result.Error != nil || result.RowsAffected != 1 {
		return data, errors.New("challenge already consumed")
	}
	err = json.Unmarshal([]byte(row.Data), &data)
	return data, err
}

func writePasskeyJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if err := json.NewEncoder(w).Encode(value); err != nil {
		return
	}
}

func (h *Handler) beginPasskeyLogin(w http.ResponseWriter, r *http.Request) {
	w, done := traceAuth(w, r, "beginPasskeyLogin")
	defer done()
	if !h.passkeyAllowed(w, r, true) {
		return
	}
	rp, err := passkeyRP(h.cfg.AppURL())
	if err != nil {
		http.Error(w, "Passkeys require a valid HTTPS app URL", 400)
		return
	}
	h.midd.ensureDeviceID(w, r, h.secureCookie())
	options, data, err := rp.BeginDiscoverableLogin(webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		http.Error(w, "Passkey login failed", 400)
		return
	}
	h.saveCeremony(w, r, "login", "", data, options)
}

func (h *Handler) finishPasskeyLogin(w http.ResponseWriter, r *http.Request) {
	w, done := traceAuth(w, r, "finishPasskeyLogin")
	defer done()
	if !h.passkeyAllowed(w, r, true) {
		return
	}
	rp, err := passkeyRP(h.cfg.AppURL())
	if err != nil {
		http.Error(w, "Passkey login failed", 400)
		return
	}
	data, err := h.consumeCeremony(w, r, "login", "")
	if err != nil {
		http.Error(w, "Passkey challenge expired or invalid", 400)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 128<<10)
	user, c, err := rp.FinishPasskeyLogin(func(rawID, handle []byte) (webauthn.User, error) {
		if len(handle) == 0 || len(handle) > 64 {
			return nil, errors.New("invalid user handle")
		}
		u, err := h.svc.GetUserByID(r.Context(), string(handle))
		if err != nil {
			return nil, err
		}
		return h.loadPasskeyUser(r.Context(), u)
	}, data, r)
	if err != nil || c.Authenticator.CloneWarning {
		http.Error(w, "Passkey verification failed", 401)
		return
	}
	u := user.(*passkeyUser)
	row, ok := u.rows[credentialID(c.ID)]
	encoded, err := json.Marshal(c)
	if !ok || err != nil {
		http.Error(w, "Passkey verification failed", 401)
		return
	}
	result := h.svc.repo.db.WithContext(r.Context()).Model(&entity.Passkey{}).Where("id = ? AND user_id = ? AND credential = ?", row.ID, u.user.ID, row.Credential).Update("credential", string(encoded))
	if result.Error != nil || result.RowsAffected != 1 {
		http.Error(w, "Passkey changed; try again", 409)
		return
	}
	if !h.passkeyLoginEnabled() {
		http.Error(w, "Passkey sign-in is turned off", 403)
		return
	}
	if err := h.midd.SetVerifiedSessionCookie(w, r, u.user.ID, h.svc.GetUserFilterTagIDs(r.Context(), u.user.ID), h.secureCookie()); err != nil {
		http.Error(w, "Could not start your session; try again", http.StatusInternalServerError)
		return
	}
	h.svc.RecordLogin(r.Context(), u.user.ID)
	h.syncThemeCookie(w, u.user)
	writePasskeyJSON(w, map[string]string{"redirect": h.consumeAfterLogin(w, r)})
}

func (h *Handler) beginPasskeyRegistration(w http.ResponseWriter, r *http.Request) {
	if !h.passkeyAllowed(w, r, false) {
		return
	}
	rp, err := passkeyRP(h.cfg.AppURL())
	if err != nil {
		http.Error(w, "Passkeys require a valid HTTPS app URL", 400)
		return
	}
	u, err := h.loadPasskeyUser(r.Context(), GetUser(r.Context()))
	if err != nil || len(u.creds) >= 20 {
		http.Error(w, "Cannot register another passkey", 400)
		return
	}
	if !h.stepUpOK(w, r, u) {
		return
	}
	options, data, err := rp.BeginRegistration(u, webauthn.WithExclusions(webauthn.Credentials(u.creds).CredentialDescriptors()))
	if err != nil {
		http.Error(w, "Passkey registration failed", 400)
		return
	}
	h.saveCeremony(w, r, "register", u.user.ID, data, options)
}

func (h *Handler) finishPasskeyRegistration(w http.ResponseWriter, r *http.Request) {
	if !h.passkeyAllowed(w, r, false) {
		return
	}
	rp, err := passkeyRP(h.cfg.AppURL())
	if err != nil {
		http.Error(w, "Passkey registration failed", 400)
		return
	}
	u, err := h.loadPasskeyUser(r.Context(), GetUser(r.Context()))
	if err != nil || len(u.creds) >= 20 {
		http.Error(w, "Cannot register another passkey", 400)
		return
	}
	if !h.stepUpOK(w, r, u) {
		return
	}
	data, err := h.consumeCeremony(w, r, "register", u.user.ID)
	if err != nil {
		http.Error(w, "Passkey challenge expired or invalid", 400)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 128<<10)
	c, err := rp.FinishRegistration(u, data, r)
	if err != nil {
		http.Error(w, "Passkey registration failed", 400)
		return
	}
	encoded, err := json.Marshal(c)
	if err != nil {
		http.Error(w, "Passkey registration failed", 500)
		return
	}
	row := entity.Passkey{ID: credentialID(c.ID), UserID: u.user.ID, Name: passkeyName(r.URL.Query().Get("name")), Credential: string(encoded)}
	if err := h.svc.repo.db.WithContext(r.Context()).Create(&row).Error; err != nil {
		http.Error(w, "Unable to save passkey", 409)
		return
	}
	h.midd.forgetPasskeyOwner(u.user.ID)
	// Registering required user verification on the new key, so this
	// session has just proved a passkey; do not ask again right away.
	_ = h.midd.markPasskeyVerified(w, r, h.secureCookie())
	writePasskeyJSON(w, map[string]string{"redirect": "/profile/passkeys"})
}

func (h *Handler) deletePasskey(w http.ResponseWriter, r *http.Request) {
	if !h.passkeyAllowed(w, r, false) {
		return
	}
	id := strings.TrimSpace(r.FormValue("id"))
	if _, err := hex.DecodeString(id); err != nil || len(id) != 64 {
		http.Error(w, "Invalid passkey", 400)
		return
	}
	user := GetUser(r.Context())
	// Removing a passkey always needs a fresh proof (removing the last one
	// would otherwise switch the re-verification gate off for this account).
	if !h.midd.recentPasskeyProof(r) {
		http.Redirect(w, r, "/auth/passkey/verify?next=%2Fprofile%2Fpasskeys%3Fconfirm%3Dremove", http.StatusSeeOther)
		return
	}
	if err := h.svc.repo.db.WithContext(r.Context()).Where("id = ? AND user_id = ?", id, user.ID).Delete(&entity.Passkey{}).Error; err != nil {
		http.Error(w, "Unable to remove passkey", 500)
		return
	}
	h.midd.forgetPasskeyOwner(user.ID)
	http.Redirect(w, r, "/profile/passkeys", http.StatusSeeOther)
}

func (h *Handler) passkeyPage(w http.ResponseWriter, r *http.Request) {
	if !h.passkeyAllowed(w, r, false) {
		return
	}
	user := GetUser(r.Context())
	var rows []entity.Passkey
	if err := h.svc.repo.db.WithContext(r.Context()).Where("user_id = ?", user.ID).Order("created_at DESC").Find(&rows).Error; err != nil {
		http.Error(w, "Unable to load passkeys", 500)
		return
	}
	state := view.PasskeyPageState{
		SSORequired:   h.ssoRequired(),
		ReverifyHours: h.passkeyReverifyHours(),
		NeedsReauth:   len(rows) == 0 && !h.midd.recentLogin(r),
		ConfirmRemove: r.URL.Query().Get("confirm") == "remove" && h.midd.recentPasskeyProof(r),
		Required:      len(rows) == 0 && h.midd.passkeyRequired(),
	}
	view.PasskeyPage(user, rows, state).Render(r.Context(), w)
}

// passkeyName trims a user-supplied label ("MacBook", "iPhone") to something
// safe to store and show. Empty is fine; the page falls back to the ID.
func passkeyName(raw string) string {
	raw = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, strings.TrimSpace(raw))
	if runes := []rune(raw); len(runes) > 40 {
		raw = string(runes[:40])
	}
	return raw
}

func (h *Handler) passkeyReverifyHours() int {
	p, ok := h.cfg.(interface{ PasskeyReverifyHours() int })
	if !ok || !h.passkeyEnabled() {
		return 0
	}
	if policy, ok := h.cfg.(interface{ PasskeyPeriodicReverify() bool }); ok && !policy.PasskeyPeriodicReverify() {
		return 0
	}
	return p.PasskeyReverifyHours()
}

// verifyAllowed gates the re-verification endpoints: passkeys on, a
// same-origin request, and a signed-in user. Required SSO does not block it:
// this is a second factor on top of SSO, not a way to sign in.
func (h *Handler) verifyAllowed(w http.ResponseWriter, r *http.Request) *entity.User {
	if !h.passkeyEnabled() && r.URL.Query().Get("gate") == "" {
		http.Error(w, "Passkey verification unavailable", http.StatusForbidden)
		return nil
	}
	if err := http.NewCrossOriginProtection().Check(r); err != nil {
		http.Error(w, "Cross-site request refused", http.StatusForbidden)
		return nil
	}
	user := GetUser(r.Context())
	if user == nil || !user.Approved {
		http.Error(w, "Sign in first", http.StatusUnauthorized)
		return nil
	}
	return user
}

func (h *Handler) passkeyVerifyPage(w http.ResponseWriter, r *http.Request) {
	user := GetUser(r.Context())
	if user == nil {
		http.Redirect(w, r, "/auth/login", http.StatusFound)
		return
	}
	next := safeNext(r.URL.Query().Get("next"))
	if !h.passkeyEnabled() && r.URL.Query().Get("gate") == "" {
		http.Redirect(w, r, next, http.StatusFound)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	gate := r.URL.Query().Get("gate")
	if gate != "" && !h.midd.registeredSensitiveGate(gate) {
		http.Error(w, "Invalid sensitive gate", http.StatusBadRequest)
		return
	}
	advanced := sensitiveGrantScope(gate) == "admin-advanced"
	// Recheck only existing proofs; never mint a grant or refresh its lifetime.
	// A gate-less verification can also be a profile step-up, so require a
	// recent proof rather than relying on the longer periodic login window.
	if r.URL.Query().Get("recheck") == "1" {
		granted := user.Approved && h.midd.recentPasskeyProof(r)
		if gate != "" {
			granted = user.Approved && h.midd.sensitiveGrant(r, user.ID, gate)
		}
		if !granted {
			http.Error(w, "Verification still required", http.StatusPreconditionRequired)
			return
		}
		writePasskeyJSON(w, map[string]string{"redirect": next})
		return
	}
	if gate != "" && user.Approved && h.midd.sensitiveGrant(r, user.ID, gate) {
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	view.PasskeyVerifyPage(user, h.passkeyReverifyHours(), gate, advanced, gate == "" && h.midd.sessionsTracked() && sessionIDFrom(r.Context()) != "").Render(r.Context(), w)
}

func (h *Handler) beginPasskeyVerify(w http.ResponseWriter, r *http.Request) {
	w, done := traceAuth(w, r, "beginPasskeyVerify")
	defer done()
	user := h.verifyAllowed(w, r)
	if user == nil {
		return
	}
	rp, err := passkeyRP(h.cfg.AppURL())
	if err != nil {
		http.Error(w, "Passkeys require a valid HTTPS app URL", 400)
		return
	}
	u, err := h.loadPasskeyUser(r.Context(), user)
	if err != nil || len(u.creds) == 0 {
		http.Error(w, "No passkey registered for this account", 400)
		return
	}
	options, data, err := rp.BeginLogin(u, webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		http.Error(w, "Passkey verification failed", 400)
		return
	}
	kind, ok := h.sensitiveVerifyKind(r)
	if !ok {
		http.Error(w, "Invalid sensitive gate", 400)
		return
	}
	h.saveCeremony(w, r, kind, u.user.ID, data, options)
}

func (h *Handler) finishPasskeyVerify(w http.ResponseWriter, r *http.Request) {
	w, done := traceAuth(w, r, "finishPasskeyVerify")
	defer done()
	user := h.verifyAllowed(w, r)
	if user == nil {
		return
	}
	rp, err := passkeyRP(h.cfg.AppURL())
	if err != nil {
		http.Error(w, "Passkey verification failed", 400)
		return
	}
	u, err := h.loadPasskeyUser(r.Context(), user)
	if err != nil || len(u.creds) == 0 {
		http.Error(w, "No passkey registered for this account", 400)
		return
	}
	kind, valid := h.sensitiveVerifyKind(r)
	if !valid {
		http.Error(w, "Invalid sensitive gate", 400)
		return
	}
	data, err := h.consumeCeremony(w, r, kind, u.user.ID)
	if err != nil {
		http.Error(w, "Passkey challenge expired or invalid", 400)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 128<<10)
	c, err := rp.FinishLogin(u, data, r)
	if err != nil || c.Authenticator.CloneWarning {
		http.Error(w, "Passkey verification failed", 401)
		return
	}
	row, ok := u.rows[credentialID(c.ID)]
	encoded, err := json.Marshal(c)
	if !ok || err != nil {
		http.Error(w, "Passkey verification failed", 401)
		return
	}
	result := h.svc.repo.db.WithContext(r.Context()).Model(&entity.Passkey{}).Where("id = ? AND user_id = ? AND credential = ?", row.ID, u.user.ID, row.Credential).Update("credential", string(encoded))
	if result.Error != nil || result.RowsAffected != 1 {
		http.Error(w, "Passkey changed; try again", 409)
		return
	}
	if strings.HasPrefix(kind, "stepup:") {
		if !h.midd.markSensitiveGrant(r, u.user.ID, strings.TrimPrefix(kind, "stepup:")) {
			http.Error(w, "Unable to grant sensitive access", 503)
			return
		}
	} else if err := h.midd.markPasskeyVerified(w, r, h.secureCookie()); err != nil {
		http.Error(w, "Session expired; sign in again", 401)
		return
	}
	writePasskeyJSON(w, map[string]string{"redirect": safeNext(r.URL.Query().Get("next"))})
}

// stepUpOK lets a user enrol their first passkey freely, but once they own
// one, adding another needs a passkey proof from the last few minutes. The
// browser gets 428 and passkey.js sends the user to the verify screen.
func (h *Handler) stepUpOK(w http.ResponseWriter, r *http.Request, u *passkeyUser) bool {
	if len(u.creds) == 0 {
		// First passkey: nothing to verify with, so the proof is a fresh
		// sign-in. Stops a stolen cookie from enrolling the attacker's key
		// on an account that has none.
		if h.midd.recentLogin(r) {
			return true
		}
		w.Header().Set("X-Wick-Reauth", "1")
		http.Error(w, "Sign in again to add your first passkey", http.StatusPreconditionRequired)
		return false
	}
	if h.midd.recentPasskeyProof(r) {
		return true
	}
	w.Header().Set("X-Wick-Passkey-Required", "1")
	http.Error(w, "Confirm with an existing passkey first", http.StatusPreconditionRequired)
	return false
}

// traceAuth writes one line per passkey ceremony step with its status and
// duration. A failing sign-in otherwise leaves nothing to read: the browser
// only shows what a proxy in front of wick returned.
func traceAuth(w http.ResponseWriter, r *http.Request, step string) (http.ResponseWriter, func()) {
	rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
	start := time.Now()
	return rec, func() {
		ev := log.Info()
		if rec.status >= 500 {
			ev = log.Error()
		} else if rec.status >= 400 {
			ev = log.Warn()
		}
		// Header names with their sizes (never values: they carry cookies),
		// so a proxy refusing the response can be matched to what was sent.
		total, sizes := 0, map[string]int{}
		for k, vs := range rec.Header() {
			for _, v := range vs {
				total += len(k) + len(v) + 4
				sizes[k] += len(v)
			}
		}
		ev.Str("step", step).Int("status", rec.status).Dur("took", time.Since(start)).
			Int("header_bytes", total).Interface("header_sizes", sizes).
			Int("set_cookies", len(rec.Header().Values("Set-Cookie"))).
			Str("request_id", r.Header.Get("X-Request-Id")).Msg("passkey: ceremony step")
	}
}

type statusRecorder struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (s *statusRecorder) WriteHeader(code int) {
	if !s.wrote {
		s.status, s.wrote = code, true
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	s.wrote = true
	return s.ResponseWriter.Write(b)
}

func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (h *Handler) sensitiveVerifyKind(r *http.Request) (string, bool) {
	gate := r.URL.Query().Get("gate")
	if gate == "" {
		return "verify", true
	}
	if !h.midd.registeredSensitiveGate(gate) || sessionBinding(r) == "" {
		return "", false
	}
	if _, err := r.Cookie(impersonatorCookieName); err == nil {
		return "", false
	}
	return "stepup:" + gate, true
}
