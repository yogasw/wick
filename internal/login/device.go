package login

import (
	"encoding/hex"
	"net/http"
	"time"
)

// deviceCookie names this browser for the Devices page. It is not a
// credential: it only groups the sessions one browser created, so signing
// in again (or a sign-in whose session cookie was lost on the way) replaces
// that browser's session instead of listing it as a new device.
const deviceCookie = "_wick_device"

const deviceCookieTTL = 400 * 24 * time.Hour

func validDeviceID(v string) bool {
	if len(v) != 32 {
		return false
	}
	_, err := hex.DecodeString(v)
	return err == nil
}

// ensureDeviceID returns this browser's device id, issuing one when it has
// none. Issued as early as the login page, so it is already set when the
// sign-in response is lost.
func (m *Middleware) ensureDeviceID(w http.ResponseWriter, r *http.Request, secure bool) string {
	if r != nil {
		if c, err := r.Cookie(deviceCookie); err == nil && validDeviceID(c.Value) {
			return c.Value
		}
	}
	if w == nil {
		return ""
	}
	id, err := randomID()
	if err != nil {
		return ""
	}
	http.SetCookie(w, &http.Cookie{
		Name: deviceCookie, Value: id, Path: "/", MaxAge: int(deviceCookieTTL.Seconds()),
		HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode,
	})
	if r != nil {
		// Later reads in this request see the same id.
		r.AddCookie(&http.Cookie{Name: deviceCookie, Value: id})
	}
	return id
}
