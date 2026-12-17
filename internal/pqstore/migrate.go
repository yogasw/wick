package pqstore

import (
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

// Stats reports one Rewrite pass. Conflicts are rows another process
// changed between read and write; they are left alone for the next boot.
type Stats struct {
	Updated, Conflicts int
}

// Rewrite visits one column in primary-key order without loading adjacent
// blobs (in particular Secure Exchange payloads). Each page commits together.
// The callback must be idempotent so an interrupted boot can repeat the scan.
// A row changed concurrently (server and a freshly spawned process both
// migrating, or a live write) is skipped, never overwritten and never fatal.
func Rewrite(db *gorm.DB, col Column, upgrade func(value, user string) (string, error)) (Stats, error) {
	db = db.Session(&gorm.Session{Logger: logger.Discard})
	var stats Stats
	if !db.Migrator().HasTable(col.Table) {
		return stats, nil
	}
	var after *record
	for {
		rows, err := page(db, col, after)
		if err != nil || len(rows) == 0 {
			return stats, err
		}
		var changes []change
		for _, row := range rows {
			next, err := upgrade(row.Value, row.User)
			if err != nil {
				return stats, fmt.Errorf("upgrade %s.%s: %w", col.Table, col.Name, err)
			}
			if next != row.Value {
				changes = append(changes, change{row, next})
			}
		}
		if len(changes) > 0 {
			conflicts, err := apply(db, col, changes)
			if err != nil {
				return stats, err
			}
			stats.Updated += len(changes) - conflicts
			stats.Conflicts += conflicts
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

// apply writes a page in one transaction. The compare-and-swap on the old
// value means a row that changed since it was read is counted, not written.
func apply(db *gorm.DB, col Column, changes []change) (int, error) {
	conflicts := 0
	err := db.Transaction(func(tx *gorm.DB) error {
		conflicts = 0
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
				conflicts++
			}
		}
		return nil
	})
	return conflicts, err
}
