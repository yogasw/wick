package login

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"math/big"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/login/view"
	"github.com/yogasw/wick/internal/pkg/ui"
)

// devices.go is the Devices page and new-browser approval.
//
// Approval works like a messenger's "confirm on your other device", with a
// passkey on top: the new browser (already past SSO/password, stuck at the
// passkey screen because its passkey lives elsewhere) asks for approval and
// shows a number. The person's signed-in browser lists the request, they pick
// the same number and prove a passkey there; the new browser then counts as
// passkey-verified. A wrong number refuses the request and signs the new
// browser out. Requests live approvalTTL and are used once.

const (
	approvalRequestPath = "/auth/passkey/approval/request"
	approvalStatusPath  = "/auth/passkey/approval/status"
	approvalTTL         = 2 * time.Minute
	// approveProofWindow: approving needs a passkey proof this recent, so
	// the approver confirms each request with their passkey.
	approveProofWindow = 2 * time.Minute
	// approvalBurst caps requests per account per approvalBurstWindow.
	approvalBurst       = 5
	approvalBurstWindow = 10 * time.Minute
	// newDeviceWindow: an unacknowledged sign-in older than this no longer
	// lights the account menu.
	newDeviceWindow = 7 * 24 * time.Hour
	deviceAlertTTL  = 30 * time.Second
)

type deviceAlertEntry struct {
	n  int
	at time.Time
}

type deviceAlertCache struct {
	mu   sync.Mutex
	rows map[string]deviceAlertEntry
}

// deviceAlertCount is the account-menu badge: sign-ins on other browsers the
// person has not looked at yet, plus requests waiting for their approval.
func (m *Middleware) deviceAlertCount(userID, sid string) int {
	if !m.sessionsTracked() {
		return 0
	}
	key := userID + "|" + sid
	m.deviceAlerts.mu.Lock()
	if e, ok := m.deviceAlerts.rows[key]; ok && time.Since(e.at) < deviceAlertTTL {
		m.deviceAlerts.mu.Unlock()
		return e.n
	}
	m.deviceAlerts.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	now := time.Now().UTC()
	db := m.svc.repo.db.WithContext(ctx)
	var fresh, waiting int64
	if err := db.Model(&entity.UserSession{}).
		Where("user_id = ? AND id <> ? AND acknowledged = ? AND revoked_at IS NULL AND expires_at > ? AND created_at > ?", userID, sid, false, now, now.Add(-newDeviceWindow)).
		Count(&fresh).Error; err != nil {
		return 0
	}
	if err := db.Model(&entity.LoginApproval{}).
		Where("user_id = ? AND session_id <> ? AND status = ? AND expires_at > ?", userID, sid, "pending", now).
		Count(&waiting).Error; err != nil {
		return 0
	}
	n := int(fresh + waiting)
	m.deviceAlerts.mu.Lock()
	if m.deviceAlerts.rows == nil {
		m.deviceAlerts.rows = map[string]deviceAlertEntry{}
	}
	if len(m.deviceAlerts.rows) > 20000 {
		m.deviceAlerts.rows = map[string]deviceAlertEntry{}
	}
	m.deviceAlerts.rows[key] = deviceAlertEntry{n: n, at: time.Now()}
	m.deviceAlerts.mu.Unlock()
	return n
}

func (m *Middleware) forgetDeviceAlert(userID string) {
	m.deviceAlerts.mu.Lock()
	defer m.deviceAlerts.mu.Unlock()
	for k := range m.deviceAlerts.rows {
		if strings.HasPrefix(k, userID+"|") {
			delete(m.deviceAlerts.rows, k)
		}
	}
}

