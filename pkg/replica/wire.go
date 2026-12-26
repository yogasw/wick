package replica

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"sort"
)

// LogicalWireRecipient is the authorized recipient's exact recovery grant
// plus digest of its private envelope, not the recovery private key.
type LogicalWireRecipient struct {
	Node                string `json:"node"`
	RecoveryFingerprint string `json:"recoveryFingerprint"`
	GrantEpoch          uint64 `json:"grantEpoch"`
	EnvelopeSHA256      string `json:"envelopeSHA256"`
	EnvelopeBytes       int    `json:"envelopeBytes"`
}
type LogicalPublication struct {
	GraphID     string                 `json:"graphId"`
	Revision    Revision               `json:"revision"`
	RevisionID  string                 `json:"revisionId"`
	CipherBytes int                    `json:"cipherBytes"`
	Recipients  []LogicalWireRecipient `json:"recipients"`
}
type LogicalReceipt struct {
	Body      string `json:"body"`
	Signature string `json:"signature"`
}
type LogicalDelivery struct {
	Cursor         uint64               `json:"cursor"`
	GraphID        string               `json:"graphId"`
	Revision       Revision             `json:"revision"`
	RevisionID     string               `json:"revisionId"`
	ManifestSHA256 string               `json:"manifestSHA256"`
	CipherBytes    int                  `json:"cipherBytes"`
	Recipient      LogicalWireRecipient `json:"recipient"`
	Receipt        LogicalReceipt       `json:"receipt"`
}
type OutgoingLogical struct {
	Manifest  string
	Content   []byte
	Envelopes [][]byte
}

const receiptDomain = "wick/logical-delivery-receipt/v1\x00"
const wireMaxEnvelope = 4096

func validWireRecipient(r LogicalWireRecipient, deleted bool) bool {
	if !recipientValid(Recipient{Node: r.Node, RecoveryFingerprint: r.RecoveryFingerprint, GrantEpoch: r.GrantEpoch}) || r.GrantEpoch > (1<<53)-1 {
		return false
	}
	if deleted {
		return r.EnvelopeBytes == 0 && r.EnvelopeSHA256 == ""
	}
	return r.EnvelopeBytes > 0 && r.EnvelopeBytes <= wireMaxEnvelope && digest(r.EnvelopeSHA256)
}
func wireR(r Revision) Revision {
	if len(r.Parents) == 0 {
		r.Parents = nil
	}
	return r
}
func validWireRevision(r Revision) bool { return r.Seq <= 1<<53-1 && r.Epoch <= 1<<53-1 }

// PrepareLogicalPublication packages existing sealed metadata and exact
// per-recipient envelopes. Tombstones are prepared separately with grants;
// caller must persist exact outgoing bytes in its durable outbox before send.
func PrepareLogicalPublication(graph string, p ProtectedMetadata) (OutgoingLogical, error) {
	if p.Event.Revision.Deleted || len(p.Ciphertext) < 28 || len(p.Ciphertext) > LogicalCipherLimit(p.Event.Revision.Key) || fingerprint(p.Ciphertext) != p.Event.Revision.BlobSHA {
		return OutgoingLogical{}, ErrEnvelope
	}
	return packPublication(graph, p.Event, p.Ciphertext, p.Envelopes)
}
func PrepareLogicalTombstone(graph string, event Event, recipients []Recipient) (OutgoingLogical, error) {
	if !event.Revision.Deleted {
		return OutgoingLogical{}, ErrEnvelope
	}
	envs := make([]RecipientEnvelope, len(recipients))
	for i, r := range recipients {
		envs[i].Grant = r
	}
	return packPublication(graph, event, nil, envs)
}
func packPublication(graph string, event Event, blob []byte, envs []RecipientEnvelope) (OutgoingLogical, error) {
	id, err := RevisionID(event.Revision)
	if err != nil || id != event.ID || !digest(graph) || !validWireRevision(event.Revision) || len(envs) < 1 || len(envs) > 32 {
		return OutgoingLogical{}, ErrEnvelope
	}
	ordered := append([]RecipientEnvelope(nil), envs...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Grant.Node < ordered[j].Grant.Node })
	p := LogicalPublication{GraphID: graph, Revision: wireR(event.Revision), RevisionID: event.ID, CipherBytes: len(blob), Recipients: make([]LogicalWireRecipient, 0, len(envs))}
	out := OutgoingLogical{Content: bytes.Clone(blob), Envelopes: make([][]byte, 0, len(envs))}
	for i, e := range ordered {
		r := LogicalWireRecipient{Node: e.Grant.Node, RecoveryFingerprint: e.Grant.RecoveryFingerprint, GrantEpoch: e.Grant.GrantEpoch, EnvelopeBytes: len(e.Wrapped)}
		if !event.Revision.Deleted {
			r.EnvelopeSHA256 = fingerprint(e.Wrapped)
		}
		if !validWireRecipient(r, event.Revision.Deleted) || (i > 0 && ordered[i-1].Grant.Node == r.Node) {
			return OutgoingLogical{}, ErrEnvelope
		}
		p.Recipients = append(p.Recipients, r)
		out.Envelopes = append(out.Envelopes, bytes.Clone(e.Wrapped))
	}
	raw, err := json.Marshal(p)
	if err != nil || len(raw) > 32768 {
		return OutgoingLogical{}, ErrEnvelope
	}
	out.Manifest = string(raw)
	return out, nil
}

