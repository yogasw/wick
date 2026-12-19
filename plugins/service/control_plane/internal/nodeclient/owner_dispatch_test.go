package nodeclient

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/commandintent"
)

func TestOwnerReceiptAndEffectCommitTogether(t *testing.T) {
	ctx := context.Background()
	mailbox, passkey := newKey(t), newKey(t)
	dir := t.TempDir()
	open := func(name string) *sql.DB {
		db, err := sql.Open("sqlite", filepath.Join(dir, name)+"?_pragma=synchronous(FULL)&_pragma=busy_timeout(5000)")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	authDB := open("approval.sqlite")
	target := open("effects.sqlite")
	if _, err := target.Exec("CREATE TABLE effects(v TEXT)"); err != nil {
		t.Fatal(err)
	}
	owner := commandintent.Owner{Account: "lab-owner", Subject: "owner-person"}
	cfg := commandintent.Config{Owner: owner, Workspace: "lab", Origin: "https://approval.example.test", RPID: "approval.example.test",
		CredentialID: []byte("synthetic-registered-credential"), UserHandle: []byte("synthetic-registered-user"), PublicKey: &passkey.PublicKey}
	authority, err := commandintent.Open(ctx, authDB, cfg)
	if err != nil {
		t.Fatal(err)
	}
	pub, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sign, err := commandintent.OpenReceiptAuthority(ctx, authority, private)
	if err != nil {
		t.Fatal(err)
	}
	openDispatch := func() *OwnerTransactionalDispatch {
		d, err := OpenOwnerTransactionalDispatch(ctx, target, &mailbox.PublicKey, pub, owner, "lab", "node")
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	d := openDispatch()
	cmd := fixtureDispatchCommand(t, mailbox, time.Now(), "802df282-2662-44c7-a4ad-af93bc68f141", "revision", 1)
	action := commandAction(cmd)
	challenge, err := authority.Issue(ctx, owner, action)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{"type": "webauthn.get", "origin": cfg.Origin, "challenge": challenge.Value, "crossOrigin": false})
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 37)
	rp := sha256.Sum256([]byte(cfg.RPID))
	copy(auth, rp[:])
	auth[32] = 5
	binary.BigEndian.PutUint32(auth[33:], 1)
	client := sha256.Sum256(data)
	h := sha256.Sum256(append(auth, client[:]...))
	sig, err := ecdsa.SignASN1(rand.Reader, passkey, h[:])
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := sign.Consume(ctx, owner, action, challenge.ID, commandintent.Assertion{CredentialID: cfg.CredentialID,
		UserHandle: cfg.UserHandle, ClientData: data, AuthenticatorData: auth, Signature: sig})
	if err != nil {
		t.Fatal(err)
	}
	ok := func(context.Context, *sql.Tx, Command) error { return nil }
	insert := func(ctx context.Context, tx *sql.Tx, c Command) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO effects VALUES(?)", *c.Revision)
		return err
	}
	if _, err = d.Commit(ctx, cmd, commandintent.SignedReceipt{}, ok, insert); !errors.Is(err, errCommand) {
		t.Fatal("no receipt", err)
	}
	other := fixtureDispatchCommand(t, mailbox, time.Now(), cmd.ID, "other", 2)
	if _, err = d.Commit(ctx, other, receipt, ok, insert); !errors.Is(err, errCommand) {
		t.Fatal("changed action", err)
	}
	legacy, err := OpenTransactionalDispatch(ctx, target, &mailbox.PublicKey, "lab", "node")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = legacy.Commit(ctx, cmd, ok, insert); !errors.Is(err, errCommand) {
		t.Fatal("owner pin allowed legacy path", err)
	}
	testFailure := errors.New("fixture rollback")
	_, err = d.Commit(ctx, cmd, receipt, ok, func(ctx context.Context, tx *sql.Tx, c Command) error {
		if err := insert(ctx, tx, c); err != nil {
			return err
		}
		return testFailure
	})
	if !errors.Is(err, testFailure) {
		t.Fatal("failed effect was not rolled back", err)
	}
	result, err := d.Commit(ctx, cmd, receipt, ok, insert)
	if err != nil || result.Outcome != "applied" || result.Repeated {
		t.Fatal("receipt lost after rollback", result, err)
	}
	if err = target.Close(); err != nil {
		t.Fatal(err)
	}
	target = open("effects.sqlite")
	d = openDispatch()
	result, err = d.Commit(ctx, cmd, receipt, ok, insert)
	if err != nil || !result.Repeated {
		t.Fatal("retry duplicated work", result, err)
	}
	var effects, spent int
	if err := target.QueryRow("SELECT COUNT(*) FROM effects").Scan(&effects); err != nil {
		t.Fatal(err)
	}
	if err := target.QueryRow("SELECT COUNT(*) FROM wick_cp_spent_owner_receipts").Scan(&spent); err != nil || effects != 1 || spent != 1 {
		t.Fatal(effects, spent, err)
	}
}
