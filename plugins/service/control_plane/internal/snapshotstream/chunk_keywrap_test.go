package snapshotstream

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/hpke"
	"os"
	"path/filepath"
	"testing"

	"github.com/yogasw/wick/internal/pqwrap"
)

func TestChunkDatasetKeyWrapRecoveryAndLocal(t *testing.T) {
	recipient, err := hpke.MLKEM768X25519().GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	other, err := hpke.MLKEM768X25519().GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	scope := ChunkKeyScope{Workspace: "workspace", Dataset: "database", Sender: "source", Receiver: "recovery", KeyID: "dataset-key", KeyEpoch: 1, RecoveryFingerprint: recoveryFingerprint(recipient.PublicKey())}
	h, err := NewKeyset()
	if err != nil {
		t.Fatal(err)
	}
	remote, err := WrapChunkKeyForRecipient(scope, recipient.PublicKey().Bytes(), h)
	if err != nil {
		t.Fatal(err)
	}
	if len(remote) < 1024 || len(remote) > maxChunkKeyEnvelope {
		t.Fatal("hybrid snapshot envelope outside private registry bounds")
	}
	localProtection, err := pqwrap.Ensure(filepath.Join(t.TempDir(), "pq"))
	if err != nil {
		t.Fatal(err)
	}
	wrongProtection, err := pqwrap.Ensure(filepath.Join(t.TempDir(), "pq"))
	if err != nil {
		t.Fatal(err)
	}
	local, err := WrapChunkKeyLocally(scope, h, localProtection)
	if err != nil {
		t.Fatal(err)
	}
	remoteHandle, err := OpenChunkKeyForRecipient(scope, remote, recipient)
	if err != nil {
		t.Fatal(err)
	}
	localHandle, err := OpenChunkKeyLocally(scope, local, localProtection)
	if err != nil {
		t.Fatal(err)
	}
	original, err := New(h, 1024)
	if err != nil {
		t.Fatal(err)
	}
	payload := []byte("synthetic SQLite backup fixture")
	manifestScope := Scope{Workspace: scope.Workspace, Sender: scope.Sender, Receiver: scope.Receiver, Dataset: scope.Dataset, KeyID: scope.KeyID, SnapshotID: "snapshot-1", PlainBytes: int64(len(payload))}
	var ciphertext bytes.Buffer
	if err := original.Seal(context.Background(), &ciphertext, bytes.NewReader(payload), manifestScope); err != nil {
		t.Fatal(err)
	}
	for name, handle := range map[string]*Codec{"recipient": func() *Codec {
		c, e := New(remoteHandle, 1024)
		if e != nil {
			t.Fatal(e)
		}
		return c
	}(), "local": func() *Codec {
		c, e := New(localHandle, 1024)
		if e != nil {
			t.Fatal(e)
		}
		return c
	}()} {
		t.Run(name, func(t *testing.T) {
			path, err := handle.DecodeToStaging(context.Background(), privateStaging(t), bytes.NewReader(ciphertext.Bytes()), manifestScope)
			if err != nil {
				t.Fatal(err)
			}
			defer os.Remove(path)
			got, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(got, payload) {
				t.Fatal("recovery decrypt did not match synthetic payload")
			}
		})
	}
	epoch := scope
	epoch.KeyEpoch++
	receiver := scope
	receiver.Receiver = "another-node"
	altered := bytes.Clone(remote)
	altered[len(altered)-1] ^= 1
	for name, f := range map[string]func() error{
		"unapproved-public":            func() error { _, e := WrapChunkKeyForRecipient(scope, other.PublicKey().Bytes(), h); return e },
		"wrong-private":                func() error { _, e := OpenChunkKeyForRecipient(scope, remote, other); return e },
		"wrong-epoch":                  func() error { _, e := OpenChunkKeyForRecipient(epoch, remote, recipient); return e },
		"wrong-recipient":              func() error { _, e := OpenChunkKeyForRecipient(receiver, remote, recipient); return e },
		"wrong-local-scope":            func() error { _, e := OpenChunkKeyLocally(epoch, local, localProtection); return e },
		"wrong-local-protector":        func() error { _, e := OpenChunkKeyLocally(scope, local, wrongProtection); return e },
		"unconfigured-local-protector": func() error { _, e := WrapChunkKeyLocally(scope, h, pqwrap.Protector{}); return e },
		"tampered-remote":              func() error { _, e := OpenChunkKeyForRecipient(scope, altered, recipient); return e },
		"remote-as-local":              func() error { _, e := OpenChunkKeyLocally(scope, remote, localProtection); return e },
		"local-as-remote":              func() error { _, e := OpenChunkKeyForRecipient(scope, local, recipient); return e },
	} {
		t.Run(name, func(t *testing.T) {
			if f() == nil {
				t.Fatal("unsafe envelope accepted")
			}
		})
	}
	classical, err := hpke.DHKEM(ecdh.X25519()).GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	classicalScope := scope
	classicalScope.RecoveryFingerprint = recoveryFingerprint(classical.PublicKey())
	if _, err = WrapChunkKeyForRecipient(classicalScope, classical.PublicKey().Bytes(), h); err == nil {
		t.Fatal("classical-only wrap accepted")
	}
	if _, err = OpenChunkKeyForRecipient(classicalScope, remote, classical); err == nil {
		t.Fatal("classical-only unwrap accepted")
	}
}

