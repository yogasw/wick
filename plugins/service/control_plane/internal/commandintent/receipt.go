package commandintent

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"time"
)

// SignedReceipt attests a single durably approved action. It is not a node
// dispatch API. A future dispatcher must persist consumption and effect
// atomically and recheck current local authorization.
type SignedReceipt struct {
	ID         string `json:"id"`
	ActionHash string `json:"action_hash"`
	ClaimedAt  int64  `json:"claimed_at"`
	ExpiresAt  int64  `json:"expires_at"`
	Signature  []byte `json:"signature"`
}

func (r SignedReceipt) payload() []byte {
	wire, _ := json.Marshal([]any{"wick-control-plane:owner-intent-receipt:v1",
		r.ID, r.ActionHash, r.ClaimedAt, r.ExpiresAt})
	return wire
}

// VerifySignedReceipt requires the receiver's separately provisioned trust,
// authenticated eligible owner identity, and intended target action. It
// neither accepts a verification key from a receipt nor handles replay.
func VerifySignedReceipt(pinned ed25519.PublicKey, now time.Time, owner Owner, action Action, r SignedReceipt) error {
	at := now.UnixMilli()
	if len(pinned) != ed25519.PublicKeySize || len(r.Signature) != ed25519.SignatureSize ||
		!canonicalLength(r.ID, 16) || len(r.ActionHash) != 64 ||
		r.ClaimedAt < 1 || r.ClaimedAt > at || r.ClaimedAt > maxTimestampMS ||
		r.ClaimedAt+clockSkewMS < action.IssuedAt || r.ExpiresAt != action.ExpiresAt ||
		r.ExpiresAt <= r.ClaimedAt {
		return ErrDenied
	}
	hash, err := digestAction(owner, action, at)
	if err != nil || hex.EncodeToString(hash[:]) != r.ActionHash || !ed25519.Verify(pinned, r.payload(), r.Signature) {
		return ErrDenied
	}
	return nil
}

type ReceiptAuthority struct {
	approval *Authority
	private  ed25519.PrivateKey
}

// OpenReceiptAuthority opts into receipts on the independent approval host.
// The signing public key is bound to its existing durable database. Key
// rotation or recovery requires a deliberate new authority provisioning.
func OpenReceiptAuthority(ctx context.Context, approval *Authority, signer ed25519.PrivateKey) (*ReceiptAuthority, error) {
	if approval == nil || len(signer) != ed25519.PrivateKeySize {
		return nil, ErrDenied
	}
	canonical := ed25519.NewKeyFromSeed(signer.Seed())
	if subtle.ConstantTimeCompare(canonical, signer) != 1 {
		clear(canonical)
		return nil, ErrDenied
	}
	keep := false
	defer func() {
		if !keep {
			clear(canonical)
		}
	}()
	conn, err := approval.connection(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	pub := canonical.Public().(ed25519.PublicKey)
	if _, err = tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS main.wick_cp_intent_receipt_pin (
		slot INTEGER PRIMARY KEY CHECK(slot=1), pin BLOB NOT NULL CHECK(length(pin)=32)) STRICT`); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO main.wick_cp_intent_receipt_pin VALUES(1,?)`, []byte(pub)); err != nil {
		return nil, err
	}
	var actual []byte
	if err = tx.QueryRowContext(ctx, `SELECT pin FROM main.wick_cp_intent_receipt_pin WHERE slot=1`).Scan(&actual); err != nil {
		return nil, err
	}
	if !bytes.Equal(actual, pub) {
		return nil, ErrDenied
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	keep = true
	return &ReceiptAuthority{approval: approval, private: canonical}, nil
}

// Consume signs only after the original WebAuthn verification. Receipt,
// counter and claim share one transaction and no receipt returns on failure.
func (s *ReceiptAuthority) Consume(ctx context.Context, owner Owner, action Action, id string, assertion Assertion) (SignedReceipt, error) {
	if s == nil || s.approval == nil || len(s.private) != ed25519.PrivateKeySize {
		return SignedReceipt{}, ErrDenied
	}
	var receipt SignedReceipt
	_, err := s.approval.consume(ctx, owner, action, id, assertion, func(ctx context.Context, tx *sql.Tx, claim Claim) error {
		receipt = SignedReceipt{ID: claim.ID, ActionHash: claim.ActionDigest, ClaimedAt: claim.ClaimedAt, ExpiresAt: action.ExpiresAt}
		receipt.Signature = ed25519.Sign(s.private, receipt.payload())
		_, err := tx.ExecContext(ctx, `INSERT INTO main.wick_cp_signed_intent_receipts VALUES(?,?,?,?,?)`,
			receipt.ID, receipt.ActionHash, receipt.ClaimedAt, receipt.ExpiresAt, receipt.Signature)
		return err
	})
	if err != nil {
		return SignedReceipt{}, err
	}
	return receipt, nil
}

// Read returns the exact stored proof after a lost response, but only for the
// already authenticated owner and exact action. Exposing this as an endpoint
// without independent owner authentication would be unsafe.
func (s *ReceiptAuthority) Read(ctx context.Context, owner Owner, action Action, id string) (SignedReceipt, error) {
	if s == nil || s.approval == nil || len(s.private) != ed25519.PrivateKeySize || !canonicalLength(id, 16) {
		return SignedReceipt{}, ErrDenied
	}
	at := s.approval.now()
	if _, err := s.approval.digest(owner, action, at.UnixMilli()); err != nil {
		return SignedReceipt{}, err
	}
	conn, err := s.approval.connection(ctx)
	if err != nil {
		return SignedReceipt{}, err
	}
	defer conn.Close()
	r := SignedReceipt{ID: id}
	var last int64
	err = conn.QueryRowContext(ctx, `SELECT r.action_hash,r.claimed,r.expires,r.signature,p.last_time
		FROM main.wick_cp_signed_intent_receipts r JOIN main.wick_cp_intent_pin p ON p.slot=1 WHERE r.id=?`, id).
		Scan(&r.ActionHash, &r.ClaimedAt, &r.ExpiresAt, &r.Signature, &last)
	check := s.approval.now()
	if err != nil || check.Before(at) || check.UnixMilli() < last || VerifySignedReceipt(s.private.Public().(ed25519.PublicKey), check, owner, action, r) != nil {
		return SignedReceipt{}, ErrDenied
	}
	return r, nil
}
