package admin

import (
	"net/http"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/login"
)

// impersonate.go lets an admin view wick as another user ("switch user") and
// switch back.
//
// How the return trip works: the session cookie is replaced with the target
// user's, and the ORIGINAL admin id is stored in a second, separate cookie.
// "Back" reads that cookie, restores the admin session, and clears it. Keeping
// the origin outside the session cookie means the impersonated session is a
// completely ordinary one — every downstream permission check sees the target
// user and nothing has to learn about impersonation to be correct.
//
// Guard rails, because this hands one account another's access:
//
//   - Admin-only, enforced by the route wrapper.
//   - Refuses your own account: switching into yourself is a no-op that only
//     strands the return cookie.
//   - Refuses an unapproved account, which cannot do anything to look at.
//   - Admin targets ARE allowed, so support can reproduce what another admin
//     sees. That is a deliberate widening of an earlier rule that blocked
//     them: it means one admin account reaches every other admin's access,
//     including the owner's, so removing an admin's privileges no longer
//     contains them. The audit log is what carries the weight now.
//   - Both directions are logged with both ids, so the audit trail says who
//     acted as whom rather than showing the target acting alone.

// impersonateCookie holds the impersonating admin's user id while a switch is
// active. Separate from the session cookie so the active session stays a plain
// one and no permission check needs special handling.
const impersonateCookie = "wick_impersonator"

// startImpersonation switches the caller's session to the target user.
func (h *Handler) startImpersonation(w http.ResponseWriter, r *http.Request) {
	if h.configs != nil && h.configs.SSORequired() {
		http.Error(w, "Impersonation is disabled when SSO is required", http.StatusForbidden)
		return
	}
	admin := login.GetUser(r.Context())
	if admin == nil || !admin.IsAdmin() {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	targetID := r.PathValue("id")
	if targetID == "" || targetID == admin.ID {
		http.Redirect(w, r, "/admin/users", http.StatusFound)
		return
	}

	target, err := h.repo.GetUser(r.Context(), targetID)
	if err != nil || target == nil {
		http.Error(w, "user not found", http.StatusNotFound)
		return
	}
	if !target.Approved {
		// An unapproved account cannot do anything anyway; switching into one
		// would just look broken.
		http.Error(w, "cannot impersonate an unapproved account", http.StatusForbidden)
		return
	}

	secure := h.secureCookie(r)
	ticket, err := h.midd.ImpersonationTicket(admin.ID, target.ID, impersonateTTLSeconds*time.Second)
	if err != nil {
		http.Error(w, "cannot start impersonation", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     impersonateCookie,
		Value:    ticket,
		Path:     "/",
		MaxAge:   int(impersonateTTLSeconds),
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
	// The admin passed their own passkey gate to reach this route; the
	// switched session must not then demand the target's passkey.
	h.midd.RevokeCurrentSession(r)
	if err := h.midd.SetViewAsSessionCookie(w, r, target.ID, h.auth.GetUserFilterTagIDs(r.Context(), target.ID), secure); err != nil {
		http.Error(w, "cannot start impersonation", http.StatusInternalServerError)
		return
	}

	log.Warn().
		Str("admin_id", admin.ID).
		Str("admin_email", admin.Email).
		Str("target_id", target.ID).
		Str("target_email", target.Email).
		// Admin→admin is the case with no privilege ceiling left above it,
		// so it is called out by name: an auditor grepping for it should not
		// have to re-derive who was an admin at the time.
		Bool("target_is_admin", target.IsAdmin()).
		Bool("target_is_owner", target.IsOwner).
		Msg("admin: impersonation started")

	http.Redirect(w, r, "/", http.StatusFound)
}

// stopImpersonation restores the original admin session.
func (h *Handler) stopImpersonation(w http.ResponseWriter, r *http.Request) {
	if h.configs != nil && h.configs.SSORequired() {
		clearImpersonateCookie(w, r, h.secureCookie(r))
		h.midd.ClearSessionCookie(w)
		http.Redirect(w, r, "/auth/login", http.StatusSeeOther)
		return
	}
	c, err := r.Cookie(impersonateCookie)
	if err != nil || c.Value == "" {
		// Nothing to return to. Send them home rather than erroring: the most
		// likely cause is a stale tab, not an attack.
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	adminID, ok := h.midd.OpenImpersonationTicket(c.Value, userIDOf(login.GetUser(r.Context())))
	if !ok {
		// Forged, expired, or issued for another account: never restore.
		clearImpersonateCookie(w, r, h.secureCookie(r))
		h.midd.ClearSessionCookie(w)
		http.Redirect(w, r, "/auth/login", http.StatusFound)
		return
	}

	adminUser, err := h.repo.GetUser(r.Context(), adminID)
	if err != nil || adminUser == nil || !adminUser.IsAdmin() {
		// The stored id must STILL be an admin. If that account was demoted or
		// deleted mid-session, restoring it would re-grant privileges that were
		// deliberately taken away — so drop the session entirely instead.
		clearImpersonateCookie(w, r, h.secureCookie(r))
		h.midd.ClearSessionCookie(w)
		http.Redirect(w, r, "/auth/login", http.StatusFound)
		return
	}

	current := login.GetUser(r.Context())
	clearImpersonateCookie(w, r, h.secureCookie(r))
	h.midd.RevokeCurrentSession(r)
	if err := h.midd.SetSessionCookie(w, r, adminUser.ID,
		h.auth.GetUserFilterTagIDs(r.Context(), adminUser.ID), h.secureCookie(r)); err != nil {
		http.Redirect(w, r, "/auth/login", http.StatusFound)
		return
	}

	log.Warn().
		Str("admin_id", adminUser.ID).
		Str("was_acting_as", userIDOf(current)).
		Msg("admin: impersonation ended")

	http.Redirect(w, r, "/admin/users", http.StatusFound)
}

// impersonateTTLSeconds bounds how long the return ticket lives. Long enough
// for real debugging, short enough that a forgotten switch expires.
const impersonateTTLSeconds = 2 * 60 * 60

// secureCookie decides the Secure flag the same way sign-in does (an https
// app URL), plus a direct TLS connection. Deciding it from r.TLS alone wrote
// the switched sessions without Secure behind a TLS-terminating proxy, while
// sign-in had written the admin's with it — two cookies of one name that a
// browser keeps apart by their attributes, so "Back to my account" could hand
// the browser a session it did not send back.
func (h *Handler) secureCookie(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return h.configs != nil && strings.HasPrefix(h.configs.AppURL(), "https")
}

func clearImpersonateCookie(w http.ResponseWriter, r *http.Request, secure bool) {
	http.SetCookie(w, &http.Cookie{
		Name:     impersonateCookie,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
}

// IsImpersonating reports whether the current request runs inside a switch, so
// the UI can show a banner with a way back. Without that, an admin can forget
// they are someone else and misread everything they see.
func IsImpersonating(r *http.Request) bool {
	c, err := r.Cookie(impersonateCookie)
	return err == nil && c.Value != ""
}

func userIDOf(u *entity.User) string {
	if u == nil {
		return ""
	}
	return u.ID
}
