package logicalmerge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/yogasw/wick/pkg/replica"
	"sync"
)

// DetachedLedger persists a bounded revision history and staged projection in
// a separate SQLite database. It cannot be opened over a Wick application
// database and does not perform live connector or configuration writes.
type DetachedLedger struct {
	db        *sql.DB
	workspace string
	mu        sync.Mutex
}

var ErrLedgerScope = errors.New("detached logical merge ledger scope mismatch")

const ledgerSchema = `
CREATE TABLE IF NOT EXISTS main.wick_merge_scope (
 singleton INTEGER PRIMARY KEY CHECK(singleton=1), workspace TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS main.wick_merge_events (
 id TEXT PRIMARY KEY COLLATE BINARY, revision BLOB NOT NULL
);
CREATE TABLE IF NOT EXISTS main.wick_merge_heads (
 dataset TEXT NOT NULL, record_id TEXT NOT NULL, revision_id TEXT NOT NULL,
 conflict INTEGER NOT NULL CHECK(conflict IN(0,1)),
 deleted INTEGER NOT NULL CHECK(deleted IN(0,1)),
 projection BLOB,
 PRIMARY KEY(dataset,record_id,revision_id)
);`

// OpenDetachedLedger initializes only a fresh or exact previously initialized
// ledger. The caller owns the separate database handle and filesystem custody.
func OpenDetachedLedger(ctx context.Context, db *sql.DB, workspace string) (*DetachedLedger, error) {
	if db == nil || !validID(workspace) {
		return nil, ErrLedgerScope
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT type,name FROM main.sqlite_master WHERE substr(name,1,7)<>'sqlite_'`)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	for rows.Next() {
		var kind, name string
		if err = rows.Scan(&kind, &name); err != nil {
			rows.Close()
			return nil, err
		}
		switch name {
		case "wick_merge_scope", "wick_merge_events", "wick_merge_heads":
			if kind != "table" {
				rows.Close()
				return nil, ErrLedgerScope
			}
			seen[name] = true
		default:
			rows.Close()
			return nil, ErrLedgerScope
		}
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err = rows.Close(); err != nil {
		return nil, err
	}
	if len(seen) != 0 && len(seen) != 3 {
		return nil, ErrLedgerScope
	}
	if _, err = tx.ExecContext(ctx, ledgerSchema); err != nil {
		return nil, err
	}
	var stored string
	err = tx.QueryRowContext(ctx, `SELECT workspace FROM main.wick_merge_scope WHERE singleton=1`).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) && len(seen) == 0 {
		_, err = tx.ExecContext(ctx, `INSERT INTO main.wick_merge_scope(singleton,workspace) VALUES(1,?)`, workspace)
	} else if err == nil && stored != workspace {
		return nil, ErrLedgerScope
	}
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return &DetachedLedger{db: db, workspace: workspace}, nil
}

// MetadataResolver decrypts and authenticates the exact common encrypted blob
// and authorized recipient envelope. The returned projection must match a
// narrowly typed metadata record; credentials and arbitrary SQL are refused.
type ResolvedMetadata struct {
	Ciphertext []byte
	Metadata   Metadata
	Opaque     bool
}

type MetadataResolver func(context.Context, Event) (ResolvedMetadata, error)

// StagedHead is a detached proposal, not an accepted config or active connector.
type StagedHead struct {
	Key               Key
	RevisionID        string
	Conflict, Deleted bool
	Metadata          *Metadata
}

func readLedger(ctx context.Context, tx *sql.Tx, workspace string, verify Verify) (Result, error) {
	state, err := New(workspace)
	if err != nil {
		return Result{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,revision FROM main.wick_merge_events ORDER BY id LIMIT ?`, maxEvents+1)
	if err != nil {
		return Result{}, err
	}
	defer rows.Close()
	events := make([]Event, 0)
	for rows.Next() {
		var event Event
		var raw []byte
		if err = rows.Scan(&event.ID, &raw); err != nil {
			return Result{}, err
		}
		if len(raw) > 16*1024 || json.Unmarshal(raw, &event.Revision) != nil {
			return Result{}, ErrInvalid
		}
		canonical, err := json.Marshal(event.Revision)
		if err != nil || !bytes.Equal(canonical, raw) {
			return Result{}, ErrInvalid
		}
		events = append(events, event)
	}
	if err = rows.Err(); err != nil {
		return Result{}, err
	}
	return Merge(state, events, verify)
}

