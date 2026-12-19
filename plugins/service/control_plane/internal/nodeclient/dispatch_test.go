package nodeclient

import (
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func fixtureDispatchCommand(t *testing.T, k *ecdsa.PrivateKey, at time.Time, id, rev string, order int64) Command {
	t.Helper()
	c := Command{Workspace: "lab", NodeID: "node", ID: id, Kind: "connector.configure", ConnectorID: "demo", Revision: &rev, Order: order, IssuedAt: at.UnixMilli(), ExpiresAt: at.Add(time.Minute).UnixMilli()}
	raw, _ := json.Marshal([]any{"wick-control-plane:command:v2", c.Workspace, c.NodeID, c.ID, c.Kind, c.ConnectorID, c.Revision, c.IssuedAt, c.ExpiresAt, c.Order})
	h := sha256.Sum256(raw)
	r, s, err := ecdsa.Sign(rand.Reader, k, h[:])
	if err != nil {
		t.Fatal(err)
	}
	var encoded [64]byte
	r.FillBytes(encoded[:32])
	s.FillBytes(encoded[32:])
	c.Signature = base64.RawURLEncoding.EncodeToString(encoded[:])
	return c
}

func TestTransactionalDispatchRejectsOldOrderAfterRestartAndCommitsEffectOnce(t *testing.T) {
	ctx := context.Background()
	k := newKey(t)
	now := time.Now()
	path := filepath.Join(t.TempDir(), "dispatch.sqlite")
	open := func() (*sql.DB, *TransactionalDispatch) {
		db, err := sql.Open("sqlite", path+"?_pragma=synchronous(FULL)&_pragma=busy_timeout(5000)")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		if _, err = db.Exec("CREATE TABLE IF NOT EXISTS changes (revision TEXT NOT NULL)"); err != nil {
			t.Fatal(err)
		}
		d, err := OpenTransactionalDispatch(ctx, db, &k.PublicKey, "lab", "node")
		if err != nil {
			t.Fatal(err)
		}
		d.now = func() time.Time { return now }
		return db, d
	}
	pass := func(context.Context, *sql.Tx, Command) error { return nil }
	write := func(ctx context.Context, tx *sql.Tx, c Command) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO changes VALUES(?)", *c.Revision)
		return err
	}
	db, d := open()
	old := fixtureDispatchCommand(t, k, now, "first", "rev1", 1)
	latest := fixtureDispatchCommand(t, k, now, "latest", "rev2", 2)
	if r, err := d.Commit(ctx, latest, pass, write); err != nil || r != (DispatchResult{Outcome: "applied"}) {
		t.Fatalf("first: %+v %v", r, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, d = open()
	if r, err := d.Commit(ctx, latest, pass, write); err != nil || r != (DispatchResult{Outcome: "applied", Repeated: true}) {
		t.Fatalf("retry: %+v %v", r, err)
	}
	if r, err := d.Commit(ctx, old, pass, write); err != nil || r.Outcome != "rejected" {
		t.Fatalf("stale: %+v %v", r, err)
	}
	changed := fixtureDispatchCommand(t, k, now, "latest", "different", 3)
	if _, err := d.Commit(ctx, changed, pass, write); !errors.Is(err, errCommand) {
		t.Fatalf("conflict with committed ID: %v", err)
	}
	next := fixtureDispatchCommand(t, k, now, "next", "rev3", 3)
	no := errors.New("revoked local policy")
	if _, err := d.Commit(ctx, next, func(context.Context, *sql.Tx, Command) error { return no }, write); !errors.Is(err, no) {
		t.Fatal("denied policy applied")
	}
	if _, err := d.Commit(ctx, next, pass, func(ctx context.Context, tx *sql.Tx, c Command) error {
		if err := write(ctx, tx, c); err != nil {
			return err
		}
		return no
	}); !errors.Is(err, no) {
		t.Fatal("failed effect committed")
	}
	expires := fixtureDispatchCommand(t, k, now, "late", "late", 4)
	if _, err := d.Commit(ctx, expires, pass, func(ctx context.Context, tx *sql.Tx, c Command) error {
		if err := write(ctx, tx, c); err != nil {
			return err
		}
		now = now.Add(2 * time.Minute)
		return nil
	}); !errors.Is(err, errCommand) {
		t.Fatal("effect crossed expiry")
	}
	var count int
	var rev string
	if err := db.QueryRow("SELECT count(*),max(revision) FROM changes").Scan(&count, &rev); err != nil || count != 1 || rev != "rev2" {
		t.Fatalf("effects: %d %s %v", count, rev, err)
	}
}

func TestSignedProposalAloneNeverDispatches(t *testing.T) {
	ctx := context.Background()
	k := newKey(t)
	now := time.Now()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "deny.sqlite")+"?_pragma=synchronous(FULL)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	d, err := OpenTransactionalDispatch(ctx, db, &k.PublicKey, "lab", "node")
	if err != nil {
		t.Fatal(err)
	}
	d.now = func() time.Time { return now }
	c := fixtureDispatchCommand(t, k, now, "proposal", "rev1", 1)
	if !verifyCommand(&k.PublicKey, c, "lab", "node", now.UnixMilli()) {
		t.Fatal("test must use a valid signed, in-scope command")
	}

	called := false
	noEffect := func(context.Context, *sql.Tx, Command) error {
		called = true
		return nil
	}
	if _, err := d.Commit(ctx, c, nil, noEffect); !errors.Is(err, errCommand) {
		t.Fatalf("signature substituted for the missing authorization callback: %v", err)
	}
	denied := errors.New("no independent authorization")
	if _, err := d.Commit(ctx, c, func(context.Context, *sql.Tx, Command) error { return denied }, noEffect); !errors.Is(err, denied) {
		t.Fatalf("signature substituted for denied authorization: %v", err)
	}
	var receipts int
	if err := db.QueryRow("SELECT count(*) FROM wick_cp_command_receipt").Scan(&receipts); err != nil || receipts != 0 || called {
		t.Fatalf("unauthorized proposal reached effect or created a receipt: called=%t receipts=%d err=%v", called, receipts, err)
	}
}