func TestSeparateDeltaKeyWrap(t *testing.T) {
	recipient, err := hpke.MLKEM768X25519().GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	scope := ChunkKeyScope{Workspace: "workspace", Dataset: "database", Sender: "source", Receiver: "recovery", KeyID: "delta", KeyEpoch: 4, RecoveryFingerprint: recoveryFingerprint(recipient.PublicKey())}
	protector, err := pqwrap.Ensure(filepath.Join(t.TempDir(), "pq"))
	if err != nil {
		t.Fatal(err)
	}
	delta := bytes.Repeat([]byte{0x73}, 32)
	defer clear(delta)
	local, err := WrapDeltaKeyLocally(scope, delta, protector)
	if err != nil {
		t.Fatal(err)
	}
	remote, err := WrapDeltaKeyForRecipient(scope, delta, recipient.PublicKey().Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if len(remote) < 1024 || len(remote) > maxChunkKeyEnvelope {
		t.Fatal("hybrid delta envelope outside private registry bounds")
	}
	got, err := OpenDeltaKeyLocally(scope, local, protector)
	if err != nil || !bytes.Equal(got, delta) {
		t.Fatal("local delta unwrap mismatch")
	}
	clear(got)
	got, err = OpenDeltaKeyForRecipient(scope, remote, recipient)
	if err != nil || !bytes.Equal(got, delta) {
		t.Fatal("recipient delta unwrap mismatch")
	}
	clear(got)
	h, err := NewKeyset()
	if err != nil {
		t.Fatal(err)
	}
	snapshotLocal, err := WrapChunkKeyLocally(scope, h, protector)
	if err != nil {
		t.Fatal(err)
	}
	snapshotRemote, err := WrapChunkKeyForRecipient(scope, recipient.PublicKey().Bytes(), h)
	if err != nil {
		t.Fatal(err)
	}
	changed := scope
	changed.KeyEpoch++
	for name, f := range map[string]func() error{
		"snapshot-as-delta-local":     func() error { _, e := OpenDeltaKeyLocally(scope, snapshotLocal, protector); return e },
		"snapshot-as-delta-recipient": func() error { _, e := OpenDeltaKeyForRecipient(scope, snapshotRemote, recipient); return e },
		"delta-as-snapshot-local":     func() error { _, e := OpenChunkKeyLocally(scope, local, protector); return e },
		"delta-as-snapshot-recipient": func() error { _, e := OpenChunkKeyForRecipient(scope, remote, recipient); return e },
		"wrong-epoch":                 func() error { _, e := OpenDeltaKeyForRecipient(changed, remote, recipient); return e },
		"wrong-length":                func() error { _, e := WrapDeltaKeyLocally(scope, delta[:31], protector); return e },
		"unconfigured-local":          func() error { _, e := WrapDeltaKeyLocally(scope, delta, pqwrap.Protector{}); return e },
	} {
		t.Run(name, func(t *testing.T) {
			if f() == nil {
				t.Fatal("cross-purpose or malformed envelope accepted")
			}
		})
	}
}
