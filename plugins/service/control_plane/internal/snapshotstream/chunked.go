package snapshotstream

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"time"
)

const ChunkBytes = 1024 * 1024
const chunkProviderHardLimit = 512 * ChunkBytes
const chunkManifestLimit = 40 * 1024
const chunkReceiptDomain = "wick/snapshot-chunk-receipt/v1\x00"

type ChunkManifest struct {
	Format       string   `json:"format"`
	Workspace    string   `json:"workspace"`
	Sender       string   `json:"sender"`
	Receiver     string   `json:"receiver"`
	Dataset      string   `json:"dataset"`
	SnapshotID   string   `json:"snapshotId"`
	KeyID        string   `json:"keyId"`
	KeyEpoch     uint32   `json:"keyEpoch"`
	Generation   uint64   `json:"generation"`
	PlainBytes   int64    `json:"plainBytes"`
	CipherBytes  int64    `json:"cipherBytes"`
	CipherSHA256 string   `json:"cipherSHA256"`
	ChunkSHA256s []string `json:"chunkSHA256s"`
	GraphID      string   `json:"graphId,omitempty"`
	PolicyEpoch  uint64   `json:"policyEpoch,omitempty"`
}

// ChunkReceipt is deliberately not a StreamGrant: the chunk destination
// doesn't contain a single immutable stream object.
type ChunkReceipt struct {
	Claims    []json.RawMessage `json:"claims"`
	Signature []byte            `json:"signature"`
}

type ChunkTransport interface {
	// Lookup may return nil only for authenticated authoritative absence.
	Lookup(context.Context, ChunkManifest, string) (*ChunkReceipt, error)
	Begin(context.Context, ChunkManifest, string) error
	// Ensure verifies/promotes one immutable chunk or reconciles verified
	// progress already present. It must not report a publication receipt.
	Ensure(context.Context, ChunkManifest, string, int, []byte) error
	Commit(context.Context, ChunkManifest, string) (*ChunkReceipt, error)
}

// Optional negotiated batching never changes the durable chunk layout.
type chunkBatchTransport interface {
	PreferredBatch(ChunkManifest, string, int) int
	EnsureBatch(context.Context, ChunkManifest, string, int, int, []byte) error
}

func buildChunkManifest(ctx context.Context, intent BaselineIntent, src io.Reader, size int64, digest string) (ChunkManifest, error) {
	s := intent.Scope
	m := ChunkManifest{Format: Format, Workspace: s.Workspace, Sender: s.Sender, Receiver: s.Receiver, Dataset: s.Dataset, SnapshotID: s.SnapshotID, KeyID: s.KeyID, KeyEpoch: intent.KeyEpoch, Generation: intent.Generation, PlainBytes: s.PlainBytes, CipherBytes: size, CipherSHA256: digest, GraphID: intent.GraphID, PolicyEpoch: intent.PolicyEpoch}
	if !validBaseline(intent) || size <= s.PlainBytes || size > ciphertextBudget(s.PlainBytes) || size > chunkProviderHardLimit {
		return ChunkManifest{}, errors.New("invalid chunk manifest")
	}
	for _, v := range []string{s.Workspace, s.Sender, s.Receiver, s.Dataset, s.SnapshotID, s.KeyID} {
		if !component.MatchString(v) {
			return ChunkManifest{}, errors.New("invalid chunk scope")
		}
	}
	h := sha256.New()
	buf := make([]byte, ChunkBytes)
	defer clear(buf)
	for left := size; left > 0; {
		count := min(int64(len(buf)), left)
		data := buf[:count]
		if _, err := io.ReadFull(cancelReader{ctx, src}, data); err != nil {
			return ChunkManifest{}, err
		}
		h.Write(data)
		sum := sha256.Sum256(data)
		m.ChunkSHA256s = append(m.ChunkSHA256s, hex.EncodeToString(sum[:]))
		left -= count
	}
	if hex.EncodeToString(h.Sum(nil)) != digest {
		return ChunkManifest{}, errors.New("chunk manifest source digest mismatch")
	}
	return m, nil
}

