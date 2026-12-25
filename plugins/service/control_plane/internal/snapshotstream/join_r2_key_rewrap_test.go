package snapshotstream

import (
	"bytes"
	"context"
	"crypto/hpke"
	"os"
	"testing"
)

// Proves that the existing immutable snapshot ciphertext can be opened by a
// different approved recovery recipient without resealing or reuploading it.
// This exercises crypto primitives only; it is not a cross-device grant,
// authorization, transport, database import or production rollout test.
func TestJoinR2ExistingCiphertextRewrap(t *testing.T) {
	source, err := hpke.MLKEM768X25519().GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	target, err := hpke.MLKEM768X25519().GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewKeyset()
	if err != nil {
		t.Fatal(err)
	}
	old := ChunkKeyScope{Workspace: "lab", Dataset: "database", Sender: "source", Receiver: "source", KeyID: "snapshot-key", KeyEpoch: 1, RecoveryFingerprint: recoveryFingerprint(source.PublicKey())}
	oldScope, oldEnvelope, err := PrepareSnapshotRecoveryEnvelope(old, source.PublicKey().Bytes(), h)
	if err != nil {
		t.Fatal(err)
	}
	payload := []byte("synthetic backup before new device was enrolled")
	original := Scope{Workspace: old.Workspace, Sender: old.Sender, Receiver: old.Receiver, Dataset: old.Dataset, KeyID: old.KeyID, SnapshotID: "snapshot-1", PlainBytes: int64(len(payload))}
	codec, err := New(h, 1024)
	if err != nil {
		t.Fatal(err)
	}
	var ciphertext bytes.Buffer
	if err = codec.Seal(context.Background(), &ciphertext, bytes.NewReader(payload), original); err != nil {
		t.Fatal(err)
	}
	recovered, err := OpenSnapshotRecoveryEnvelope(oldScope, oldEnvelope, source)
	if err != nil {
		t.Fatal(err)
	}
	next := old
	next.Receiver = "recipient"
	next.RecoveryFingerprint = recoveryFingerprint(target.PublicKey())
	scope, wrapped, err := PrepareSnapshotRecoveryEnvelope(next, target.PublicKey().Bytes(), recovered)
	if err != nil {
		t.Fatal(err)
	}
	received, err := OpenSnapshotRecoveryEnvelope(scope, wrapped, target)
	if err != nil {
		t.Fatal(err)
	}
	restore, err := New(received, 1024)
	if err != nil {
		t.Fatal(err)
	}
	path, err := restore.DecodeToStaging(context.Background(), privateStaging(t), bytes.NewReader(ciphertext.Bytes()), original)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatal("original ciphertext did not restore exact fixture")
	}
	if _, err = OpenSnapshotRecoveryEnvelope(scope, wrapped, source); err == nil {
		t.Fatal("wrong recipient accepted")
	}
	if _, err = OpenSnapshotRecoveryEnvelope(oldScope, oldEnvelope, target); err == nil {
		t.Fatal("old recovery envelope granted new recipient")
	}
	rewritten := original
	rewritten.Receiver = next.Receiver
	if _, err = restore.DecodeToStaging(context.Background(), privateStaging(t), bytes.NewReader(ciphertext.Bytes()), rewritten); err == nil {
		t.Fatal("rewritten manifest scope accepted")
	}
}
