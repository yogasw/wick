package snapshotstream

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type chunkFixture struct {
	key           *ecdsa.PrivateKey
	now           time.Time
	done          map[int]string
	receipt       *ChunkReceipt
	begin, writes int
	lost          bool
}

func (f *chunkFixture) Lookup(context.Context, ChunkManifest, string) (*ChunkReceipt, error) {
	return f.receipt, nil
}
func (f *chunkFixture) Begin(context.Context, ChunkManifest, string) error { f.begin++; return nil }
func (f *chunkFixture) Ensure(_ context.Context, m ChunkManifest, _ string, i int, b []byte) error {
	h := sha256.Sum256(b)
	d := hex.EncodeToString(h[:])
	if d != m.ChunkSHA256s[i] || len(b) > ChunkBytes {
		return errors.New("wrong bytes")
	}
	if old, ok := f.done[i]; ok {
		if old != d {
			return errors.New("wrong retry")
		}
		return nil
	}
	f.done[i] = d
	f.writes++
	return nil
}
func (f *chunkFixture) Commit(_ context.Context, m ChunkManifest, d string) (*ChunkReceipt, error) {
	if len(f.done) != len(m.ChunkSHA256s) {
		return nil, errors.New("incomplete")
	}
	claims := []any{"wick-chunk-receipt-v1", d, m.Workspace, m.Dataset, m.Sender, m.Receiver, m.SnapshotID, m.KeyID, m.KeyEpoch, m.Generation, m.Generation - 1, m.PlainBytes, m.CipherBytes, m.CipherSHA256, f.now.Unix(), f.now.Add(time.Minute).Unix()}
	b, err := json.Marshal(claims)
	if err != nil {
		return nil, err
	}
	hash := sha256.Sum256(append([]byte(chunkReceiptDomain), b...))
	sig, err := ecdsa.SignASN1(rand.Reader, f.key, hash[:])
	if err != nil {
		return nil, err
	}
	var raw []json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, err
	}
	f.receipt = &ChunkReceipt{Claims: raw, Signature: sig}
	if f.lost {
		f.lost = false
		return nil, errors.New("lost receipt")
	}
	return f.receipt, nil
}
func TestChunkBaselineDeliveryAndLostReceipt(t *testing.T) {
	ctx := context.Background()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := NewKeyset()
	if err != nil {
		t.Fatal(err)
	}
	codec, err := New(handle, 4*ChunkBytes)
	if err != nil {
		t.Fatal(err)
	}
	data := bytes.Repeat([]byte("synthetic"), 250000)
	intent := BaselineIntent{Scope: Scope{Workspace: "workspace", Sender: "sender", Receiver: "receiver", SnapshotID: "snapshot", Dataset: "dataset", KeyID: "key", PlainBytes: int64(len(data))}, Generation: 1, KeyEpoch: 1}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "baseline")
	if err := codec.PrepareBaseline(ctx, path, bytes.NewReader(data), intent); err != nil {
		t.Fatal(err)
	}
	f := &chunkFixture{key: key, now: time.Unix(2000000000, 0), done: map[int]string{}, lost: true}
	auth := func(context.Context, BaselineIntent) error { return nil }
	now := func() time.Time { return f.now }
	if _, err := SendChunkedBaseline(ctx, path, intent, auth, f, &key.PublicKey, now); err == nil {
		t.Fatal("lost receipt succeeded")
	}
	if f.writes < 2 || f.begin != 1 {
		t.Fatalf("unexpected transfer: %d chunks %d begin", f.writes, f.begin)
	}
	n := f.writes
	if _, err := SendChunkedBaseline(ctx, path, intent, auth, f, &key.PublicKey, now); err != nil {
		t.Fatal(err)
	}
	if f.writes != n || f.begin != 1 {
		t.Fatal("retry uploaded existing ciphertext")
	}
	// A fresh transfer stopped by revocation must not commit a receipt.
	f2 := &chunkFixture{key: key, now: f.now, done: map[int]string{}}
	revoke := func(context.Context, BaselineIntent) error {
		if f2.writes > 0 {
			return errors.New("revoked")
		}
		return nil
	}
	if _, err := SendChunkedBaseline(ctx, path, intent, revoke, f2, &key.PublicKey, now); err == nil || f2.receipt != nil || f2.writes != 1 {
		t.Fatalf("revoked delivery: %v, chunks %d", err, f2.writes)
	}
	if _, err := SendChunkedBaseline(ctx, path, intent, auth, f2, &key.PublicKey, now); err != nil || f2.writes != n {
		t.Fatalf("chunk reconciliation: %v, writes %d", err, f2.writes)
	}
	f.receipt.Claims[3] = json.RawMessage(`"other"`)
	if _, err := SendChunkedBaseline(ctx, path, intent, auth, f, &key.PublicKey, now); err == nil {
		t.Fatal("accepted altered receipt")
	}
	if f.writes != n {
		t.Fatal("invalid receipt triggered fallback")
	}
}
