package pqstore

import (
	"errors"
	"fmt"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Column describes a Wick-owned ciphertext column. Identifiers are static
// schema names from the caller, never derived from stored or external input.
type Column struct {
	Table, Name string
	User        string
}

// Rewrite visits one column in primary-key order without loading adjacent
// blobs (in particular Secure Exchange payloads). Each page commits together.
// The callback must be idempotent so an interrupted boot can repeat the scan.
func Rewrite(db *gorm.DB, col Column, upgrade func(value, user string) (string, error)) (int, error) {
	db = db.Session(&gorm.Session{Logger: logger.Discard})
	if !db.Migrator().HasTable(col.Table) {
		return 0, nil
	}
	count := 0
	var after *record
	for {
		rows, err := page(db, col, after)
		if err != nil || len(rows) == 0 {
			return count, err
		}
		var changes []change
		for _, row := range rows {
			next, err := upgrade(row.Value, row.User)
			if err != nil {
				return count, fmt.Errorf("upgrade %s.%s: %w", col.Table, col.Name, err)
			}
			if next != row.Value {
				changes = append(changes, change{row, next})
			}
		}
		if len(changes) > 0 {
			if err := apply(db, col, changes); err != nil {
				return count, err
			}
			count += len(changes)
		}
		after = &rows[len(rows)-1]
	}
}

type record struct {
	ID, Owner, Value string
	User             string `gorm:"column:actor"`
}

type change struct {
	record
	next string
}

func page(db *gorm.DB, col Column, after *record) ([]record, error) {
	selects := "id, " + quote(db, col.Name) + " AS value"
	q := db.Table(col.Table).Order("id")
	if col.Table == "configs" {
		selects = "owner, key AS id, value"
		q = db.Table(col.Table).Order("owner, key")
		if after != nil {
			q = q.Where("(owner, key) > (?, ?)", after.Owner, after.ID)
		}
	} else if after != nil {
		q = q.Where("id > ?", after.ID)
	}
	if col.User != "" {
		selects += ", " + quote(db, col.User) + " AS actor"
	}
	column := quote(db, col.Name)
	if col.Table == "exchanges" {
		q = q.Where(column+" <> ?", "")
	} else {
		q = q.Where("("+column+" LIKE ? OR "+column+" LIKE ?)", "%wick_cenc_%", "%wick_enc_%")
	}
	var rows []record
	err := q.Select(selects).Limit(32).Find(&rows).Error
	return rows, err
}

func quote(db *gorm.DB, name string) string {
	return (&gorm.Statement{DB: db}).Quote(name)
}

func apply(db *gorm.DB, col Column, changes []change) error {
	return db.Transaction(func(tx *gorm.DB) error {
		for _, c := range changes {
			q := tx.Table(col.Table)
			if col.Table == "configs" {
				q = q.Where("owner = ? AND key = ?", c.Owner, c.ID)
			} else {
				q = q.Where("id = ?", c.ID)
			}
			res := q.Where(quote(tx, col.Name)+" = ?", c.Value).UpdateColumn(col.Name, c.next)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected != 1 {
				return errors.New("PQ migration detected a concurrent update, retry startup")
			}
		}
		return nil
	})
}
