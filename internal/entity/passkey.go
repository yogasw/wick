package entity

import "time"

// Passkey stores only the WebAuthn public credential and authenticator state.
// The private key remains in the user's authenticator.
type Passkey struct {
	ID         string `gorm:"primaryKey;type:varchar(2048)"`
	UserID     string `gorm:"index;not null"`
	Name       string `gorm:"type:varchar(64)"`
	Credential string `gorm:"type:text;not null"`
	CreatedAt  time.Time
}

// PasskeyCeremony is a short-lived, single-use server-side WebAuthn challenge.
type PasskeyCeremony struct {
	ID             string `gorm:"primaryKey;type:varchar(64)"`
	Kind           string
	UserID         string
	SessionBinding string
	Data           string    `gorm:"type:text;not null"`
	ExpiresAt      time.Time `gorm:"index"`
}
