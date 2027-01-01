package enc

import (
	"gorm.io/gorm"

	"github.com/yogasw/wick/internal/pqstore"
)

// NewForDB checks the configured deployment key before any protected rows
// are loaded or written. All processes sharing a DB must share its PQ key.
func NewForDB(masterKeyHex string, db *gorm.DB) (*Service, error) {
	s, err := New(masterKeyHex)
	if err != nil || s.Disabled() {
		return s, err
	}
	if err := pqstore.Bind(db, s.pq); err != nil {
		return nil, err
	}
	return s, nil
}