// VerifyLogicalDelivery authenticates the exact receipt against the pinned
// authority key and independently authorized recipient. The receiver must
// separately verify current policy and never infer authorization from this
// receipt alone. Duplicates may be applied idempotently to the local ledger.
func VerifyLogicalDelivery(d LogicalDelivery, graph, workspace string, expected Recipient, pub *ecdsa.PublicKey) error {
	rev, err := RevisionID(d.Revision)
	if err != nil || !validWireRevision(d.Revision) || rev != d.RevisionID || d.GraphID != graph || d.Revision.Workspace != workspace || !digest(graph) || !digest(d.ManifestSHA256) || d.Cursor < 1 || d.Cursor > 4096 || !validWireRecipient(d.Recipient, d.Revision.Deleted) || d.Recipient.Node != expected.Node || d.Recipient.RecoveryFingerprint != expected.RecoveryFingerprint || d.Recipient.GrantEpoch != expected.GrantEpoch || pub == nil || pub.Curve != elliptic.P256() || pub.X == nil || pub.Y == nil || !pub.Curve.IsOnCurve(pub.X, pub.Y) {
		return ErrEnvelope
	}
	if d.Revision.Deleted {
		if d.CipherBytes != 0 {
			return ErrEnvelope
		}
	} else if d.CipherBytes < 1 || d.CipherBytes > LogicalCipherLimit(d.Revision.Key) {
		return ErrEnvelope
	}
	body, err := json.Marshal([]any{"wick-logical-delivery-v1", d.ManifestSHA256, d.RevisionID, d.GraphID, workspace, d.Revision.Actor, d.Recipient.Node, d.Recipient.RecoveryFingerprint, d.Recipient.GrantEpoch, d.Recipient.EnvelopeSHA256, d.Revision.BlobSHA, d.CipherBytes, d.Recipient.EnvelopeBytes, d.Cursor})
	if err != nil || d.Receipt.Body != string(body) {
		return ErrEnvelope
	}
	sig, err := base64.RawURLEncoding.Strict().DecodeString(d.Receipt.Signature)
	if err != nil || len(sig) != 64 || base64.RawURLEncoding.EncodeToString(sig) != d.Receipt.Signature {
		return ErrEnvelope
	}
	h := sha256.Sum256(append([]byte(receiptDomain), body...))
	if !ecdsa.Verify(pub, h[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		return ErrEnvelope
	}
	return nil
}
func VerifyLogicalDownload(d LogicalDelivery, body, wrapped []byte) error {
	if len(body) != d.CipherBytes || len(body) > LogicalCipherLimit(d.Revision.Key) || len(wrapped) != d.Recipient.EnvelopeBytes {
		return ErrEnvelope
	}
	if d.Revision.Deleted {
		if len(body) != 0 || len(wrapped) != 0 {
			return ErrEnvelope
		}
		return nil
	}
	if fingerprint(body) != d.Revision.BlobSHA || fingerprint(wrapped) != d.Recipient.EnvelopeSHA256 {
		return ErrEnvelope
	}
	return nil
}

// ValidateOutgoingLogical checks exact persisted wire data before network I/O.
func ValidateOutgoingLogical(out OutgoingLogical, graph, workspace, actor string) (LogicalPublication, error) {
	if len(out.Manifest) < 1 || len(out.Manifest) > 32768 || len(out.Content) > MaxDefinitionCipher || len(out.Envelopes) < 1 || len(out.Envelopes) > 32 {
		return LogicalPublication{}, ErrEnvelope
	}
	var p LogicalPublication
	if json.Unmarshal([]byte(out.Manifest), &p) != nil {
		return LogicalPublication{}, ErrEnvelope
	}
	raw, err := json.Marshal(p)
	rid, rerr := RevisionID(p.Revision)
	if err != nil || rerr != nil || string(raw) != out.Manifest || rid != p.RevisionID || !validWireRevision(p.Revision) || (len(p.Revision.Parents) == 0 && p.Revision.Parents != nil) || p.GraphID != graph || !digest(graph) || p.Revision.Workspace != workspace || p.Revision.Actor != actor || len(p.Recipients) != len(out.Envelopes) || p.CipherBytes != len(out.Content) {
		return LogicalPublication{}, ErrEnvelope
	}
	if p.Revision.Deleted {
		if len(out.Content) != 0 {
			return LogicalPublication{}, ErrEnvelope
		}
	} else if len(out.Content) < 28 || len(out.Content) > LogicalCipherLimit(p.Revision.Key) || fingerprint(out.Content) != p.Revision.BlobSHA {
		return LogicalPublication{}, ErrEnvelope
	}
	for i, r := range p.Recipients {
		if !validWireRecipient(r, p.Revision.Deleted) || r.EnvelopeBytes != len(out.Envelopes[i]) || (i > 0 && p.Recipients[i-1].Node >= r.Node) || (!p.Revision.Deleted && fingerprint(out.Envelopes[i]) != r.EnvelopeSHA256) {
			return LogicalPublication{}, ErrEnvelope
		}
	}
	return p, nil
}
