package snapshotstream

import (
	"bytes"
	"crypto/hpke"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/tink-crypto/tink-go/v2/keyset"
	"github.com/yogasw/wick/internal/pqwrap"
)

const (
	chunkKeyWrapDomain  = "wick/control-plane/chunk-keyset-wrap/v1\x00"
	maxChunkKeyEnvelope = 16 << 10
)

// ChunkKeyScope is resolved from an independently authenticated owner policy,
// never from an untrusted R2 object or a request's key declaration. The
// recovery key fingerprint is SHA-256 of the approved ML-KEM-768/X25519 public
// bytes; it is distinct from the enrolled device's proof-signing fingerprint.
// A dedicated dataset key can be reused for its exact epoch, not another
// dataset, workspace, sender, recipient, or recovery key.
type ChunkKeyScope struct {
	Workspace, Dataset, Sender, Receiver, KeyID string
	KeyEpoch                                    uint32
	RecoveryFingerprint                         string
}

func (s ChunkKeyScope) associatedData() ([]byte, error) {
	for _, v := range []string{s.Workspace, s.Dataset, s.Sender, s.Receiver, s.KeyID} {
		if !component.MatchString(v) {
			return nil, errors.New("invalid backup key scope")
		}
	}
	hash, err := hex.DecodeString(s.RecoveryFingerprint)
	if err != nil || len(hash) != sha256.Size || hex.EncodeToString(hash) != s.RecoveryFingerprint || s.KeyEpoch == 0 {
		return nil, errors.New("invalid recovery key scope")
	}
	return json.Marshal([]any{chunkKeyWrapDomain, s.Workspace, s.Dataset, s.Sender, s.Receiver, s.KeyID, s.KeyEpoch, s.RecoveryFingerprint})
}

func recoveryFingerprint(key hpke.PublicKey) string {
	sum := sha256.Sum256(key.Bytes())
	return hex.EncodeToString(sum[:])
}

func approvedRecoveryKey(key hpke.PublicKey, scope ChunkKeyScope) bool {
	return key != nil && key.KEM().ID() == hpke.MLKEM768X25519().ID() && recoveryFingerprint(key) == scope.RecoveryFingerprint
}

// recipientHPKEInfo is the single context derivation for both native and
// workspace-custodian rewrap verification. Keep this byte-compatible with
// existing backup envelopes.
func recipientHPKEInfo(aad []byte) []byte {
	return append([]byte(chunkKeyWrapDomain+"recipient\x00"), aad...)
}

// RecoveryEnvelopeHPKEInfo returns the exact existing public context. This
// is not key material or authorization; the caller must validate the scope
// against independent signed policy before any unwrap.
func RecoveryEnvelopeHPKEInfo(scope ChunkKeyScope) ([]byte, error) {
	aad, err := scope.associatedData()
	if err != nil {
		return nil, err
	}
	return recipientHPKEInfo(aad), nil
}

type recipientKeyAEAD struct {
	public  hpke.PublicKey
	private hpke.PrivateKey
}

func (a recipientKeyAEAD) Encrypt(plain, aad []byte) ([]byte, error) {
	if a.public == nil {
		return nil, errors.New("recovery public key unavailable")
	}
	return hpke.Seal(a.public, hpke.HKDFSHA256(), hpke.AES256GCM(), recipientHPKEInfo(aad), plain)
}

func (a recipientKeyAEAD) Decrypt(ciphertext, aad []byte) ([]byte, error) {
	if a.private == nil {
		return nil, errors.New("recovery private key unavailable")
	}
	return hpke.Open(a.private, hpke.HKDFSHA256(), hpke.AES256GCM(), recipientHPKEInfo(aad), ciphertext)
}

type localChunkKeyAEAD struct{ protector pqwrap.Protector }

func localKeyDomain(aad []byte) string {
	sum := sha256.Sum256(aad)
	return chunkKeyWrapDomain + "local:" + hex.EncodeToString(sum[:])
}

