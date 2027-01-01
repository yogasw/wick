package login

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
	"github.com/yogasw/wick/internal/entity"
	"gorm.io/gorm"
)

// sessions.go makes browser sessions revocable.
//
// The cookie stays an encrypted, self-contained payload, but it now names a
// UserSession row (payload.SID) and the Session middleware refuses a cookie
// whose row is missing, revoked or expired. That row is what the Devices page
// lists and what "Sign out" flips.
//
// The database is ~30ms away, so the row is cached per process for
// sessionCacheTTL: signing a device out takes effect within that window
// (immediately in this process), and last-seen is written at most every
// sessionTouchEvery.

const (
	sessionCacheTTL   = 30 * time.Second
	sessionTouchEvery = 5 * time.Minute
	// sessionHistoryKeep: revoked/expired rows stay this long for the record.
	sessionHistoryKeep = 30 * 24 * time.Hour
)

var errSessionGone = errors.New("session signed out")

type sessionCacheEntry struct {
	row entity.UserSession
	at  time.Time
}

type sessionCache struct {
	mu   sync.Mutex
	rows map[string]sessionCacheEntry
}

func (c *sessionCache) get(id string) (entity.UserSession, time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.rows[id]
	return e.row, e.at, ok
}

func (c *sessionCache) put(row entity.UserSession) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.rows == nil {
		c.rows = map[string]sessionCacheEntry{}
	}
	// Bounded: a busy install drops stale entries instead of growing.
	if len(c.rows) > 20000 {
		for k, e := range c.rows {
			if time.Since(e.at) > sessionCacheTTL {
				delete(c.rows, k)
			}
		}
	}
	c.rows[row.ID] = sessionCacheEntry{row: row, at: time.Now()}
}

func (c *sessionCache) forget(ids ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, id := range ids {
		delete(c.rows, id)
	}
}

func (c *sessionCache) forgetUser(userID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, e := range c.rows {
		if e.row.UserID == userID {
			delete(c.rows, k)
		}
	}
}

// sessionsTracked reports whether this middleware has a database to keep
// session rows in. Unit tests built without one keep the stateless cookie.
func (m *Middleware) sessionsTracked() bool {
	return m != nil && m.svc != nil && m.svc.repo != nil && m.svc.repo.db != nil
}

// startSession writes the row a new cookie will point at. An error means the
// caller must not issue the cookie (it would be refused on the next request).
// sameBrowser marks a re-sign-in on a browser that already had a session of
// this account: the row is not flagged as a new device.
// deviceID (the browser's _wick_device cookie) ties sessions of one browser
// together: a device seen before for this user is not "new", and its older
// live sessions are retired, so a sign-in whose cookie never reached the
// browser (a proxy error) does not linger as an extra device.
func (m *Middleware) startSession(r *http.Request, userID string, auth sessionAuth, exp time.Time, sameBrowser bool, deviceID string) (string, error) {
	if !m.sessionsTracked() {
		return "", nil
	}
	id, err := randomID()
	if err != nil {
		return "", err
	}
	now := time.Now().UTC()
	ip := clientIP(r)
	row := entity.UserSession{
		ID: id, UserID: userID, Method: sessionMethod(auth),
		UserAgent: truncate(userAgent(r), 512), IP: ip, LastIP: ip,
		CreatedAt: now, LastSeenAt: now, ExpiresAt: exp.UTC(),
		// An admin's view-as is listed for the record but never flagged as a
		// new sign-in of the person being viewed.
		Acknowledged: auth.ViewAs || sameBrowser,
		DeviceID:     deviceID,
	}
	if auth.PasskeyAt > 0 {
		t := time.Unix(auth.PasskeyAt, 0).UTC()
		row.PasskeyAt = &t
	}
	ctx := context.Background()
	if r != nil {
		ctx = r.Context()
	}
	db := m.svc.repo.db.WithContext(ctx)
	var older []string
	if deviceID != "" {
		var seen []entity.UserSession
		if err := db.Select("id", "revoked_at", "expires_at", "acknowledged").Where("user_id = ? AND device_id = ?", userID, deviceID).Find(&seen).Error; err == nil {
			for _, s := range seen {
				// Still "new" until the person has looked at it once.
				row.Acknowledged = row.Acknowledged || s.Acknowledged
				if s.RevokedAt == nil && s.ExpiresAt.After(now) {
					older = append(older, s.ID)
				}
			}
		}
	}
	if err := db.Create(&row).Error; err != nil {
		return "", err
	}
	if len(older) > 0 {
		if _, err := m.revokeSessions(ctx, userID, older, row.ID); err != nil {
			log.Debug().Err(err).Msg("login: could not retire the device's older sessions")
		}
	}
	// Bounded housekeeping for this user only.
	cutoff := now.Add(-sessionHistoryKeep)
	if err := db.Where("user_id = ? AND (expires_at < ? OR (revoked_at IS NOT NULL AND revoked_at < ?))", userID, cutoff, cutoff).
		Delete(&entity.UserSession{}).Error; err != nil {
		log.Debug().Err(err).Msg("login: could not prune old sessions")
	}
	m.sessions.put(row)
	m.forgetDeviceAlert(userID)
	return id, nil
}

