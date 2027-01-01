// Package pqstore prevents a second host or a lost key directory from
// silently starting a new encryption key lineage on an existing database.
package pqstore

import (
	"bytes"
	"errors"
	"fmt"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/yogasw/wick/internal/pqwrap"
)

type binding struct {
	ID    int `gorm:"primaryKey;autoIncrement:false"`
	Proof []byte
}

func (binding) TableName() string { return "wick_pq_binding" }

// Bind pins the first deployment key without storing it in the database.
// An insert conflict is normal when workers start at the same time.
func Bind(db *gorm.DB, p pqwrap.Protector) error {
	if !p.Enabled() {
		return errors.New("cannot bind an empty Wick PQ protector")
	}
	if !db.Migrator().HasTable(&binding{}) {
		if err := db.AutoMigrate(&binding{}); err != nil && !db.Migrator().HasTable(&binding{}) {
			return fmt.Errorf("create Wick PQ binding: %w", err)
		}
	}
	const domain = "database-key-check"
	check := []byte("wick-pq-binding-v1")
	var row binding
	result := db.Where("id = ?", 1).Limit(1).Find(&row)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		first := binding{ID: 1, Proof: p.Seal(domain, check)}
		if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&first).Error; err != nil {
			return err
		}
		if err := db.First(&row, 1).Error; err != nil {
			return err
		}
	}
	got, err := p.Open(domain, row.Proof, false)
	if err != nil || !bytes.Equal(got, check) {
		return errors.New("Wick PQ key mismatch: restore the original private.key and bundle for this database")
	}
	return nil
}
