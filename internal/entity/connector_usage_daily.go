package entity

import "time"

// ConnectorUsageDaily is the durable per-day rollup of connector runs:
// one row per (day, connector, op, agent, person, source), bumped once
// when a run finishes. connector_runs keeps only a short window (the
// purge job), so "which agent ever used what" is answered from here. A
// new table rather than columns on connector_runs, which is never
// altered (stale cached plans behind the DB pooler).
//
// Day is the server-local date as YYYY-MM-DD: text sorts and compares
// the same on every driver, and a range read walks the primary key.
type ConnectorUsageDaily struct {
	Day          string `gorm:"type:text;primaryKey"`
	ConnectorID  string `gorm:"type:text;primaryKey"`
	OperationKey string `gorm:"type:text;primaryKey"`
	// AgentID is the Team agent whose scope the call ran under, "" for
	// any other caller.
	AgentID string `gorm:"type:text;primaryKey"`
	// UserID is the person who asked: for a lent run the requester, not
	// the lender the run row names.
	UserID  string             `gorm:"type:text;primaryKey"`
	Source  ConnectorRunSource `gorm:"type:text;primaryKey"`
	Calls   int                `gorm:"not null;default:0"`
	Errors  int                `gorm:"not null;default:0"`
	FirstAt time.Time          `gorm:"not null"`
	LastAt  time.Time          `gorm:"not null"`
}

// TableName pins the table name.
func (ConnectorUsageDaily) TableName() string { return "connector_usage_daily" }