func sessionMethod(a sessionAuth) string {
	switch {
	case a.ViewAs:
		return "view-as"
	case a.Method != "":
		return a.Method
	case a.PasskeyAt > 0:
		return "passkey"
	}
	return "password"
}

// liveSession returns the row behind a cookie when it may still authenticate.
// A database error falls back to the last cached copy; with none, the request
// is treated as signed out without wiping the cookie (a blip must not log
// everybody out).
func (m *Middleware) liveSession(ctx context.Context, sid, userID string) (entity.UserSession, error) {
	row, at, cached := m.sessions.get(sid)
	if !cached || time.Since(at) > sessionCacheTTL {
		var fresh entity.UserSession
		err := m.svc.repo.db.WithContext(ctx).Where("id = ?", sid).Take(&fresh).Error
		switch {
		case err == nil:
			row = fresh
			m.sessions.put(row)
		case isNotFound(err):
			m.sessions.forget(sid)
			return entity.UserSession{}, errSessionGone
		case cached:
			// keep serving the stale copy
		default:
			return entity.UserSession{}, err
		}
	}
	if row.UserID != userID || row.RevokedAt != nil || time.Now().After(row.ExpiresAt) {
		return entity.UserSession{}, errSessionGone
	}
	return row, nil
}

// touchSession records activity at most every sessionTouchEvery, off the
// request path.
func (m *Middleware) touchSession(row entity.UserSession, r *http.Request) {
	if time.Since(row.LastSeenAt) < sessionTouchEvery {
		return
	}
	now := time.Now().UTC()
	ip := clientIP(r)
	row.LastSeenAt, row.LastIP = now, ip
	m.sessions.put(row)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := m.svc.repo.db.WithContext(ctx).Model(&entity.UserSession{}).Where("id = ?", row.ID).
			Updates(map[string]any{"last_seen_at": now, "last_ip": ip}).Error; err != nil {
			log.Debug().Err(err).Msg("login: could not record session activity")
		}
	}()
}

func (m *Middleware) recordSessionPasskey(ctx context.Context, sid string, at time.Time) {
	if !m.sessionsTracked() || sid == "" {
		return
	}
	at = at.UTC()
	if err := m.svc.repo.db.WithContext(ctx).Model(&entity.UserSession{}).Where("id = ?", sid).Update("passkey_at", at).Error; err != nil {
		log.Debug().Err(err).Msg("login: could not record passkey proof on session")
	}
	m.sessions.forget(sid)
}

// revokeSessions signs out the given sessions of userID (all of them when ids
// is empty), except keep. Returns how many were signed out.
func (m *Middleware) revokeSessions(ctx context.Context, userID string, ids []string, keep string) (int64, error) {
	if !m.sessionsTracked() {
		return 0, nil
	}
	q := m.svc.repo.db.WithContext(ctx).Model(&entity.UserSession{}).
		Where("user_id = ? AND revoked_at IS NULL", userID)
	if len(ids) > 0 {
		q = q.Where("id IN ?", ids)
	}
	if keep != "" {
		q = q.Where("id <> ?", keep)
	}
	res := q.Update("revoked_at", time.Now().UTC())
	if res.Error != nil {
		return 0, res.Error
	}
	if len(ids) > 0 {
		m.sessions.forget(ids...)
	} else {
		m.sessions.forgetUser(userID)
	}
	m.forgetDeviceAlert(userID)
	return res.RowsAffected, nil
}

// RevokeAllSessions signs every browser of userID out (Admin › Users).
func (m *Middleware) RevokeAllSessions(ctx context.Context, userID string) (int64, error) {
	return m.revokeSessions(ctx, userID, nil, "")
}