func (h *Handler) registerDeviceRoutes(mux *http.ServeMux, midd *Middleware) {
	mux.Handle("GET /profile/devices", midd.RequireAuth(http.HandlerFunc(h.devicesPage)))
	mux.Handle("GET /profile/devices/pending", midd.RequireAuth(http.HandlerFunc(h.devicesPending)))
	mux.Handle("GET /profile/devices/alerts", midd.RequireAuth(http.HandlerFunc(h.devicesAlerts)))
	mux.Handle("POST /profile/devices/revoke", midd.RequireAuth(http.HandlerFunc(h.revokeDevice)))
	mux.Handle("POST /profile/devices/revoke-others", midd.RequireAuth(http.HandlerFunc(h.revokeOtherDevices)))
	mux.Handle("POST /profile/devices/approve", midd.RequireAuth(http.HandlerFunc(h.approveDevice)))
	mux.Handle("POST /profile/devices/deny", midd.RequireAuth(http.HandlerFunc(h.denyDevice)))
	// The waiting browser is held at the passkey gate, which exempts these
	// two paths; they check the signed-in user themselves.
	mux.Handle("POST "+approvalRequestPath, http.HandlerFunc(h.requestApproval))
	mux.Handle("GET "+approvalStatusPath, http.HandlerFunc(h.approvalStatus))
}

// devicesReady answers 404 when sessions are not tracked (no database) and
// refuses cross-site writes.
func (h *Handler) devicesReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !h.midd.sessionsTracked() {
		http.NotFound(w, r)
		return false
	}
	if write {
		if err := http.NewCrossOriginProtection().Check(r); err != nil {
			http.Error(w, "Cross-site request refused", http.StatusForbidden)
			return false
		}
		// Viewing as someone else never signs their devices out or approves
		// a sign-in for them.
		if _, err := r.Cookie(impersonatorCookieName); err == nil {
			http.Error(w, "Unavailable while viewing as another user", http.StatusForbidden)
			return false
		}
	}
	return true
}

func (h *Handler) pendingApprovals(ctx context.Context, userID, exceptSID string) []entity.LoginApproval {
	var rows []entity.LoginApproval
	if err := h.svc.repo.db.WithContext(ctx).
		Where("user_id = ? AND session_id <> ? AND status = ? AND expires_at > ?", userID, exceptSID, "pending", time.Now().UTC()).
		Order("created_at DESC").Find(&rows).Error; err != nil {
		log.Debug().Err(err).Msg("login: could not list sign-in approvals")
	}
	return rows
}

func (h *Handler) devicesPage(w http.ResponseWriter, r *http.Request) {
	if !h.devicesReady(w, r, false) {
		return
	}
	user := GetUser(r.Context())
	sid := sessionIDFrom(r.Context())
	rows, err := h.midd.listSessions(r.Context(), user.ID)
	if err != nil {
		http.Error(w, "Unable to load devices", http.StatusInternalServerError)
		return
	}
	state := view.DevicesState{
		Passkeys: h.passkeyEnabled(),
		Notice:   r.URL.Query().Get("done"),
	}
	for _, s := range rows {
		d := view.DeviceRow{
			ID: s.ID, Label: DeviceLabel(s.UserAgent), IP: s.LastIP, Method: s.Method,
			SignedInAt: s.CreatedAt, LastSeenAt: s.LastSeenAt, PasskeyAt: s.PasskeyAt,
			Current: s.ID == sid, New: !s.Acknowledged && s.ID != sid,
		}
		if d.IP == "" {
			d.IP = s.IP
		}
		state.Devices = append(state.Devices, d)
	}
	// This browser first, then most recently active.
	sort.SliceStable(state.Devices, func(i, j int) bool { return state.Devices[i].Current && !state.Devices[j].Current })
	for _, a := range h.pendingApprovals(r.Context(), user.ID, sid) {
		state.Requests = append(state.Requests, view.ApprovalRow{
			ID: a.ID, Label: DeviceLabel(a.UserAgent), IP: a.IP, CreatedAt: a.CreatedAt, Choices: parseChoices(a.Choices),
		})
	}
	w.Header().Set("Cache-Control", "no-store")
	view.DevicesPage(user, state).Render(r.Context(), w)
	// Looking at the list acknowledges every sign-in on it.
	if err := h.svc.repo.db.WithContext(r.Context()).Model(&entity.UserSession{}).
		Where("user_id = ? AND acknowledged = ?", user.ID, false).Update("acknowledged", true).Error; err == nil {
		h.midd.forgetDeviceAlert(user.ID)
	}
}