func chunkManifestDigest(m ChunkManifest) (string, error) {
	b, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	if len(b) > chunkManifestLimit {
		return "", errors.New("chunk manifest exceeds provider budget")
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func verifyChunkReceipt(now time.Time, key *ecdsa.PublicKey, m ChunkManifest, digest string, receipt *ChunkReceipt) error {
	bad := errors.New("invalid chunk receipt")
	if key == nil || key.Curve != elliptic.P256() || key.X == nil || key.Y == nil || !elliptic.P256().IsOnCurve(key.X, key.Y) || receipt == nil || len(receipt.Claims) != 16 || len(receipt.Signature) == 0 || len(receipt.Signature) > 80 {
		return bad
	}
	var issued, expires int64
	if json.Unmarshal(receipt.Claims[14], &issued) != nil || json.Unmarshal(receipt.Claims[15], &expires) != nil || issued <= 0 || expires <= issued || expires-issued > 900 || now.Unix() < issued || now.Unix() >= expires {
		return bad
	}
	claims := []any{"wick-chunk-receipt-v1", digest, m.Workspace, m.Dataset, m.Sender, m.Receiver, m.SnapshotID, m.KeyID, m.KeyEpoch, m.Generation, m.Generation - 1, m.PlainBytes, m.CipherBytes, m.CipherSHA256, issued, expires}
	canonical, err := json.Marshal(claims)
	if err != nil {
		return bad
	}
	given, err := json.Marshal(receipt.Claims)
	if err != nil || !bytes.Equal(given, canonical) {
		return bad
	}
	hash := sha256.Sum256(append([]byte(chunkReceiptDomain), canonical...))
	if !ecdsa.VerifyASN1(key, hash[:], receipt.Signature) {
		return bad
	}
	return nil
}

// SendChunkedBaseline retains the existing sealed spool on every outcome.
// The caller must independently authorize scope, serialize it and checkpoint
// the verified receipt durably before deleting the ciphertext spool.
func SendChunkedBaseline(ctx context.Context, path string, intent BaselineIntent, authorize func(context.Context, BaselineIntent) error, transport ChunkTransport, key *ecdsa.PublicKey, now func() time.Time) (*ChunkReceipt, error) {
	return sendChunkedBaseline(ctx, path, intent, authorize, transport, key, now, nil)
}

// StagedBaselineWindow is accepted only by the private staged source caller,
// which independently verifies the current exact owner approval and durable
// staged membership. This does not authorize recipient reads, renew a receipt
// or allow a historical ordinary baseline acknowledgement.
type StagedBaselineWindow struct {
	OperationID         string
	IssuedAt, ExpiresAt int64
}

const StagedBaselineWindowMaxSeconds = 21600

func (w StagedBaselineWindow) valid(intent BaselineIntent, now time.Time) bool {
	s := intent.Scope
	return validChunkDigest(w.OperationID) && s.SnapshotID == "rb-"+w.OperationID && s.KeyID == "rb-data-"+w.OperationID &&
		s.Sender == s.Receiver && s.Dataset == "all" && intent.Generation == 1 && validChunkDigest(intent.GraphID) &&
		intent.PolicyEpoch > 0 && w.IssuedAt > 0 && w.IssuedAt <= now.Unix() && w.ExpiresAt > now.Unix() &&
		w.ExpiresAt-w.IssuedAt <= StagedBaselineWindowMaxSeconds
}
func sendChunkedBaseline(ctx context.Context, path string, intent BaselineIntent, authorize func(context.Context, BaselineIntent) error, transport ChunkTransport, key *ecdsa.PublicKey, now func() time.Time, staged *StagedBaselineWindow) (*ChunkReceipt, error) {
	if !validBaseline(intent) || authorize == nil || transport == nil || key == nil || now == nil {
		return nil, errors.New("invalid chunk delivery dependencies")
	}
	check := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if staged != nil && !staged.valid(intent, now()) {
			return errors.New("staged approval window unavailable")
		}
		return authorize(ctx, intent)
	}
	if err := check(); err != nil {
		return nil, err
	}
	spool, err := openVerifiedChunkSpool(ctx, path, intent)
	if err != nil {
		return nil, err
	}
	defer spool.file.Close()
	src, m, digest := spool.source, spool.manifest, spool.digest
	if err := check(); err != nil {
		return nil, err
	}
	receipt, err := transport.Lookup(ctx, m, digest)
	if err != nil {
		return nil, err
	}
	if receipt == nil {
		if err := check(); err != nil {
			return nil, err
		}
		if err := transport.Begin(ctx, m, digest); err != nil {
			return nil, err
		}
		prefix := 0
		if resumed, ok := transport.(interface {
			ResumeVerifiedPrefix(ChunkManifest, string) int
		}); ok {
			prefix = resumed.ResumeVerifiedPrefix(m, digest)
			if prefix < 0 || prefix > len(m.ChunkSHA256s) {
				return nil, errors.New("invalid authenticated chunk prefix")
			}
		}
		// The exact local spool was fully rehashed before Begin. Skip only
		// the independently authenticated monotonic verified prefix.
		offset := min(int64(prefix)*ChunkBytes, m.CipherBytes)
		if _, err := src.Seek(offset, io.SeekStart); err != nil {
			return nil, err
		}
		batch, _ := transport.(chunkBatchTransport)
		buf := make([]byte, ChunkBytes)
		defer func() { clear(buf) }()
		left := m.CipherBytes - offset
		for i := prefix; i < len(m.ChunkSHA256s); {
			if err := check(); err != nil {
				return nil, err
			}
			n := 1
			if batch != nil {
				n = batch.PreferredBatch(m, digest, i)
			}
			if n < 1 || n > 4 || i+n > len(m.ChunkSHA256s) {
				return nil, errors.New("invalid negotiated chunk batch")
			}
			required := n * ChunkBytes
			if len(buf) < required {
				clear(buf)
				buf = make([]byte, required)
			}
			count := min(int64(required), left)
			body := buf[:count]
			if _, err := io.ReadFull(cancelReader{ctx, src}, body); err != nil {
				return nil, err
			}
			for j := 0; j < n; j++ {
				from, to := j*ChunkBytes, min((j+1)*ChunkBytes, len(body))
				if from >= to {
					return nil, errors.New("invalid chunk batch length")
				}
				sum := sha256.Sum256(body[from:to])
				if hex.EncodeToString(sum[:]) != m.ChunkSHA256s[i+j] {
					return nil, errors.New("chunk changed after manifest creation")
				}
			}
			if n == 1 {
				if err := transport.Ensure(ctx, m, digest, i, body); err != nil {
					return nil, err
				}
			} else {
				if err := batch.EnsureBatch(ctx, m, digest, i, n, body); err != nil {
					return nil, err
				}
			}
			left -= count
			i += n
		}
		if err := check(); err != nil {
			return nil, err
		}
		receipt, err = transport.Commit(ctx, m, digest)
		if err != nil {
			return nil, err
		}
	}
	if staged == nil {
		if err := verifyChunkReceipt(now(), key, m, digest, receipt); err != nil {
			return nil, err
		}
	} else {
		// Original immutable generation-1 receipt is publication evidence, not
		// a live storage grant. Check issuance was within this exact current
		// approval window and verify the same signed receipt at issuance.
		var issued int64
		if receipt == nil || len(receipt.Claims) != 16 || json.Unmarshal(receipt.Claims[14], &issued) != nil || issued < staged.IssuedAt || issued > now().Unix() || issued >= staged.ExpiresAt {
			return nil, errors.New("invalid staged receipt issuance")
		}
		if err := verifyChunkReceipt(time.Unix(issued, 0), key, m, digest, receipt); err != nil {
			return nil, err
		}
	}
	if err := check(); err != nil {
		return nil, err
	}
	return receipt, nil
}

// SendChunkedBaselineWithRetry retries only an uncertain network outcome,
// never authorization, manifest, filesystem, integrity or receipt errors.
// Each attempt reopens the identical durable spool, checks the current
// owner policy, and begins with authenticated receipt/progress reconciliation.
func SendChunkedBaselineWithRetry(ctx context.Context, path string, intent BaselineIntent, authorize func(context.Context, BaselineIntent) error, transport ChunkTransport, key *ecdsa.PublicKey, now func() time.Time) (*ChunkReceipt, error) {
	return sendChunkedBaselineWithRetry(ctx, path, intent, authorize, transport, key, now, nil)
}

// SendStagedBaselineWithRetry reconciles only the exact retained staged
// source spool under live approval. The private proof-bound provider supplies
// the original historical receipt metadata if its acknowledgement was lost.
func SendStagedBaselineWithRetry(ctx context.Context, path string, intent BaselineIntent, authorize func(context.Context, BaselineIntent) error, transport ChunkTransport, key *ecdsa.PublicKey, now func() time.Time, window StagedBaselineWindow) (*ChunkReceipt, error) {
	return sendChunkedBaselineWithRetry(ctx, path, intent, authorize, transport, key, now, &window)
}
func sendChunkedBaselineWithRetry(ctx context.Context, path string, intent BaselineIntent, authorize func(context.Context, BaselineIntent) error, transport ChunkTransport, key *ecdsa.PublicKey, now func() time.Time, staged *StagedBaselineWindow) (*ChunkReceipt, error) {
	for attempt := 0; ; attempt++ {
		receipt, err := sendChunkedBaseline(ctx, path, intent, authorize, transport, key, now, staged)
		if err == nil || !errors.Is(err, errChunkDeliveryUncertain) || attempt >= 2 {
			return receipt, err
		}
		timer := time.NewTimer(time.Duration(2<<attempt) * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}
