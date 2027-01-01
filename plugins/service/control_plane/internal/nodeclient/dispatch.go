package nodeclient

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"math/big"
	"time"
)

// TransactionalDispatch is an opt-in guard for purely local SQLite effects.
// It is not wired to the node runner. Do not pass callbacks that call a
// connector, shell, or network service: the SQLite commit cannot fence them.
// Use a persistent DB outside backup/sync and authenticate policy separately.
type TransactionalDispatch struct {
	store           SQLiteSequences
	key             *ecdsa.PublicKey
	workspace, node string
	now             func() time.Time
}

type DispatchResult struct {
	Outcome  string // "applied" or "rejected"; suitable for a future ACK.
	Repeated bool
}

func OpenTransactionalDispatch(ctx context.Context, db *sql.DB, pinned *ecdsa.PublicKey, workspace, node string) (*TransactionalDispatch, error) {
	if _, err := publicJWK(pinned); err != nil || !idPattern.MatchString(workspace) || !idPattern.MatchString(node) {
		return nil, errCommand
	}
	d := &TransactionalDispatch{store: SQLiteSequences{db: db}, key: &ecdsa.PublicKey{
		Curve: elliptic.P256(), X: new(big.Int).Set(pinned.X), Y: new(big.Int).Set(pinned.Y),
	}, workspace: workspace, node: node, now: time.Now}
	conn, err := d.store.durableConn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	for _, ddl := range []string{
		`CREATE TABLE IF NOT EXISTS main.wick_cp_command_order (
			workspace TEXT NOT NULL, node TEXT NOT NULL, connector TEXT NOT NULL,
			applied_order INTEGER NOT NULL CHECK(applied_order BETWEEN 0 AND 9007199254740991),
			PRIMARY KEY(workspace,node,connector)) STRICT, WITHOUT ROWID`,
		`CREATE TABLE IF NOT EXISTS main.wick_cp_command_receipt (
			workspace TEXT NOT NULL, node TEXT NOT NULL, command TEXT NOT NULL,
			digest BLOB NOT NULL CHECK(length(digest)=32),
			outcome TEXT NOT NULL CHECK(outcome IN ('applied','rejected')),
			PRIMARY KEY(workspace,node,command)) STRICT, WITHOUT ROWID`,
		`CREATE TABLE IF NOT EXISTS main.wick_cp_owner_dispatch_pin (
			workspace TEXT NOT NULL, node TEXT NOT NULL,
			pin BLOB NOT NULL CHECK(length(pin)=32),
			last_time INTEGER NOT NULL CHECK(last_time>=0),
			PRIMARY KEY(workspace,node)) STRICT, WITHOUT ROWID`,
		`CREATE TABLE IF NOT EXISTS main.wick_cp_spent_owner_receipts (
			workspace TEXT NOT NULL, node TEXT NOT NULL, receipt TEXT NOT NULL,
			digest BLOB NOT NULL CHECK(length(digest)=32),
			PRIMARY KEY(workspace,node,receipt)) STRICT, WITHOUT ROWID`,
	} {
		if _, err = tx.ExecContext(ctx, ddl); err != nil {
			return nil, err
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return d, nil
}

// Commit revalidates the signed proposal and local authorization, and checks
// the per-connector applied high-water mark after obtaining the SQLite write
// lock. Authorize reads the authoritative local policy using tx; effect may
// write only through tx. Neither may commit, do network I/O or cause other
// external effects. A validated mailbox signature or fresh Access session is
// not independently verified per-command owner intent. Production must not
// wire this guard or pass a permissive authorize callback until the separate
// action-bound authorization in worker/private-command-signer.md exists.
// Returns no outcome on a failed/ambiguous commit; an
// exact retry can discover the committed receipt without redoing the effect.
func (d *TransactionalDispatch) Commit(ctx context.Context, cmd Command,
	authorize, effect func(context.Context, *sql.Tx, Command) error) (DispatchResult, error) {
	return d.commit(ctx, cmd, nil, authorize, effect)
}

func (d *TransactionalDispatch) commit(ctx context.Context, cmd Command, approval *dispatchIntent,
	authorize, effect func(context.Context, *sql.Tx, Command) error) (DispatchResult, error) {
	if d == nil || authorize == nil || effect == nil {
		return DispatchResult{}, errCommand
	}
	// Snapshot caller-owned revision; the verification, receipt and callback
	// must agree even if the original object is subsequently reused.
	cmd = copyDispatchCommand(cmd)
	valid := func() bool {
		now := d.now()
		return verifyCommand(d.key, cmd, d.workspace, d.node, now.UnixMilli()) &&
			(approval == nil || approval.verify(now, cmd) == nil)
	}
	if !valid() {
		return DispatchResult{}, errCommand
	}
	wire, err := json.Marshal([]any{cmd.Workspace, cmd.NodeID, cmd.ID, cmd.Kind, cmd.ConnectorID, cmd.Revision, cmd.IssuedAt, cmd.ExpiresAt, cmd.Order})
	if err != nil {
		return DispatchResult{}, errCommand
	}
	digest := sha256.Sum256(wire)
	conn, err := d.store.durableConn(ctx)
	if err != nil {
		return DispatchResult{}, err
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return DispatchResult{}, err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO main.wick_cp_command_order VALUES(?,?,?,0)`, d.workspace, d.node, cmd.ConnectorID)
	if err != nil {
		return DispatchResult{}, err
	}
	if !valid() {
		return DispatchResult{}, errCommand
	}
	var pinned []byte
	var lastTime int64
	pinErr := tx.QueryRowContext(ctx, `SELECT pin,last_time FROM main.wick_cp_owner_dispatch_pin WHERE workspace=? AND node=?`,
		d.workspace, d.node).Scan(&pinned, &lastTime)
	if pinErr != nil && !errors.Is(pinErr, sql.ErrNoRows) {
		return DispatchResult{}, pinErr
	}
	if approval == nil && pinErr == nil || approval != nil && (pinErr != nil || string(pinned) != string(approval.pin[:]) || d.now().UnixMilli() < lastTime) {
		return DispatchResult{}, errCommand
	}
	var existing []byte
	var result DispatchResult
	err = tx.QueryRowContext(ctx, `SELECT digest,outcome FROM main.wick_cp_command_receipt WHERE workspace=? AND node=? AND command=?`, d.workspace, d.node, cmd.ID).
		Scan(&existing, &result.Outcome)
	if err == nil {
		if len(existing) != len(digest) || string(existing) != string(digest[:]) {
			return DispatchResult{}, errCommand
		}
		if approval != nil {
			var spent []byte
			if err := tx.QueryRowContext(ctx, `SELECT digest FROM main.wick_cp_spent_owner_receipts
				WHERE workspace=? AND node=? AND receipt=?`, d.workspace, d.node, approval.receipt.ID).Scan(&spent); err != nil || string(spent) != string(digest[:]) {
				return DispatchResult{}, errCommand
			}
		}
		// No new effect or write on an exact replay.
		result.Repeated = true
		return result, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return DispatchResult{}, err
	}
	if approval != nil {
		if _, err := tx.ExecContext(ctx, `INSERT INTO main.wick_cp_spent_owner_receipts VALUES(?,?,?,?)`,
			d.workspace, d.node, approval.receipt.ID, digest[:]); err != nil {
			return DispatchResult{}, errCommand
		}
	}
	var high int64
	if err = tx.QueryRowContext(ctx, `SELECT applied_order FROM main.wick_cp_command_order WHERE workspace=? AND node=? AND connector=?`, d.workspace, d.node, cmd.ConnectorID).Scan(&high); err != nil {
		return DispatchResult{}, err
	}
	result.Outcome = "rejected"
	if cmd.Order > high {
		if err = authorize(ctx, tx, copyDispatchCommand(cmd)); err != nil {
			return DispatchResult{}, err
		}
		if !valid() {
			return DispatchResult{}, errCommand
		}
		if err = effect(ctx, tx, copyDispatchCommand(cmd)); err != nil {
			return DispatchResult{}, err
		}
		result.Outcome = "applied"
		if _, err = tx.ExecContext(ctx, `UPDATE main.wick_cp_command_order SET applied_order=? WHERE workspace=? AND node=? AND connector=?`, cmd.Order, d.workspace, d.node, cmd.ConnectorID); err != nil {
			return DispatchResult{}, err
		}
	}
	if !valid() {
		return DispatchResult{}, errCommand
	}
	if approval != nil {
		at := d.now().UnixMilli()
		if at < lastTime || at >= cmd.ExpiresAt {
			return DispatchResult{}, errCommand
		}
		if _, err := tx.ExecContext(ctx, `UPDATE main.wick_cp_owner_dispatch_pin SET last_time=? WHERE workspace=? AND node=?`,
			at, d.workspace, d.node); err != nil {
			return DispatchResult{}, err
		}
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO main.wick_cp_command_receipt VALUES(?,?,?,?,?)`, d.workspace, d.node, cmd.ID, digest[:], result.Outcome); err != nil {
		return DispatchResult{}, err
	}
	if err = tx.Commit(); err != nil {
		return DispatchResult{}, err
	}
	return result, nil
}

func copyDispatchCommand(cmd Command) Command {
	if cmd.Revision != nil {
		revision := *cmd.Revision
		cmd.Revision = &revision
	}
	return cmd
}
