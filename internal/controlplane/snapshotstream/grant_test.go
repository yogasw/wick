package snapshotstream

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"testing"
	"time"
)

func TestDecodeApprovedRejectsSubstitutedCiphertextAndStaleGrant(t *testing.T) {
	key, err := NewKeyset()
	if err != nil {
		t.Fatal(err)
	}
	codec, err := New(key, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	authority, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	// TMPDIR need not be a memory filesystem (for example, on Kilo).
	// Keep the real restore precondition in this positive-path test.
	root := t.TempDir()
	if checkTransferScratch(root) != nil {
		root = "/dev/shm"
	}
	if checkTransferScratch(root) != nil {
		t.Skip("verified tmpfs required for approved restore")
	}
	stage, err := os.MkdirTemp(root, "wick-approved-restore-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(stage) })
	ctx := context.Background()
	now := time.Unix(1797500000, 0)
	data := bytes.Repeat([]byte{7}, 12000)
	scope := Scope{Workspace: "lab", Dataset: "all", Sender: "a", Receiver: "b", SnapshotID: "s-7", KeyID: "key-2", PlainBytes: int64(len(data))}
	policy := DecodePolicy{Workspace: "lab", Dataset: "all", Sender: "a", Receiver: "b", KeyID: "key-2", MinGeneration: 7, MinKeyEpoch: 2}
	var ct, alternate bytes.Buffer
	if err := codec.Seal(ctx, &ct, bytes.NewReader(data), scope); err != nil {
		t.Fatal(err)
	}
	if err := codec.Seal(ctx, &alternate, bytes.NewReader(data), scope); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(ct.Bytes())
	grant := StreamGrant{Format: Format, Scope: scope, Generation: 7, ExpectedGeneration: 6, KeyEpoch: 2, CipherBytes: int64(ct.Len()), CipherSHA256: hex.EncodeToString(digest[:]), IssuedAt: now.Unix(), ExpiresAt: now.Add(time.Minute).Unix()}
	grant.StorageRef = ImmutableStorageRef(grant)
	sig, err := SignGrant(authority, grant)
	if err != nil {
		t.Fatal(err)
	}
	if path, err := codec.DecodeApprovedToStaging(ctx, now, stage, &authority.PublicKey, policy, bytes.NewReader(alternate.Bytes()), grant, sig); err == nil || path != "" {
		t.Fatal("another authenticated stream replaced the exact signed ciphertext")
	}
	if files, err := os.ReadDir(stage); err != nil || len(files) != 0 {
		t.Fatal("failed digest verification left plaintext behind")
	}
	path, err := codec.DecodeApprovedToStaging(ctx, now, stage, &authority.PublicKey, policy, bytes.NewReader(ct.Bytes()), grant, sig)
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(path)
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatal("verified staging is not the expected payload")
	}
	policy.MinGeneration = 8
	if _, err := codec.DecodeApprovedToStaging(ctx, now, stage, &authority.PublicKey, policy, bytes.NewReader(ct.Bytes()), grant, sig); err == nil {
		t.Fatal("a stale signed grant passed the receiver's replay floor")
	}
}
