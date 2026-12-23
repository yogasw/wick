package nodeclient

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"
)

// SyncJournal is a durable idempotency fence for owner delta requests. Keep
// the DB private, persistent and excluded from backup/restore like the node
// sequence store. Run only one supervisor per enrolled node.
type SyncJournal struct {
	store             *SQLiteSequences
	workspace, nodeID string
	mu                sync.Mutex
}

func NewSyncJournal(ctx context.Context, db *sql.DB, workspace, nodeID string) (*SyncJournal, error) {
	if !idPattern.MatchString(workspace) || !idPattern.MatchString(nodeID) {
		return nil, errors.New("invalid sync journal scope")
	}
	st := &SQLiteSequences{db: db}
	conn, err := st.durableConn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	_, err = conn.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS main.wick_cp_sync_jobs(
		workspace TEXT NOT NULL, node_id TEXT NOT NULL, id TEXT NOT NULL,
		expires_at INTEGER NOT NULL, result TEXT NOT NULL CHECK(result IN ('running','published','up_to_date','failed')),
		PRIMARY KEY(workspace,node_id,id)
	) WITHOUT ROWID`)
	if err != nil {
		return nil, errors.New("cannot initialize sync journal")
	}
	return &SyncJournal{store: st, workspace: workspace, nodeID: nodeID}, nil
}

// Handle claims an exact request durably before allowing work to start. The
// callback must only run the already-authorized incremental queue (no full
// fallback), enforce revocation/deadline, and return published only after its
// cursor advances with a verified remote receipt, up_to_date only if empty.
// On uncertain process death the journal reports failed for that request,
// never reruns it as another click; ordinary scheduled sync may retry its
// own exact pending ciphertext. A completed receipt is replayed unchanged.
func (j *SyncJournal) Handle(ctx context.Context, req SyncRequest, run func(context.Context) (SyncResult, error)) (SyncReceipt, error) {
	if j == nil || run == nil || req.Kind != "delta" || !idPattern.MatchString(req.ID) {
		return SyncReceipt{}, errors.New("invalid sync job")
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	now := time.Now().UnixMilli()
	if req.ExpiresAt <= now || req.ExpiresAt-now > int64((10*time.Minute)/time.Millisecond) {
		return SyncReceipt{}, errors.New("expired or invalid sync job")
	}
	prior, claimed, err := j.claim(ctx, req, now)
	if err != nil || !claimed {
		return prior, err
	}
	runctx, cancel := context.WithDeadline(ctx, time.UnixMilli(req.ExpiresAt))
	defer cancel()
	result := SyncFailed
	if runctx.Err() == nil {
		r, runerr := run(runctx)
		if runerr == nil && runctx.Err() == nil && (r == SyncPublished || r == SyncUpToDate) {
			result = r
		}
	}
	// Persist the result even if the operation timed out; bounded independent
	// local commit only, no network or further change after cancellation.
	persist, cancelPersist := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancelPersist()
	conn, err := j.store.durableConn(persist)
	if err != nil {
		return SyncReceipt{}, err
	}
	defer conn.Close()
	updated, err := conn.ExecContext(persist, `UPDATE main.wick_cp_sync_jobs SET result=? WHERE workspace=? AND node_id=? AND id=? AND result='running'`, result, j.workspace, j.nodeID, req.ID)
	if err != nil {
		return SyncReceipt{}, errors.New("cannot persist sync result")
	}
	n, err := updated.RowsAffected()
	if err != nil || n != 1 {
		return SyncReceipt{}, errors.New("sync result fence changed")
	}
	return SyncReceipt{ID: req.ID, Result: result}, nil
}

// claim owns the claim connection and transaction. Returning releases both
// before work starts, which is necessary when the SQLite pool is limited to
// one connection. The committed running fence survives process death.
func (j *SyncJournal) claim(ctx context.Context, req SyncRequest, now int64) (SyncReceipt, bool, error) {
	conn, err := j.store.durableConn(ctx)
	if err != nil {
		return SyncReceipt{}, false, err
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return SyncReceipt{}, false, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `DELETE FROM main.wick_cp_sync_jobs WHERE workspace=? AND node_id=? AND expires_at<=?`, j.workspace, j.nodeID, now); err != nil {
		return SyncReceipt{}, false, errors.New("cannot prune expired sync jobs")
	}
	var expires int64
	var result SyncResult
	err = tx.QueryRowContext(ctx, `SELECT expires_at,result FROM main.wick_cp_sync_jobs WHERE workspace=? AND node_id=? AND id=?`, j.workspace, j.nodeID, req.ID).Scan(&expires, &result)
	switch {
	case err == nil:
		if expires != req.ExpiresAt {
			return SyncReceipt{}, false, errors.New("conflicting sync request")
		}
		if result == "running" {
			result = SyncFailed
			if _, err = tx.ExecContext(ctx, `UPDATE main.wick_cp_sync_jobs SET result='failed' WHERE workspace=? AND node_id=? AND id=? AND result='running'`, j.workspace, j.nodeID, req.ID); err != nil {
				return SyncReceipt{}, false, errors.New("cannot fence uncertain sync job")
			}
		}
		if !validSyncReceipt(&SyncReceipt{ID: req.ID, Result: result}) {
			return SyncReceipt{}, false, errors.New("invalid persisted result")
		}
		if err = tx.Commit(); err != nil {
			return SyncReceipt{}, false, err
		}
		return SyncReceipt{ID: req.ID, Result: result}, false, nil
	case !errors.Is(err, sql.ErrNoRows):
		return SyncReceipt{}, false, errors.New("cannot inspect sync job")
	}
	var count int
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM main.wick_cp_sync_jobs WHERE workspace=? AND node_id=?`, j.workspace, j.nodeID).Scan(&count); err != nil || count >= 64 {
		return SyncReceipt{}, false, errors.New("sync job journal limit")
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO main.wick_cp_sync_jobs VALUES(?,?,?,?,'running')`, j.workspace, j.nodeID, req.ID, req.ExpiresAt); err != nil {
		return SyncReceipt{}, false, errors.New("cannot claim sync job")
	}
	if err = tx.Commit(); err != nil {
		return SyncReceipt{}, false, err
	}
	return SyncReceipt{}, true, nil
}

// ExistingSyncJournal checks an already provisioned durable journal without
// creating one. Administrative preflight must not mutate missing state.
func ExistingSyncJournal(ctx context.Context, db *sql.DB, workspace, nodeID string) (*SyncJournal, error) {
	if !idPattern.MatchString(workspace) || !idPattern.MatchString(nodeID) || db == nil {
		return nil, errors.New("invalid sync journal scope")
	}
	st := &SQLiteSequences{db: db}
	conn, err := st.durableConn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	var n int
	if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM main.sqlite_schema WHERE name='wick_cp_sync_jobs' AND type='table'").Scan(&n); err != nil || n != 1 {
		return nil, errors.New("persistent sync journal unavailable")
	}
	return &SyncJournal{store: st, workspace: workspace, nodeID: nodeID}, nil
}
