package replica

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hpke"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
)

var ErrEnvelope = errors.New("logical metadata envelope refused")

const contentDomain = "wick/logical-content/v1\x00"
const wrapDomain = "wick/logical-recipient-key/v1\x00"
const maxMetadataCipher = 8192

// Recipient is policy-resolved, never inferred from an untrusted envelope.
// GrantEpoch is independently checked and may differ from the revision epoch.
type Recipient struct {
	Node, RecoveryFingerprint string
	GrantEpoch                uint64
}
type RecipientPublic struct {
	Grant  Recipient
	Public []byte
}
type RecipientEnvelope struct {
	Grant   Recipient
	Wrapped []byte
}
type ProtectedMetadata struct {
	Event      Event
	Ciphertext []byte
	Envelopes  []RecipientEnvelope
}

// AuthorizeEnvelope must independently validate workspace membership, the
// exact record, actor and recipient, policy epoch, grant, approved recovery
// public fingerprint, and current revocation. This package is not authority.
type AuthorizeEnvelope func(context.Context, Event, Recipient) error

func recipientValid(r Recipient) bool {
	return validID(r.Node) && digest(r.RecoveryFingerprint) && r.GrantEpoch > 0
}
func fingerprint(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func contentAAD(r Revision) ([]byte, error) {
	// Bind draft identity (excluding ciphertext digest to avoid a circular
	// hash). The full revision ID including ciphertext digest is bound in
	// the separate HPKE envelope and authenticated event signature.
	r.BlobSHA = strings.Repeat("0", 64)
	if r.Deleted {
		return nil, ErrEnvelope
	}
	if _, err := RevisionID(r); err != nil {
		return nil, ErrEnvelope
	}
	if len(r.Parents) == 0 {
		r.Parents = nil
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return nil, ErrEnvelope
	}
	return append([]byte(contentDomain), raw...), nil
}
func wrapAAD(event Event, r Recipient) ([]byte, error) {
	id, err := RevisionID(event.Revision)
	if err != nil || id != event.ID || event.Revision.Deleted || !recipientValid(r) {
		return nil, ErrEnvelope
	}
	b, err := json.Marshal([]any{event.Revision.Workspace, event.ID, r.Node, r.RecoveryFingerprint, r.GrantEpoch})
	if err != nil {
		return nil, ErrEnvelope
	}
	return append([]byte(wrapDomain), b...), nil
}
func metaAEAD(key []byte) (cipher.AEAD, error) {
	if len(key) != 32 {
		return nil, ErrEnvelope
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, ErrEnvelope
	}
	return cipher.NewGCMWithRandomNonce(block)
}

// SealMetadataRevision seals a common ciphertext exactly once; each approved
// device gets a separate X-Wing ML-KEM-768/X25519 HPKE envelope of the same
// fresh per-record content key. The caller must sign Event after sealing and
// publish atomically; this function performs no disk or network writes.
// Only the narrow typed detached metadata adapter is admitted here. Credential
// portability requires separate reviewed projection and import contracts.
func SealMetadataRevision(ctx context.Context, draft Revision, m Metadata, recipients []RecipientPublic, authorize AuthorizeEnvelope) (ProtectedMetadata, error) {
	if !validMetadata(draft.Key, m) {
		return ProtectedMetadata{}, ErrEnvelope
	}
	plain, err := json.Marshal(m)
	if err != nil {
		return ProtectedMetadata{}, ErrEnvelope
	}
	defer clear(plain)
	return sealLogicalPayload(ctx, draft, plain, recipients, authorize)
}
func sealLogicalPayload(ctx context.Context, draft Revision, plain []byte, recipients []RecipientPublic, authorize AuthorizeEnvelope) (ProtectedMetadata, error) {
	if ctx.Err() != nil || draft.BlobSHA != "" || draft.Deleted || len(plain) == 0 || len(plain) > func() int {
		if ConnectorDefinitionKey(draft.Key) {
			return MaxDefinitionCipher - 28
		}
		return 4096
	}() || len(recipients) < 1 || len(recipients) > 64 || authorize == nil {
		return ProtectedMetadata{}, ErrEnvelope
	}
	draft.Parents = append([]string(nil), draft.Parents...)
	safeRecipients := make([]RecipientPublic, len(recipients))
	for i, p := range recipients {
		if len(p.Public) != 1216 {
			return ProtectedMetadata{}, ErrEnvelope
		}
		safeRecipients[i] = RecipientPublic{Grant: p.Grant, Public: bytes.Clone(p.Public)}
	}
	aad, err := contentAAD(draft)
	if err != nil {
		return ProtectedMetadata{}, err
	}
	key := make([]byte, 32)
	defer clear(key)
	if _, err = rand.Read(key); err != nil {
		return ProtectedMetadata{}, ErrEnvelope
	}
	a, err := metaAEAD(key)
	if err != nil {
		return ProtectedMetadata{}, err
	}
	sealed := a.Seal(nil, nil, plain, aad)
	draft.BlobSHA = fingerprint(sealed)
	id, err := RevisionID(draft)
	if err != nil {
		return ProtectedMetadata{}, ErrEnvelope
	}
	event := Event{ID: id, Revision: draft}
	result := ProtectedMetadata{Event: copyEvent(event), Ciphertext: sealed, Envelopes: make([]RecipientEnvelope, 0, len(recipients))}
	seen := map[string]bool{}
	for _, p := range safeRecipients {
		r := p.Grant
		if ctx.Err() != nil || seen[r.Node] || !recipientValid(r) || len(p.Public) != 1216 || fingerprint(p.Public) != r.RecoveryFingerprint || authorize(ctx, copyEvent(event), r) != nil {
			return ProtectedMetadata{}, ErrEnvelope
		}
		seen[r.Node] = true
		pub, err := hpke.MLKEM768X25519().NewPublicKey(p.Public)
		if err != nil {
			return ProtectedMetadata{}, ErrEnvelope
		}
		wa, err := wrapAAD(event, r)
		if err != nil {
			return ProtectedMetadata{}, err
		}
		wrapped, err := hpke.Seal(pub, hpke.HKDFSHA256(), hpke.AES256GCM(), wa, key)
		if err != nil || len(wrapped) > 4096 {
			return ProtectedMetadata{}, ErrEnvelope
		}
		result.Envelopes = append(result.Envelopes, RecipientEnvelope{Grant: r, Wrapped: wrapped})
	}
	// Recheck every grant after the last expensive crypto operation.
	for _, r := range result.Envelopes {
		if ctx.Err() != nil || authorize(ctx, copyEvent(event), r.Grant) != nil {
			return ProtectedMetadata{}, ErrEnvelope
		}
	}
	return result, nil
}

// OpenMetadataRevision requires a separately signature-verified event and
// authoritative exact recipient grant; a valid envelope is not permission.
func OpenMetadataRevision(ctx context.Context, event Event, blob []byte, envelope RecipientEnvelope, expected Recipient, private hpke.PrivateKey, authorize AuthorizeEnvelope) (Metadata, error) {
	if !metadataKey(event.Revision.Key) {
		return Metadata{}, ErrEnvelope
	}
	plain, err := openLogicalPayload(ctx, event, blob, envelope, expected, private, authorize)
	if err != nil {
		return Metadata{}, err
	}
	defer clear(plain)
	m, err := DecodeMetadata(event.Revision.Key, plain)
	if err != nil {
		return Metadata{}, ErrEnvelope
	}
	return m, nil
}
func openLogicalPayload(ctx context.Context, event Event, blob []byte, envelope RecipientEnvelope, expected Recipient, private hpke.PrivateKey, authorize AuthorizeEnvelope) ([]byte, error) {
	if len(blob) > LogicalCipherLimit(event.Revision.Key) || len(envelope.Wrapped) > 4096 {
		return nil, ErrEnvelope
	}
	blob = bytes.Clone(blob)
	envelope.Wrapped = bytes.Clone(envelope.Wrapped)
	event = copyEvent(event)
	if ctx.Err() != nil || authorize == nil || envelope.Grant != expected || !recipientValid(expected) || private == nil || private.KEM().ID() != hpke.MLKEM768X25519().ID() || fingerprint(private.PublicKey().Bytes()) != expected.RecoveryFingerprint || len(blob) < 28 || len(blob) > LogicalCipherLimit(event.Revision.Key) || fingerprint(blob) != event.Revision.BlobSHA || len(envelope.Wrapped) < 1 || len(envelope.Wrapped) > 4096 || authorize(ctx, copyEvent(event), expected) != nil {
		return nil, ErrEnvelope
	}
	wa, err := wrapAAD(event, expected)
	if err != nil {
		return nil, err
	}
	key, err := hpke.Open(private, hpke.HKDFSHA256(), hpke.AES256GCM(), wa, envelope.Wrapped)
	if err != nil {
		return nil, ErrEnvelope
	}
	defer clear(key)
	a, err := metaAEAD(key)
	if err != nil {
		return nil, err
	}
	aad, err := contentAAD(event.Revision)
	if err != nil {
		return nil, err
	}
	plain, err := a.Open(nil, nil, blob, aad)
	if err != nil {
		return nil, ErrEnvelope
	}
	if ctx.Err() != nil || authorize(ctx, copyEvent(event), expected) != nil {
		clear(plain)
		return nil, ErrEnvelope
	}
	return plain, nil
}

func Fingerprint(b []byte) string { return fingerprint(b) }
