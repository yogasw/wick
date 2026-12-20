package sqlitedelta

import (
	"bytes"
	"cmp"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// DeltaWireFormat is distinct from every full-snapshot format.
const DeltaWireFormat = "wick/sqlite-delta/v1"

var ErrDeltaWire = errors.New("invalid authenticated SQLite delta")

type DeltaManifest struct {
	Format    string
	Scope     Scope
	Sequence  int64
	RequestID string // opaque random id, never derived from plaintext
}

type EncryptedDelta struct {
	Manifest   DeltaManifest
	Ciphertext []byte
}

// DeltaAcknowledgement is signed by the trusted receiver only after a durable
// detached transaction. Staging or a bare R2 PUT is not an acknowledgement.
type DeltaAcknowledgement struct {
	Manifest     DeltaManifest
	CipherDigest string
	Signature    []byte
}

type PrivateDeltaTransport func(context.Context, EncryptedDelta) (DeltaAcknowledgement, error)

// PrepareDelta may use the private outbox digest only as a LOCAL index. It must
// atomically retain exactly one sealed batch per scoped sequence BEFORE returning
// for network submission. On restart and every retry it must return those exact
// retained bytes, never generate a replacement. The callback is not a live
// scheduler or permission grant, and a verified caller separately owns pruning.
type PrepareDelta func(context.Context, Scope, int64, string, func() (EncryptedDelta, error)) (EncryptedDelta, error)

type DeltaCodec struct{ aead cipher.AEAD }

// NewDeltaCodec takes a separately provisioned purpose-bound 32-byte delta key.
// It uses the same standard random-nonce GCM API as the bounded SQLite codec.
func NewDeltaCodec(key []byte) (*DeltaCodec, error) {
	if len(key) != 32 {
		return nil, ErrDeltaWire
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	return &DeltaCodec{aead: aead}, nil
}

func deltaAAD(expected Scope, m DeltaManifest) ([]byte, error) {
	if m.Format != DeltaWireFormat || m.Sequence <= 0 || m.Sequence > maxSafeCounter ||
		len(m.RequestID) != 48 {
		return nil, ErrDeltaWire
	}
	id, err := hex.DecodeString(m.RequestID)
	if err != nil || hex.EncodeToString(id) != m.RequestID {
		return nil, ErrDeltaWire
	}
	exact, err := scopeBytes(expected)
	if err != nil {
		return nil, err
	}
	remote, err := scopeBytes(m.Scope)
	if err != nil || !bytes.Equal(exact, remote) {
		return nil, ErrDeltaWire
	}
	tag := append([]byte(DeltaWireFormat+"\x00"), id...)
	tag = binary.BigEndian.AppendUint64(tag, uint64(m.Sequence))
	return append(tag, exact...), nil
}

func deltaPlain(scope Scope, payload []byte) (string, error) {
	if len(payload) == 0 || len(payload) > maxBytes {
		return "", ErrDeltaWire
	}
	s, err := scopeBytes(scope)
	if err != nil {
		return "", err
	}
	var changes []Change
	if err := json.Unmarshal(payload, &changes); err != nil {
		return "", ErrDeltaWire
	}
	canonical, err := batchBytes(scope, changes)
	defer clear(canonical)
	if err != nil || !bytes.Equal(canonical, payload) {
		return "", ErrDeltaWire
	}
	return hashPayload(s, payload), nil
}

func (c *DeltaCodec) Seal(scope Scope, b Batch) (EncryptedDelta, error) {
	digest, err := deltaPlain(scope, b.Payload)
	if err != nil || digest != b.Digest {
		return EncryptedDelta{}, ErrDeltaWire
	}
	var opaque [24]byte
	if _, err := rand.Read(opaque[:]); err != nil {
		return EncryptedDelta{}, err
	}
	scope.Columns = slices.Clone(scope.Columns)
	m := DeltaManifest{Format: DeltaWireFormat, Scope: scope, Sequence: b.Sequence, RequestID: hex.EncodeToString(opaque[:])}
	aad, err := deltaAAD(scope, m)
	if err != nil {
		return EncryptedDelta{}, err
	}
	return EncryptedDelta{Manifest: m, Ciphertext: c.aead.Seal(nil, nil, b.Payload, aad)}, nil
}

func (c *DeltaCodec) Open(expected Scope, d EncryptedDelta) (Batch, error) {
	aad, err := deltaAAD(expected, d.Manifest)
	if err != nil || len(d.Ciphertext) <= c.aead.Overhead() || len(d.Ciphertext) > maxBytes+c.aead.Overhead() {
		return Batch{}, ErrDeltaWire
	}
	body, err := c.aead.Open(nil, nil, d.Ciphertext, aad)
	if err != nil {
		return Batch{}, ErrDeltaWire
	}
	digest, err := deltaPlain(expected, body)
	if err != nil {
		clear(body)
		return Batch{}, ErrDeltaWire
	}
	return Batch{Sequence: d.Manifest.Sequence, Digest: digest, Payload: body}, nil
}

// DeltaObjectKey occupies a dedicated private namespace and identifies exact
// retained request bytes. The provider must conditionally create, not replace.
func DeltaObjectKey(m DeltaManifest) (string, error) {
	if _, err := deltaAAD(m.Scope, m); err != nil {
		return "", err
	}
	return "wick-sqlite-delta/v1/" + m.RequestID, nil
}

func deltaAckHash(expected Scope, m DeltaManifest, cipherDigest string) ([32]byte, error) {
	aad, err := deltaAAD(expected, m)
	if err != nil || !digestID.MatchString(cipherDigest) {
		return [32]byte{}, ErrDeltaWire
	}
	digest, _ := hex.DecodeString(cipherDigest)
	once := append([]byte(DeltaWireFormat+"/detached-ack\x00"), digest...)
	return sha256.Sum256(append(once, aad...)), nil
}

// EncryptedPublisher adapts a bounded private transport to RunNext. The caller
// supplies the reviewed and durable spool and the authorized receiver key.
func (c *DeltaCodec) EncryptedPublisher(receiver *ecdsa.PublicKey, prepare PrepareDelta, send PrivateDeltaTransport) Publisher {
	return func(ctx context.Context, scope Scope, b Batch) (Receipt, error) {
		if receiver == nil || receiver.Curve != elliptic.P256() || receiver.X == nil || receiver.Y == nil ||
			!elliptic.P256().IsOnCurve(receiver.X, receiver.Y) || prepare == nil || send == nil {
			return Receipt{}, ErrDeltaWire
		}
		d, err := prepare(ctx, scope, b.Sequence, b.Digest, func() (EncryptedDelta, error) { return c.Seal(scope, b) })
		if err != nil {
			return Receipt{}, err
		}
		decoded, err := c.Open(scope, d)
		defer clear(decoded.Payload)
		if err != nil || decoded.Sequence != b.Sequence || decoded.Digest != b.Digest ||
			!bytes.Equal(decoded.Payload, b.Payload) {
			return Receipt{}, ErrDeltaWire
		}
		digest := fmt.Sprintf("%x", sha256.Sum256(d.Ciphertext))
		id := d.Manifest.RequestID
		ack, err := send(ctx, d)
		if err != nil {
			return Receipt{}, err
		}
		input, err := deltaAckHash(scope, ack.Manifest, ack.CipherDigest)
		if err != nil || ack.Manifest.Sequence != b.Sequence || ack.Manifest.RequestID != id ||
			ack.CipherDigest != digest || len(ack.Signature) == 0 || len(ack.Signature) > 80 ||
			!ecdsa.VerifyASN1(receiver, input[:], ack.Signature) {
			return Receipt{}, ErrDeltaWire
		}
		return Receipt{Sequence: b.Sequence, Digest: b.Digest, BaselineDigest: scope.BaselineDigest,
			BaselineGeneration: scope.BaselineGeneration, KeyEpoch: scope.KeyEpoch}, nil
	}
}

// DeltaSenderIntent is the exact enrolled-source authorization input. Its
// manifest scope has sorted, validated columns; CipherDigest covers all
// received encrypted bytes. Symmetric decryption is not sender identity.
type DeltaSenderIntent struct {
	Manifest     DeltaManifest
	CipherDigest string
}

// DeltaSenderVerifier must independently authenticate a fresh enrolled-source
// proof bound to every field of the intent. The returned lease must recheck
// that exact authorization and current revocation/epoch policy without
// consuming the one-use proof twice.
type DeltaSenderVerifier func(context.Context, DeltaSenderIntent) (DeltaSenderLease, error)
type DeltaSenderLease func(context.Context, DeltaSenderIntent) error

func canonicalDeltaScope(s Scope) Scope {
	s.Columns = slices.Clone(s.Columns)
	slices.SortFunc(s.Columns, func(a, b Column) int { return cmp.Compare(a.ID, b.ID) })
	return s
}

func validDeltaSigner(k *ecdsa.PrivateKey) bool {
	curve := elliptic.P256()
	if k == nil || k.Curve != curve || k.X == nil || k.Y == nil || k.D == nil ||
		k.D.Sign() <= 0 || k.D.Cmp(curve.Params().N) >= 0 || !curve.IsOnCurve(k.X, k.Y) {
		return false
	}
	var scalar [32]byte
	k.D.FillBytes(scalar[:])
	x, y := curve.ScalarBaseMult(scalar[:])
	clear(scalar[:])
	return x.Cmp(k.X) == 0 && y.Cmp(k.Y) == 0
}

// ApplyEncryptedDetached independently authenticates the sender before
// decryption and applies an exact delta to an isolated projection. Current
// policy is rechecked before replay and after the detached transaction commits,
// before signing. It adds no live DB, network route, or automatic activation.
func (c *DeltaCodec) ApplyEncryptedDetached(ctx context.Context, db *sql.DB, expected Scope, d EncryptedDelta,
	verify DeltaSenderVerifier, receiver *ecdsa.PrivateKey) (DeltaAcknowledgement, error) {
	if verify == nil || !validDeltaSigner(receiver) || len(d.Ciphertext) <= c.aead.Overhead() ||
		len(d.Ciphertext) > maxBytes+c.aead.Overhead() {
		return DeltaAcknowledgement{}, ErrDeltaWire
	}
	expected = canonicalDeltaScope(expected)
	if _, err := deltaAAD(expected, d.Manifest); err != nil {
		return DeltaAcknowledgement{}, err
	}
	d.Manifest.Scope = canonicalDeltaScope(d.Manifest.Scope)
	d.Ciphertext = bytes.Clone(d.Ciphertext)
	digest := fmt.Sprintf("%x", sha256.Sum256(d.Ciphertext))
	makeIntent := func() DeltaSenderIntent {
		m := d.Manifest
		m.Scope = canonicalDeltaScope(m.Scope)
		return DeltaSenderIntent{Manifest: m, CipherDigest: digest}
	}
	if err := ctx.Err(); err != nil {
		return DeltaAcknowledgement{}, err
	}
	lease, err := verify(ctx, makeIntent())
	if err != nil {
		return DeltaAcknowledgement{}, err
	}
	if lease == nil {
		return DeltaAcknowledgement{}, ErrDeltaWire
	}
	current := func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return lease(ctx, makeIntent())
	}
	if err := current(ctx); err != nil {
		return DeltaAcknowledgement{}, err
	}
	b, err := c.Open(expected, d)
	if err != nil {
		return DeltaAcknowledgement{}, err
	}
	defer clear(b.Payload)
	if _, err := ApplyDetached(ctx, db, expected, b, func(ctx context.Context, _ Scope, _ Batch) error { return current(ctx) }); err != nil {
		return DeltaAcknowledgement{}, err
	}
	if err := current(ctx); err != nil {
		return DeltaAcknowledgement{}, err
	}
	input, err := deltaAckHash(expected, d.Manifest, digest)
	if err != nil {
		return DeltaAcknowledgement{}, err
	}
	sig, err := ecdsa.SignASN1(rand.Reader, receiver, input[:])
	if err != nil {
		return DeltaAcknowledgement{}, err
	}
	return DeltaAcknowledgement{Manifest: d.Manifest, CipherDigest: digest, Signature: sig}, nil
}
