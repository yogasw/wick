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
	"os"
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

func buildChunkManifest(ctx context.Context, intent BaselineIntent, src io.Reader, size int64, digest string) (ChunkManifest, error) {
	s := intent.Scope
	m := ChunkManifest{Format: Format, Workspace: s.Workspace, Sender: s.Sender, Receiver: s.Receiver, Dataset: s.Dataset, SnapshotID: s.SnapshotID, KeyID: s.KeyID, KeyEpoch: intent.KeyEpoch, Generation: intent.Generation, PlainBytes: s.PlainBytes, CipherBytes: size, CipherSHA256: digest}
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
	if !validBaseline(intent) || authorize == nil || transport == nil || key == nil || now == nil {
		return nil, errors.New("invalid chunk delivery dependencies")
	}
	if _, err := baselineDir(path); err != nil {
		return nil, err
	}
	check := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return authorize(ctx, intent)
	}
	if err := check(); err != nil {
		return nil, err
	}
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0600 {
		return nil, errors.New("invalid chunk spool")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fst, err := f.Stat()
	if err != nil || !os.SameFile(st, fst) {
		return nil, errors.New("spool changed during open")
	}
	header := make([]byte, baselineHeaderBytes)
	if _, err := io.ReadFull(f, header); err != nil {
		return nil, err
	}
	var saved baselineHeader
	if err := json.Unmarshal(bytes.TrimRight(header, "\x00"), &saved); err != nil {
		return nil, err
	}
	om := saved.Manifest
	if saved.Intent != intent || om.Scope != intent.Scope || om.Format != Format || om.StorageRef != "" || om.CipherBytes <= intent.Scope.PlainBytes || om.CipherBytes > ciphertextBudget(intent.Scope.PlainBytes) || fst.Size() != baselineHeaderBytes+om.CipherBytes {
		return nil, errors.New("invalid chunk spool manifest")
	}
	src := io.NewSectionReader(f, baselineHeaderBytes, om.CipherBytes)
	m, err := buildChunkManifest(ctx, intent, src, om.CipherBytes, om.Digest)
	if err != nil {
		return nil, err
	}
	digest, err := chunkManifestDigest(m)
	if err != nil {
		return nil, err
	}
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
		if _, err := src.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		buf := make([]byte, ChunkBytes)
		defer clear(buf)
		left := m.CipherBytes
		for i, expected := range m.ChunkSHA256s {
			if err := check(); err != nil {
				return nil, err
			}
			count := min(int64(len(buf)), left)
			body := buf[:count]
			if _, err := io.ReadFull(cancelReader{ctx, src}, body); err != nil {
				return nil, err
			}
			sum := sha256.Sum256(body)
			if hex.EncodeToString(sum[:]) != expected {
				return nil, errors.New("chunk changed after manifest creation")
			}
			if err := transport.Ensure(ctx, m, digest, i, body); err != nil {
				return nil, err
			}
			left -= count
		}
		if err := check(); err != nil {
			return nil, err
		}
		receipt, err = transport.Commit(ctx, m, digest)
		if err != nil {
			return nil, err
		}
	}
	if err := verifyChunkReceipt(now(), key, m, digest, receipt); err != nil {
		return nil, err
	}
	if err := check(); err != nil {
		return nil, err
	}
	return receipt, nil
}