// devicesPending lets the Devices page refresh itself when a request arrives.
func (h *Handler) devicesPending(w http.ResponseWriter, r *http.Request) {
	if !h.devicesReady(w, r, false) {
		return
	}
	user := GetUser(r.Context())
	ids := []string{}
	for _, a := range h.pendingApprovals(r.Context(), user.ID, sessionIDFrom(r.Context())) {
		ids = append(ids, a.ID)
	}
	writePasskeyJSON(w, map[string]any{"pending": ids})
}

// devicesAlerts is the account-menu badge for the Svelte sidebars, which do
// not render through the templ nav: new sign-ins + waiting approvals.
func (h *Handler) devicesAlerts(w http.ResponseWriter, r *http.Request) {
	writePasskeyJSON(w, map[string]int{"count": ui.DeviceAlertCount(r.Context())})
}

func (h *Handler) revokeDevice(w http.ResponseWriter, r *http.Request) {
	if !h.devicesReady(w, r, true) {
		return
	}
	user := GetUser(r.Context())
	id := strings.TrimSpace(r.FormValue("id"))
	if id == "" || len(id) > 64 {
		http.Error(w, "Invalid device", http.StatusBadRequest)
		return
	}
	if _, err := h.midd.revokeSessions(r.Context(), user.ID, []string{id}, ""); err != nil {
		http.Error(w, "Unable to sign the device out", http.StatusInternalServerError)
		return
	}
	if id == sessionIDFrom(r.Context()) {
		clearCookie(w)
		http.Redirect(w, r, "/auth/login", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/profile/devices?done=signed-out", http.StatusSeeOther)
}

func (h *Handler) revokeOtherDevices(w http.ResponseWriter, r *http.Request) {
	if !h.devicesReady(w, r, true) {
		return
	}
	user := GetUser(r.Context())
	sid := sessionIDFrom(r.Context())
	if sid == "" {
		http.Error(w, "Unknown session", http.StatusBadRequest)
		return
	}
	if _, err := h.midd.revokeSessions(r.Context(), user.ID, nil, sid); err != nil {
		http.Error(w, "Unable to sign other devices out", http.StatusInternalServerError)
		return
	}
	// Requests from browsers just signed out are moot.
	h.svc.repo.db.WithContext(r.Context()).Model(&entity.LoginApproval{}).
		Where("user_id = ? AND status = ? AND session_id <> ?", user.ID, "pending", sid).Update("status", "denied")
	http.Redirect(w, r, "/profile/devices?done=others-signed-out", http.StatusSeeOther)
}

func (h *Handler) loadPendingApproval(ctx context.Context, userID, id string) (entity.LoginApproval, bool) {
	var a entity.LoginApproval
	if id == "" || len(id) > 64 {
		return a, false
	}
	err := h.svc.repo.db.WithContext(ctx).
		Where("id = ? AND user_id = ? AND status = ? AND expires_at > ?", id, userID, "pending", time.Now().UTC()).Take(&a).Error
	return a, err == nil
}

// decideApproval moves a pending request to status, once.
func (h *Handler) decideApproval(ctx context.Context, a entity.LoginApproval, status, bySID string) bool {
	now := time.Now().UTC()
	res := h.svc.repo.db.WithContext(ctx).Model(&entity.LoginApproval{}).
		Where("id = ? AND status = ?", a.ID, "pending").
		Updates(map[string]any{"status": status, "decided_by_session": bySID, "decided_at": now})
	h.midd.forgetDeviceAlert(a.UserID)
	return res.Error == nil && res.RowsAffected == 1
}

func (h *Handler) approveDevice(w http.ResponseWriter, r *http.Request) {
	if !h.devicesReady(w, r, true) {
		return
	}
	user := GetUser(r.Context())
	sid := sessionIDFrom(r.Context())
	a, ok := h.loadPendingApproval(r.Context(), user.ID, strings.TrimSpace(r.FormValue("id")))
	if !ok || sid == "" || a.SessionID == sid {
		http.Error(w, "This request has expired or was already answered", http.StatusGone)
		return
	}
	// Every approval is confirmed with a passkey on this browser.
	auth, _ := h.midd.currentAuth(r)
	if !within(auth.PasskeyAt, approveProofWindow) {
		w.Header().Set("X-Wick-Passkey-Required", "1")
		http.Error(w, "Confirm with your passkey first", http.StatusPreconditionRequired)
		return
	}
	code, err := strconv.Atoi(strings.TrimSpace(r.FormValue("code")))
	if err != nil || code != a.Code {
		// A wrong pick refuses the request outright: no second guess, and
		// the waiting browser is signed out.
		h.decideApproval(r.Context(), a, "denied", sid)
		_, _ = h.midd.revokeSessions(r.Context(), user.ID, []string{a.SessionID}, "")
		log.Warn().Str("user_id", user.ID).Str("approval", a.ID).Msg("login: sign-in approval refused (number did not match)")
		http.Error(w, "That number does not match the other screen. The request was refused and that browser signed out.", http.StatusConflict)
		return
	}
	if !h.decideApproval(r.Context(), a, "approved", sid) {
		http.Error(w, "This request has expired or was already answered", http.StatusGone)
		return
	}
	log.Info().Str("user_id", user.ID).Str("approval", a.ID).Str("device", DeviceLabel(a.UserAgent)).Msg("login: new browser approved from another device")
	writePasskeyJSON(w, map[string]string{"status": "approved"})
}

func (h *Handler) denyDevice(w http.ResponseWriter, r *http.Request) {
	if !h.devicesReady(w, r, true) {
		return
	}
	user := GetUser(r.Context())
	sid := sessionIDFrom(r.Context())
	a, ok := h.loadPendingApproval(r.Context(), user.ID, strings.TrimSpace(r.FormValue("id")))
	if ok && a.SessionID != sid && h.decideApproval(r.Context(), a, "denied", sid) {
		_, _ = h.midd.revokeSessions(r.Context(), user.ID, []string{a.SessionID}, "")
		log.Warn().Str("user_id", user.ID).Str("approval", a.ID).Msg("login: sign-in approval denied")
	}
	http.Redirect(w, r, "/profile/devices?done=denied", http.StatusSeeOther)
}

// requestApproval is called by the waiting browser from the verify screen.
func (h *Handler) requestApproval(w http.ResponseWriter, r *http.Request) {
	user := h.verifyAllowed(w, r)
	if user == nil {
		return
	}
	sid := sessionIDFrom(r.Context())
	if !h.midd.sessionsTracked() || sid == "" {
		http.Error(w, "Approval from another device is unavailable", http.StatusBadRequest)
		return
	}
	if !h.midd.userHasPasskey(r.Context(), user.ID) {
		http.Error(w, "No passkey on this account to approve with", http.StatusBadRequest)
		return
	}
	db := h.svc.repo.db.WithContext(r.Context())
	now := time.Now().UTC()
	var recent int64
	if err := db.Model(&entity.LoginApproval{}).Where("user_id = ? AND created_at > ?", user.ID, now.Add(-approvalBurstWindow)).Count(&recent).Error; err != nil {
		http.Error(w, "Approval request failed", http.StatusInternalServerError)
		return
	}
	if recent >= approvalBurst {
		http.Error(w, "Too many approval requests. Wait a few minutes and try again.", http.StatusTooManyRequests)
		return
	}
	// One open request per browser.
	db.Model(&entity.LoginApproval{}).Where("session_id = ? AND status = ?", sid, "pending").Update("status", "denied")
	code, choices, err := approvalNumbers()
	if err != nil {
		http.Error(w, "Approval request failed", http.StatusInternalServerError)
		return
	}
	id, err := randomID()
	if err != nil {
		http.Error(w, "Approval request failed", http.StatusInternalServerError)
		return
	}
	a := entity.LoginApproval{
		ID: id, UserID: user.ID, SessionID: sid, Code: code, Choices: formatChoices(choices),
		UserAgent: truncate(userAgent(r), 512), IP: clientIP(r), Status: "pending",
		CreatedAt: now, ExpiresAt: now.Add(approvalTTL),
	}
	if err := db.Create(&a).Error; err != nil {
		http.Error(w, "Approval request failed", http.StatusInternalServerError)
		return
	}
	h.midd.forgetDeviceAlert(user.ID)
	if h.midd.notify != nil {
		label := DeviceLabel(a.UserAgent)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			h.midd.notify(ctx, user.ID, "Approve a new sign-in?",
				label+" ("+a.IP+") is signing in to your account and waits for your approval. Open Devices to answer.",
				"/profile/devices")
		}()
	}
	writePasskeyJSON(w, map[string]any{"id": a.ID, "code": a.Code, "expires_in": int(approvalTTL.Seconds())})
}

// approvalStatus is polled by the waiting browser. Once approved it marks this
// browser passkey-verified (one use) and returns where to go.
func (h *Handler) approvalStatus(w http.ResponseWriter, r *http.Request) {
	user := GetUser(r.Context())
	sid := sessionIDFrom(r.Context())
	if user == nil || sid == "" || !h.midd.sessionsTracked() {
		http.Error(w, "Sign in first", http.StatusUnauthorized)
		return
	}
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	var a entity.LoginApproval
	if id == "" || len(id) > 64 || h.svc.repo.db.WithContext(r.Context()).
		Where("id = ? AND user_id = ? AND session_id = ?", id, user.ID, sid).Take(&a).Error != nil {
		writePasskeyJSON(w, map[string]string{"status": "expired"})
		return
	}
	switch {
	case a.Status == "approved":
		res := h.svc.repo.db.WithContext(r.Context()).Model(&entity.LoginApproval{}).
			Where("id = ? AND status = ?", a.ID, "approved").Update("status", "used")
		if res.Error != nil || res.RowsAffected != 1 {
			writePasskeyJSON(w, map[string]string{"status": "expired"})
			return
		}
		if err := h.midd.markPasskeyVerified(w, r, h.secureCookie()); err != nil {
			http.Error(w, "Session expired; sign in again", http.StatusUnauthorized)
			return
		}
		writePasskeyJSON(w, map[string]string{"status": "approved", "redirect": safeNext(r.URL.Query().Get("next"))})
	case a.Status == "denied":
		writePasskeyJSON(w, map[string]string{"status": "denied"})
	case a.Status == "pending" && time.Now().Before(a.ExpiresAt):
		writePasskeyJSON(w, map[string]any{"status": "pending", "expires_in": int(time.Until(a.ExpiresAt).Seconds())})
	default:
		writePasskeyJSON(w, map[string]string{"status": "expired"})
	}
}

// approvalNumbers draws the code (10..99) and three distinct choices that
// include it, in random order.
func approvalNumbers() (int, []int, error) {
	pick := func() (int, error) {
		n, err := rand.Int(rand.Reader, big.NewInt(90))
		if err != nil {
			return 0, err
		}
		return int(n.Int64()) + 10, nil
	}
	code, err := pick()
	if err != nil {
		return 0, nil, err
	}
	choices := []int{code}
	for len(choices) < 3 {
		n, err := pick()
		if err != nil {
			return 0, nil, err
		}
		dup := false
		for _, c := range choices {
			if c == n {
				dup = true
			}
		}
		if !dup {
			choices = append(choices, n)
		}
	}
	for i := len(choices) - 1; i > 0; i-- {
		j, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			return 0, nil, err
		}
		k := int(j.Int64())
		choices[i], choices[k] = choices[k], choices[i]
	}
	return code, choices, nil
}

func formatChoices(c []int) string {
	b, _ := json.Marshal(c)
	return string(b)
}

func parseChoices(s string) []int {
	var c []int
	_ = json.Unmarshal([]byte(s), &c)
	return c
}
