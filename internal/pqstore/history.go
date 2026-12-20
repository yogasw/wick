package pqstore

import (
	"bytes"
	"errors"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/yogasw/wick/internal/pqwrap"
)

// Once records the expensive history scan only after every page commits.
// Binding ID 1 is the key check. ID 2 is reserved for history migration v1.
func Once(db *gorm.DB, p pqwrap.Protector, migrate func() error) error {
	const domain = "connector-history-migration-v1"
	check := []byte("complete")
	var row binding
	res := db.Where("id = ?", 2).Limit(1).Find(&row)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 0 {
		got, err := p.Open(domain, row.Proof, false)
		if err != nil || !bytes.Equal(check, got) {
			return errors.New("invalid PQ history migration marker")
		}
		return nil
	}
	if err := migrate(); err != nil {
		return err
	}
	row = binding{ID: 2, Proof: p.Seal(domain, check)}
	return db.Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error
}
