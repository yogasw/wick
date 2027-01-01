package entity

import "time"

// UserSession is one signed-in browser. The encrypted session cookie carries
// its ID, and every request checks the row is still live, so a person (or an
// admin) can see every device that is signed in and sign one out.
//
// It is separate from Session, which stays the sign-in audit behind the admin
// "last login" column: deleting that table must never log anybody out.
type UserSession struct {
	ID     string `gorm:"primaryKey;type:varchar(64)"`
	UserID string `gorm:"type:varchar(64);not null;index"`
	// Method is how the browser signed in: password, sso, cloudflare,
	// passkey, view-as.
	Method string `gorm:"type:varchar(32)"`
	// DeviceID comes from a long-lived browser cookie set before sign-in
	// (login page). A new sign-in from a known device replaces that
	// device's older sessions and is not flagged as a new device.
	DeviceID  string `gorm:"type:varchar(64);index"`
	UserAgent string `gorm:"type:varchar(512)"`
	IP        string `gorm:"type:varchar(64)"`
	LastIP    string `gorm:"type:varchar(64)"`
	CreatedAt time.Time
	// LastSeenAt is written at most every few minutes, not per request.
	LastSeenAt time.Time
	// PasskeyAt is the last passkey proof of this browser (zero = never).
	PasskeyAt *time.Time
	ExpiresAt time.Time  `gorm:"index"`
	RevokedAt *time.Time `gorm:"index"`
	// Acknowledged turns true once the owner has looked at their Devices
	// page from another browser; until then the sign-in counts as "new" on
	// the account menu.
	Acknowledged bool `gorm:"not null;default:false"`
}

// LoginApproval is a new browser asking an already signed-in one to vouch
// for it with a passkey (number matching). Short-lived and single use.
type LoginApproval struct {
	ID     string `gorm:"primaryKey;type:varchar(64)"`
	UserID string `gorm:"type:varchar(64);not null;index"`
	// SessionID is the waiting browser's UserSession.
	SessionID string `gorm:"type:varchar(64);not null;index"`
	// Code is the number the waiting browser shows; Choices are the numbers
	// offered to the approver, Code among them.
	Code      int
	Choices   string `gorm:"type:varchar(32)"`
	UserAgent string `gorm:"type:varchar(512)"`
	IP        string `gorm:"type:varchar(64)"`
	// Status: pending, approved, denied, used.
	Status           string `gorm:"type:varchar(16);not null;index"`
	DecidedBySession string `gorm:"type:varchar(64)"`
	CreatedAt        time.Time
	DecidedAt        *time.Time
	ExpiresAt        time.Time `gorm:"index"`
}
