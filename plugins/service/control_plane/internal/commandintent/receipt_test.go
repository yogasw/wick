package commandintent

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"testing"
	"time"
)

func TestReceiptPersistsAndBindsExactActionOnly(t *testing.T) {
	f := fresh(t)
	a, db := f.open(t)
	pub, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	issuer, err := OpenReceiptAuthority(f.ctx, a, private)
	if err != nil {
		t.Fatal(err)
	}
	challenge := f.issue(t, a, f.action)
	assertion := f.proof(t, challenge, 1)
	if _, err := issuer.Read(f.ctx, f.cfg.Owner, f.action, challenge.ID); !errors.Is(err, ErrDenied) {
		t.Fatal("unapproved read", err)
	}
	r, err := issuer.Consume(f.ctx, f.cfg.Owner, f.action, challenge.ID, assertion)
	if err != nil || VerifySignedReceipt(pub, f.at, f.cfg.Owner, f.action, r) != nil {
		t.Fatal("valid receipt unavailable", err)
	}
	if _, err := issuer.Consume(f.ctx, f.cfg.Owner, f.action, challenge.ID, assertion); !errors.Is(err, ErrDenied) {
		t.Fatal("second approval", err)
	}
	_ = db.Close()
	a, _ = f.open(t)
	issuer, err = OpenReceiptAuthority(f.ctx, a, private)
	if err != nil {
		t.Fatal(err)
	}
	again, err := issuer.Read(f.ctx, f.cfg.Owner, f.action, challenge.ID)
	if err != nil || !bytes.Equal(again.Signature, r.Signature) {
		t.Fatal("durable readback", err)
	}
	action := f.action
	action.Order++
	if VerifySignedReceipt(pub, f.at, f.cfg.Owner, action, r) == nil {
		t.Fatal("bound ordinal changed")
	}
	if _, err := issuer.Read(f.ctx, f.cfg.Owner, action, challenge.ID); !errors.Is(err, ErrDenied) {
		t.Fatal("bound readback", err)
	}
	owner := f.cfg.Owner
	owner.Subject = "different-owner"
	if VerifySignedReceipt(pub, f.at, owner, f.action, r) == nil {
		t.Fatal("owner changed")
	}
	r.Signature[0] ^= 1
	if VerifySignedReceipt(pub, f.at, f.cfg.Owner, f.action, r) == nil {
		t.Fatal("modified receipt verified")
	}
	_, another, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenReceiptAuthority(f.ctx, a, another); !errors.Is(err, ErrDenied) {
		t.Fatal("replaced signing pin", err)
	}
	f.at = f.at.Add(120 * time.Second)
	if _, err := issuer.Read(f.ctx, f.cfg.Owner, f.action, challenge.ID); !errors.Is(err, ErrDenied) {
		t.Fatal("expired receipt readable", err)
	}
}

func TestReceiptWriteFailureRollsBackApprovalAndCounter(t *testing.T) {
	f := fresh(t)
	a, db := f.open(t)
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	issuer, err := OpenReceiptAuthority(f.ctx, a, private)
	if err != nil {
		t.Fatal(err)
	}
	c := f.issue(t, a, f.action)
	p := f.proof(t, c, 1)
	_, err = db.Exec(`CREATE TRIGGER test_reject_receipt BEFORE INSERT ON wick_cp_signed_intent_receipts BEGIN SELECT RAISE(ABORT,'fixture write failure'); END`)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := issuer.Consume(f.ctx, f.cfg.Owner, f.action, c.ID, p); err == nil || len(got.Signature) != 0 {
		t.Fatal("receipt escaped rollback")
	}
	var used int
	if err := db.QueryRow(`SELECT counter FROM wick_cp_intent_pin`).Scan(&used); err != nil || used != 0 {
		t.Fatal("counter committed without receipt", used, err)
	}
	if _, err = db.Exec(`DROP TRIGGER test_reject_receipt`); err != nil {
		t.Fatal(err)
	}
	if _, err = issuer.Consume(f.ctx, f.cfg.Owner, f.action, c.ID, p); err != nil {
		t.Fatal("rolled-back consent was not retryable", err)
	}
}
