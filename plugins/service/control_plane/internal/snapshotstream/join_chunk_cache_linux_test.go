//go:build linux && !android

package snapshotstream

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"testing"
	"time"
)

func TestJoinCacheResumesAndHistoricalReceiptNeedsExactCurrentPermit(t *testing.T) {
	ctx := t.Context()
	handle, e := NewKeyset()
	if e != nil {
		t.Fatal(e)
	}
	data := bytes.Repeat([]byte("synthetic-r2-join"), 70000)
	codec, e := New(handle, int64(len(data)))
	if e != nil {
		t.Fatal(e)
	}
	intent := BaselineIntent{Scope: Scope{Workspace: "lab", Sender: "source", Receiver: "source", Dataset: "all", SnapshotID: "snap", KeyID: "key", PlainBytes: int64(len(data))}, Generation: 1, KeyEpoch: 1}
	var ciphertext bytes.Buffer
	if e = codec.Seal(ctx, &ciphertext, bytes.NewReader(data), intent.Scope); e != nil {
		t.Fatal(e)
	}
	sum := sha256.Sum256(ciphertext.Bytes())
	m, e := buildChunkManifest(ctx, intent, bytes.NewReader(ciphertext.Bytes()), int64(ciphertext.Len()), hex.EncodeToString(sum[:]))
	if e != nil {
		t.Fatal(e)
	}
	digest, e := chunkManifestDigest(m)
	if e != nil {
		t.Fatal(e)
	}
	dir := t.TempDir()
	if e = os.Chmod(dir, 0700); e != nil {
		t.Fatal(e)
	}
	cache, e := NewJoinChunkCache(dir, intent, m, digest)
	if e != nil {
		t.Fatal(e)
	}
	allowed := true
	authorize := func(context.Context) error {
		if !allowed {
			return errors.New("revoked")
		}
		return nil
	}
	opens := 0
	open := func(_ context.Context, r ImmutableChunkRequest) (io.ReadCloser, error) {
		opens++
		if !allowed {
			return nil, errors.New("revoked")
		}
		start := r.Index * ChunkBytes
		return io.NopCloser(bytes.NewReader(ciphertext.Bytes()[start : start+int(r.Bytes)])), nil
	}
	if created, e := cache.Step(ctx, 0, authorize, open); e != nil || !created {
		t.Fatal("first verified chunk unavailable", e)
	}
	// Reopen exact cache after interruption; first chunk is not fetched again.
	cache, e = NewJoinChunkCache(dir, intent, m, digest)
	if e != nil {
		t.Fatal(e)
	}
	if created, e := cache.Step(ctx, 0, authorize, open); e != nil || created || opens != 1 {
		t.Fatal("verified prefix not resumed", e)
	}
	countBefore, bytesBefore, missing, scanErr := cache.Scan(ctx)
	if scanErr != nil || countBefore != 1 || bytesBefore <= 0 || len(missing) != len(m.ChunkSHA256s)-1 || missing[0] != 1 {
		t.Fatal("verified prefix not distinguished from exact missing chunks", scanErr)
	}
	allowed = false
	if _, e = cache.Step(ctx, 1, authorize, open); e == nil {
		t.Fatal("revoked cache download continued")
	}
	allowed = true
	for i := 1; i < len(m.ChunkSHA256s); i++ {
		if _, e = cache.Step(ctx, i, authorize, open); e != nil {
			t.Fatal(e)
		}
	}
	count, n, e := cache.Progress(ctx)
	if e != nil || count != len(m.ChunkSHA256s) || n != m.CipherBytes || opens != count {
		t.Fatal("incorrect durable verified progress")
	}
	signer := baselineTestAuthority(t)
	fixture := &chunkFixture{key: signer, now: time.Now().Add(-time.Hour), done: map[int]string{}}
	for i, h := range m.ChunkSHA256s {
		fixture.done[i] = h
	}
	receipt, e := fixture.Commit(ctx, m, digest)
	if e != nil {
		t.Fatal(e)
	}
	raw, e := json.Marshal(receipt)
	if e != nil {
		t.Fatal(e)
	}
	receiptHash := sha256.Sum256(raw)
	receiptDigest := hex.EncodeToString(receiptHash[:])
	scratch := chunkRestoreScratch(t)
	req := ChunkRestoreRequest{Intent: intent, CipherDir: dir, PlainScratch: scratch}
	grant := func(c context.Context, _ ChunkRestoreRequest, d string) error {
		if d != digest {
			return errors.New("wrong manifest")
		}
		return authorize(c)
	}
	validate := func(_ context.Context, path string) error {
		b, e := os.ReadFile(path)
		if e != nil || !bytes.Equal(b, data) {
			return errors.New("incorrect decrypted data")
		}
		return nil
	}
	used := false
	consumer := func(_ context.Context, path, d string, recheck func() error) error {
		if d != digest || recheck() != nil {
			return errors.New("wrong permit")
		}
		used = true
		return nil
	}
	if e = codec.WithVerifiedChunkedRestore(ctx, req, m, receipt, &signer.PublicKey, time.Now, grant, cache.Open, validate, consumer); e == nil {
		t.Fatal("old receipt accepted without Join authorization")
	}
	if e = codec.WithVerifiedJoinChunkedRestore(ctx, req, m, receipt, &signer.PublicKey, time.Now, receiptDigest, grant, cache.Open, validate, consumer); e != nil || !used {
		t.Fatal("authorized historical restore rejected", e)
	}
	used = false
	allowed = false
	if e = codec.WithVerifiedJoinChunkedRestore(ctx, req, m, receipt, &signer.PublicKey, time.Now, receiptDigest, grant, cache.Open, validate, consumer); e == nil || used {
		t.Fatal("revoked restore accepted")
	}
	allowed = true
	if e = codec.WithVerifiedJoinChunkedRestore(ctx, req, m, receipt, &signer.PublicKey, time.Now, stringsRepeatA(), grant, cache.Open, validate, consumer); e == nil {
		t.Fatal("different receipt permit accepted")
	}
	if e = os.WriteFile(cache.path(0), bytes.Repeat([]byte{0}, ChunkBytes), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = cache.Step(ctx, 0, authorize, open); e == nil {
		t.Fatal("corrupted cache silently replaced")
	}
}
func stringsRepeatA() string {
	return "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
}
