package entity

import "time"

// Exchange holds a temporary encrypted transfer. Neither the filename nor
// a redeemable link is stored in cleartext.
type Exchange struct {
	ID        string `gorm:"primaryKey;size:64"`
	Owner     string `gorm:"index;not null"`
	Direction string
	Expires   time.Time `gorm:"index;not null"`
	Once      bool
	Ready     bool
	Size      int64
	Envelope  string `gorm:"type:text;not null"`
	Payload   []byte
}
