package entity

import "time"

// SkinState is the state an app skin keeps for one person: its windows,
// layout and so on. One row per (user, skin key), so it follows the account
// to every browser and device. Data is an opaque JSON object the skin owns;
// Rev counts the writes and drives compare-and-set so two devices cannot
// silently overwrite each other.
//
// It is its own table rather than a field of UserMetadata because that bag
// is loaded with the user on every request, and skin state can be large.
type SkinState struct {
	UserID    string `gorm:"primaryKey;type:varchar(36)"`
	SkinKey   string `gorm:"primaryKey;type:varchar(40)"`
	Rev       int64
	Data      string `gorm:"type:text"`
	UpdatedAt time.Time
}