// ResetPasskeys deletes every passkey of userID and signs their browsers out,
// so a lost passkey can be replaced (Admin › Users). Returns the passkeys
// removed.
func (m *Middleware) ResetPasskeys(ctx context.Context, userID string) (int64, error) {
	if !m.sessionsTracked() {
		return 0, errors.New("no database")
	}
	res := m.svc.repo.db.WithContext(ctx).Where("user_id = ?", userID).Delete(&entity.Passkey{})
	if res.Error != nil {
		return 0, res.Error
	}
	m.forgetPasskeyOwner(userID)
	if _, err := m.RevokeAllSessions(ctx, userID); err != nil {
		return res.RowsAffected, err
	}
	return res.RowsAffected, nil
}

// SessionCounts reports live sessions and passkeys per user, for Admin › Users.
func (m *Middleware) SessionCounts(ctx context.Context, userIDs []string) (sessions, passkeys map[string]int) {
	sessions, passkeys = map[string]int{}, map[string]int{}
	if !m.sessionsTracked() || len(userIDs) == 0 {
		return
	}
	type row struct {
		UserID string
		N      int
	}
	var rows []row
	db := m.svc.repo.db.WithContext(ctx)
	if err := db.Model(&entity.UserSession{}).Select("user_id, count(*) as n").
		Where("user_id IN ? AND revoked_at IS NULL AND expires_at > ?", userIDs, time.Now().UTC()).
		Group("user_id").Scan(&rows).Error; err == nil {
		for _, r := range rows {
			sessions[r.UserID] = r.N
		}
	}
	rows = nil
	if err := db.Model(&entity.Passkey{}).Select("user_id, count(*) as n").
		Where("user_id IN ?", userIDs).Group("user_id").Scan(&rows).Error; err == nil {
		for _, r := range rows {
			passkeys[r.UserID] = r.N
		}
	}
	return
}

func (m *Middleware) listSessions(ctx context.Context, userID string) ([]entity.UserSession, error) {
	var rows []entity.UserSession
	err := m.svc.repo.db.WithContext(ctx).
		Where("user_id = ? AND revoked_at IS NULL AND expires_at > ?", userID, time.Now().UTC()).
		Order("last_seen_at DESC").Find(&rows).Error
	return rows, err
}

// currentSessionID is the SID inside this request's cookie.
func (m *Middleware) currentSessionID(r *http.Request) string {
	c, err := r.Cookie(sessionCookieName())
	if err != nil {
		return ""
	}
	p, err := decryptSessionPayload(m.secrets.SessionSecret(), c.Value)
	if err != nil {
		return ""
	}
	return p.Auth.SID
}

func isNotFound(err error) bool { return errors.Is(err, gorm.ErrRecordNotFound) }

func clientIP(r *http.Request) string {
	if r == nil {
		return ""
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return truncate(r.RemoteAddr, 64)
}

func userAgent(r *http.Request) string {
	if r == nil {
		return ""
	}
	return r.UserAgent()
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// DeviceLabel turns a User-Agent into "Chrome · macOS". Coarse on purpose:
// it names the device for a person, it does not fingerprint it.
func DeviceLabel(ua string) string {
	if ua == "" {
		return "Unknown device"
	}
	browser := "Browser"
	switch {
	case strings.Contains(ua, "Edg/"):
		browser = "Edge"
	case strings.Contains(ua, "OPR/") || strings.Contains(ua, "Opera"):
		browser = "Opera"
	case strings.Contains(ua, "Firefox/") || strings.Contains(ua, "FxiOS/"):
		browser = "Firefox"
	case strings.Contains(ua, "CriOS/") || strings.Contains(ua, "Chrome/"):
		browser = "Chrome"
	case strings.Contains(ua, "Safari/"):
		browser = "Safari"
	case strings.Contains(ua, "curl/"):
		browser = "curl"
	}
	osName := ""
	switch {
	case strings.Contains(ua, "iPhone"):
		osName = "iPhone"
	case strings.Contains(ua, "iPad"):
		osName = "iPad"
	case strings.Contains(ua, "Android"):
		osName = "Android"
	case strings.Contains(ua, "Windows"):
		osName = "Windows"
	case strings.Contains(ua, "Mac OS X") || strings.Contains(ua, "Macintosh"):
		osName = "macOS"
	case strings.Contains(ua, "CrOS"):
		osName = "ChromeOS"
	case strings.Contains(ua, "Linux"):
		osName = "Linux"
	}
	if osName == "" {
		return browser
	}
	return browser + " · " + osName
}
