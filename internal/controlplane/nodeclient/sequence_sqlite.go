package nodeclient

import (
	"context"
	"database/sql"
	"errors"
)

// SQLiteSequences stores request counters, not node keys or bearer tokens.
// Use a dedicated, persistent SQLite database excluded from snapshot, restore
// and sync. If it is lost or rolled back, revoke and re-enroll the device;
// never restore an old counter for an existing enrollment.
type SQLiteSequences struct{ db *sql.DB }

var _ SequenceAllocator = (*SQLiteSequences)(nil)

// NewSQLiteSequences initializes the local counter store. The caller owns db.
// SQLite must be configured for persistent journaling and FULL synchronous
// writes (or EXTRA). SQLite settings are checked on each write connection,
// but the caller must independently provision and verify durable storage;
// a file path and FULL writes alone do not exclude tmpfs or rollback.
func NewSQLiteSequences(ctx context.Context, db *sql.DB) (*SQLiteSequences, error) {
	if db == nil {
		return nil, errors.New("node sequence database is required")
	}
	s := &SQLiteSequences{db: db}
	conn, err := s.durableConn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS main.wick_cp_node_sequence (
		workspace TEXT NOT NULL, node_id TEXT NOT NULL,
		sequence INTEGER NOT NULL CHECK(typeof(sequence) = 'integer' AND sequence BETWEEN 0 AND 9007199254740991),
		PRIMARY KEY (workspace, node_id)
	) WITHOUT ROWID`); err != nil {
		return nil, errors.New("cannot initialize node sequence store")
	}
	return s, nil
}

func (s *SQLiteSequences) durableConn(ctx context.Context) (*sql.Conn, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("node sequence database is unavailable")
	}
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return nil, errors.New("node sequence database is unavailable")
	}
	var sync int
	var journal string
	var schema, file string
	var databaseIndex int
	if conn.QueryRowContext(ctx, "PRAGMA main.synchronous").Scan(&sync) != nil || sync < 2 ||
		conn.QueryRowContext(ctx, "PRAGMA main.journal_mode").Scan(&journal) != nil ||
		(journal != "wal" && journal != "delete" && journal != "truncate" && journal != "persist") ||
		conn.QueryRowContext(ctx, "SELECT seq, name, file FROM pragma_database_list WHERE name = 'main'").Scan(&databaseIndex, &schema, &file) != nil || file == "" {
		conn.Close()
		return nil, errors.New("node sequence database is not durably configured")
	}
	return conn, nil
}

// Initialize registers a newly issued node identity. It never reinitializes
// or overwrites an existing counter. Call only for a verified new enrollment.
func (s *SQLiteSequences) Initialize(ctx context.Context, workspace, nodeID string) error {
	if !idPattern.MatchString(workspace) || !idPattern.MatchString(nodeID) {
		return errors.New("invalid node sequence scope")
	}
	conn, err := s.durableConn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `INSERT INTO main.wick_cp_node_sequence(workspace,node_id,sequence) VALUES(?,?,0)`, workspace, nodeID); err != nil {
		return errors.New("cannot initialize node sequence")
	}
	return nil
}

// Next atomically commits before returning any number. Failed or ambiguous
// attempts can create gaps; the receiver permits gaps but never reuse.
func (s *SQLiteSequences) Next(ctx context.Context, workspace, nodeID string) (uint64, error) {
	if !idPattern.MatchString(workspace) || !idPattern.MatchString(nodeID) {
		return 0, errors.New("invalid node sequence scope")
	}
	conn, err := s.durableConn(ctx)
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return 0, errors.New("cannot begin node sequence allocation")
	}
	defer tx.Rollback()
	var next uint64
	err = tx.QueryRowContext(ctx, `UPDATE main.wick_cp_node_sequence SET sequence=sequence+1
		WHERE workspace=? AND node_id=? AND sequence<? RETURNING sequence`, workspace, nodeID, maxSequence).Scan(&next)
	if err != nil || next == 0 || next > maxSequence {
		return 0, errors.New("no durable node sequence allocated")
	}
	if err := tx.Commit(); err != nil {
		return 0, errors.New("cannot commit node sequence allocation")
	}
	return next, nil
}