func (a localChunkKeyAEAD) Encrypt(plain, aad []byte) ([]byte, error) {
	if !a.protector.Enabled() {
		return nil, errors.New("existing PQ protector is required")
	}
	return a.protector.Seal(localKeyDomain(aad), plain), nil
}
func (a localChunkKeyAEAD) Decrypt(ciphertext, aad []byte) ([]byte, error) {
	if !a.protector.Enabled() || !pqwrap.Wrapped(ciphertext) {
		return nil, errors.New("unwrapped backup key rejected")
	}
	return a.protector.Open(localKeyDomain(aad), ciphertext, false)
}

type chunkKeyAEAD interface {
	Encrypt([]byte, []byte) ([]byte, error)
	Decrypt([]byte, []byte) ([]byte, error)
}

func writeChunkKeyset(scope ChunkKeyScope, h *keyset.Handle, aead chunkKeyAEAD) ([]byte, error) {
	aad, err := scope.associatedData()
	if err != nil || h == nil || h.Len() < 1 || h.Len() > 8 || validateKeyset(h) != nil {
		return nil, errors.New("invalid dedicated snapshot keyset or scope")
	}
	var buf bytes.Buffer
	if err = h.WriteWithAssociatedData(keyset.NewBinaryWriter(&buf), aead, aad); err != nil || buf.Len() < 1 || buf.Len() > maxChunkKeyEnvelope {
		return nil, errors.New("cannot wrap snapshot keyset")
	}
	return buf.Bytes(), nil
}

func readChunkKeyset(scope ChunkKeyScope, raw []byte, aead chunkKeyAEAD) (*keyset.Handle, error) {
	aad, err := scope.associatedData()
	if err != nil || len(raw) < 1 || len(raw) > maxChunkKeyEnvelope {
		return nil, errors.New("invalid snapshot key envelope")
	}
	h, err := keyset.ReadWithAssociatedData(keyset.NewBinaryReader(bytes.NewReader(raw)), aead, aad)
	if err != nil || h == nil || h.Len() < 1 || h.Len() > 8 || validateKeyset(h) != nil {
		return nil, errors.New("cannot authenticate snapshot key envelope")
	}
	return h, nil
}

// WrapChunkKeyForRecipient produces only an encrypted Tink keyset envelope.
// The caller supplies the public key from verified owner policy. There is no
// private-key provisioning, retrieval, transport or implicit key fallback.
func WrapChunkKeyForRecipient(scope ChunkKeyScope, approvedPublic []byte, h *keyset.Handle) ([]byte, error) {
	if len(approvedPublic) == 0 || len(approvedPublic) > 4096 {
		return nil, errors.New("invalid approved recovery public key")
	}
	pub, err := hpke.MLKEM768X25519().NewPublicKey(approvedPublic)
	if err != nil || !approvedRecoveryKey(pub, scope) {
		return nil, errors.New("unapproved recovery public key")
	}
	return writeChunkKeyset(scope, h, recipientKeyAEAD{public: pub})
}

// OpenChunkKeyForRecipient refuses different recipients, scopes, epochs and
// classical-only keys. The private key is supplied by the approved recovery
// key provider, not loaded from a request or stored beside the backup.
func OpenChunkKeyForRecipient(scope ChunkKeyScope, wrapped []byte, recoveryPrivate hpke.PrivateKey) (*keyset.Handle, error) {
	if recoveryPrivate == nil || recoveryPrivate.KEM().ID() != hpke.MLKEM768X25519().ID() || !approvedRecoveryKey(recoveryPrivate.PublicKey(), scope) {
		return nil, errors.New("unapproved recovery private key")
	}
	return readChunkKeyset(scope, wrapped, recipientKeyAEAD{private: recoveryPrivate})
}

// WrapChunkKeyLocally protects the source's dedicated keyset with an existing
// explicitly unlocked Wick PQ deployment protector. Never provision keys here;
// a zero/disabled protector MUST NOT write plaintext (Protector.Seal's
// legacy behavior when disabled). This is separate from the recipient envelope.
func WrapChunkKeyLocally(scope ChunkKeyScope, h *keyset.Handle, protector pqwrap.Protector) ([]byte, error) {
	if !protector.Enabled() {
		return nil, errors.New("existing PQ protector required")
	}
	return writeChunkKeyset(scope, h, localChunkKeyAEAD{protector})
}