// Apply atomically authenticates both persisted history and incoming events,
// reconstructs the causal DAG, resolves each visible head's exact encrypted
// blob, and replaces only the detached stage. A replay cannot duplicate rows.
// A denied or missing blob aborts the entire transaction.
func (l *DetachedLedger) Apply(ctx context.Context, incoming []Event, verify Verify, resolve MetadataResolver) ([]StagedHead, error) {
	return l.apply(ctx, incoming, verify, resolve, nil)
}

// ApplyResolution performs local conflict resolution only against the exact
// expected head set and signed resolution event inside the same transaction.
func (l *DetachedLedger) ApplyResolution(ctx context.Context, event Event, expectedHeads []string, verify Verify, resolve MetadataResolver) ([]StagedHead, error) {
	return l.apply(ctx, []Event{event}, verify, resolve, &resolution{event, append([]string(nil), expectedHeads...)})
}

type resolution struct {
	event Event
	heads []string
}

func (l *DetachedLedger) apply(ctx context.Context, incoming []Event, verify Verify, resolve MetadataResolver, cas *resolution) ([]StagedHead, error) {
	if l == nil || l.db == nil || verify == nil || resolve == nil {
		return nil, ErrDenied
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// Obtain the SQLite writer lock before reading heads. Competing clients
	// either serialize or receive a retryable SQLite error; no stale CAS write.
	lock, err := tx.ExecContext(ctx, `UPDATE main.wick_merge_scope SET workspace=workspace WHERE singleton=1 AND workspace=?`, l.workspace)
	if err != nil {
		return nil, err
	}
	count, err := lock.RowsAffected()
	if err != nil || count != 1 {
		return nil, ErrLedgerScope
	}
	prior, err := readLedger(ctx, tx, l.workspace, verify)
	if err != nil {
		return nil, err
	}
	if cas != nil {
		r := cas.event.Revision
		want, err := Resolve(prior.State, r.Key, r.Actor, r.Epoch, cas.heads, r.Deleted, r.BlobSHA)
		if err != nil {
			return nil, err
		}
		if want.ID != cas.event.ID {
			return nil, ErrStale
		}
	}
	next, err := Merge(prior.State, incoming, verify)
	if err != nil {
		return nil, err
	}
	heads := make([]StagedHead, 0)
	for _, record := range next.Records {
		if !replica.LogicalMetadataKey(record.Key) {
			return nil, ErrDenied
		}
		for _, event := range record.Heads {
			head := StagedHead{Key: record.Key, RevisionID: event.ID, Conflict: record.Conflict, Deleted: event.Revision.Deleted}
			if !head.Deleted {
				resolved, err := resolve(ctx, copyEvent(event))
				if err != nil {
					return nil, err
				}
				if len(resolved.Ciphertext) < 16 || len(resolved.Ciphertext) > replica.LogicalCipherLimit(record.Key) {
					return nil, ErrDenied
				}
				digest := sha256.Sum256(resolved.Ciphertext)
				if hex.EncodeToString(digest[:]) != event.Revision.BlobSHA || (replica.OpaqueLogicalKey(record.Key) && (!resolved.Opaque || resolved.Metadata != (Metadata{}))) || (!replica.OpaqueLogicalKey(record.Key) && (resolved.Opaque || !replica.ValidMetadata(record.Key, resolved.Metadata))) {
					return nil, ErrDenied
				}
				if !resolved.Opaque {
					m := resolved.Metadata
					head.Metadata = &m
				}
			}
			heads = append(heads, head)
		}
	}
	// Persist only newly admitted events; replayed IDs already exist.
	known := make(map[string]bool)
	for _, event := range prior.State.Events() {
		known[event.ID] = true
	}
	for _, event := range next.State.Events() {
		if known[event.ID] {
			continue
		}
		raw, err := json.Marshal(event.Revision)
		if err != nil {
			return nil, err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO main.wick_merge_events(id,revision) VALUES(?,?)`, event.ID, raw); err != nil {
			return nil, err
		}
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM main.wick_merge_heads`); err != nil {
		return nil, err
	}
	for _, head := range heads {
		var raw []byte
		if head.Metadata != nil {
			raw, err = json.Marshal(head.Metadata)
			if err != nil {
				return nil, err
			}
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO main.wick_merge_heads(dataset,record_id,revision_id,conflict,deleted,projection) VALUES(?,?,?,?,?,?)`, head.Key.Dataset, head.Key.ID, head.RevisionID, head.Conflict, head.Deleted, raw); err != nil {
			return nil, err
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return heads, nil
}
