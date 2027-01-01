package nodeclient

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/commandintent"
)

// OwnerTransactionalDispatch is opt-in and accepts only transaction-local
// SQLite effects. It is not exposed by the runner or tied to KMS.
type OwnerTransactionalDispatch struct {
	guard  *TransactionalDispatch
	intent dispatchIntent
}

type dispatchIntent struct {
	owner   commandintent.Owner
	key     ed25519.PublicKey
	pin     [32]byte
	receipt commandintent.SignedReceipt
}

func commandAction(cmd Command) commandintent.Action {
	a := commandintent.Action{Workspace: cmd.Workspace, Node: cmd.NodeID, ID: cmd.ID,
		Kind: cmd.Kind, Connector: cmd.ConnectorID, Order: cmd.Order, IssuedAt: cmd.IssuedAt, ExpiresAt: cmd.ExpiresAt}
	if cmd.Revision != nil {
		a.Revision = *cmd.Revision
	}
	return a
}

func (a *dispatchIntent) verify(now time.Time, cmd Command) error {
	return commandintent.VerifySignedReceipt(a.key, now, a.owner, commandAction(cmd), a.receipt)
}

// OpenOwnerTransactionalDispatch pins the independent approval public key and
// owner separately from the mailbox key. Use a dedicated, persistent SQLite
// DB; a pre-existing legacy command history cannot be migrated implicitly.
func OpenOwnerTransactionalDispatch(ctx context.Context, db *sql.DB, mailbox *ecdsa.PublicKey,
	approval ed25519.PublicKey, owner commandintent.Owner, workspace, node string) (*OwnerTransactionalDispatch, error) {
	if len(approval) != ed25519.PublicKeySize || owner.Account == "" || owner.Subject == "" {
		return nil, errCommand
	}
	approval = bytes.Clone(approval)
	guard, err := OpenTransactionalDispatch(ctx, db, mailbox, workspace, node)
	if err != nil {
		return nil, err
	}
	wire, err := json.Marshal([]any{"wick-control-plane:owner-dispatch-pin:v1", workspace, node, owner.Account, owner.Subject, []byte(approval)})
	if err != nil {
		return nil, errCommand
	}
	d := &OwnerTransactionalDispatch{guard: guard, intent: dispatchIntent{owner: owner, key: approval, pin: sha256.Sum256(wire)}}
	conn, err := guard.store.durableConn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO main.wick_cp_owner_dispatch_pin
		SELECT ?,?,?,0 WHERE NOT EXISTS (SELECT 1 FROM main.wick_cp_command_receipt WHERE workspace=? AND node=?)`,
		workspace, node, d.intent.pin[:], workspace, node); err != nil {
		return nil, err
	}
	var actual []byte
	if err = tx.QueryRowContext(ctx, `SELECT pin FROM main.wick_cp_owner_dispatch_pin WHERE workspace=? AND node=?`, workspace, node).Scan(&actual); err != nil || !bytes.Equal(actual, d.intent.pin[:]) {
		return nil, errCommand
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return d, nil
}

// Commit verifies and consumes the exact signed receipt together with the
// command effect and outcome. authorize must check current local eligibility;
// no callback may make external changes, close/commit tx, or mutate guard state.
func (d *OwnerTransactionalDispatch) Commit(ctx context.Context, cmd Command, receipt commandintent.SignedReceipt,
	authorize, effect func(context.Context, *sql.Tx, Command) error) (DispatchResult, error) {
	if d == nil || d.guard == nil {
		return DispatchResult{}, errCommand
	}
	a := d.intent
	receipt.Signature = bytes.Clone(receipt.Signature)
	a.receipt = receipt
	return d.guard.commit(ctx, cmd, &a, authorize, effect)
}