func OpenChunkKeyLocally(scope ChunkKeyScope, wrapped []byte, protector pqwrap.Protector) (*keyset.Handle, error) {
	if !protector.Enabled() {
		return nil, errors.New("existing PQ protector required")
	}
	return readChunkKeyset(scope, wrapped, localChunkKeyAEAD{protector})
}

// The delta key is independently generated by the approved source policy.
// It is never a Tink snapshot keyset or the PQ deployment data key. Distinct
// cryptographic contexts prevent using even a valid snapshot envelope as
// a delta key, or a valid local delta envelope as a recipient envelope.
const deltaKeyWrapDomain = "wick/control-plane/delta-key-wrap/v1\x00"

func deltaKeyAAD(scope ChunkKeyScope) ([]byte, error) {
	if _, err := scope.associatedData(); err != nil {
		return nil, err
	}
	return json.Marshal([]any{deltaKeyWrapDomain, scope.Workspace, scope.Dataset, scope.Sender, scope.Receiver, scope.KeyID, scope.KeyEpoch, scope.RecoveryFingerprint})
}

func deltaLocalDomain(aad []byte) string {
	sum := sha256.Sum256(aad)
	return deltaKeyWrapDomain + "local:" + hex.EncodeToString(sum[:])
}

func WrapDeltaKeyLocally(scope ChunkKeyScope, key []byte, protector pqwrap.Protector) ([]byte, error) {
	aad, err := deltaKeyAAD(scope)
	if err != nil || len(key) != 32 || !protector.Enabled() {
		return nil, errors.New("invalid delta key or existing local protector")
	}
	return protector.Seal(deltaLocalDomain(aad), key), nil
}

func OpenDeltaKeyLocally(scope ChunkKeyScope, wrapped []byte, protector pqwrap.Protector) ([]byte, error) {
	aad, err := deltaKeyAAD(scope)
	if err != nil || len(wrapped) == 0 || len(wrapped) > maxChunkKeyEnvelope || !protector.Enabled() || !pqwrap.Wrapped(wrapped) {
		return nil, errors.New("invalid delta key envelope")
	}
	key, err := protector.Open(deltaLocalDomain(aad), wrapped, false)
	if err != nil || len(key) != 32 {
		clear(key)
		return nil, errors.New("cannot authenticate local delta key")
	}
	return key, nil
}

func WrapDeltaKeyForRecipient(scope ChunkKeyScope, key, approvedPublic []byte) ([]byte, error) {
	aad, err := deltaKeyAAD(scope)
	if err != nil || len(key) != 32 || len(approvedPublic) == 0 || len(approvedPublic) > 4096 {
		return nil, errors.New("invalid delta key scope or recovery public key")
	}
	pub, err := hpke.MLKEM768X25519().NewPublicKey(approvedPublic)
	if err != nil || !approvedRecoveryKey(pub, scope) {
		return nil, errors.New("unapproved recovery public key")
	}
	return hpke.Seal(pub, hpke.HKDFSHA256(), hpke.AES256GCM(), append([]byte(deltaKeyWrapDomain+"recipient\x00"), aad...), key)
}

func OpenDeltaKeyForRecipient(scope ChunkKeyScope, wrapped []byte, private hpke.PrivateKey) ([]byte, error) {
	aad, err := deltaKeyAAD(scope)
	if err != nil || len(wrapped) == 0 || len(wrapped) > maxChunkKeyEnvelope || private == nil || private.KEM().ID() != hpke.MLKEM768X25519().ID() || !approvedRecoveryKey(private.PublicKey(), scope) {
		return nil, errors.New("invalid delta key envelope or recovery key")
	}
	key, err := hpke.Open(private, hpke.HKDFSHA256(), hpke.AES256GCM(), append([]byte(deltaKeyWrapDomain+"recipient\x00"), aad...), wrapped)
	if err != nil || len(key) != 32 {
		clear(key)
		return nil, errors.New("cannot authenticate recipient delta key")
	}
	return key, nil
}
