package entity

import (
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

type UserRole string

const (
	RoleAdmin UserRole = "admin"
	RoleUser  UserRole = "user"
)

type User struct {
	ID                 string `gorm:"type:varchar(36);primaryKey"`
	Email              string `gorm:"uniqueIndex;not null"`
	Name               string `gorm:"not null"`
	Avatar             string
	Role               UserRole `gorm:"type:varchar(50);default:'user'"`
	IsOwner            bool     `gorm:"column:is_owner;not null;default:false"`
	Approved           bool     `gorm:"default:false"`
	PasswordHash       string   `gorm:"type:varchar(255)"`
	CredentialIdleDays *int
	Metadata           UserMetadata `gorm:"type:jsonb"`
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

func (u *User) BeforeCreate(tx *gorm.DB) error {
	if u.ID == "" {
		u.ID = uuid.NewString()
	}
	return nil
}

func (u *User) IsAdmin() bool {
	return u.Role == RoleAdmin || u.IsOwner
}

func (u *User) CanSeeAllSessions() bool {
	return u.IsOwner
}

// DefaultCredentialIdleDays applies to new and existing profiles without a setting.
const DefaultCredentialIdleDays = 7

// MaxCredentialIdleDays bounds the value accepted on the profile form.
const MaxCredentialIdleDays = 365

// EffectiveCredentialIdleDays returns the saved setting, with zero disabling automatic pause.
func (u *User) EffectiveCredentialIdleDays() int {
	if u.CredentialIdleDays == nil {
		return DefaultCredentialIdleDays
	}
	return *u.CredentialIdleDays
}
