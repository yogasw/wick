//go:build linux && !android

package main

import (
	"bytes"
	"crypto/hpke"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/yogasw/wick/internal/pqwrap"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/chunkwire"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
)

func TestPreparedPhysicalKeyUsesRealLocalPQEnvelope(t *testing.T) {
	state := t.TempDir()
	protector, err := pqwrap.Ensure(filepath.Join(t.TempDir(), "pq"))
	if err != nil {
		t.Fatal(err)
	}
	recovery, err := hpke.MLKEM768X25519().GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	scope := snapshotstream.ChunkKeyScope{Workspace: "lab", Dataset: "sqlite-db", Sender: "node", Receiver: "node", KeyID: "physical-" + provisioningHash([]byte("root")), KeyEpoch: 1, RecoveryFingerprint: provisioningHash(recovery.PublicKey().Bytes())}
	key := bytes.Repeat([]byte{0x73}, 32)
	defer clear(key)
	envelope, wire, err := snapshotstream.PrepareDeltaRecoveryEnvelope(scope, key, recovery.PublicKey().Bytes())
	if err != nil {
		t.Fatal(err)
	}
	local, err := snapshotstream.WrapDeltaKeyLocally(scope, key, protector)
	if err != nil {
		t.Fatal(err)
	}
	k := nativePhysicalKey{Format: physicalPreparedFormat, Envelope: nativePreparedEnvelope{Format: preparedBaselineEnvelopeFormat, Intent: chunkwire.KeyEnvelopeIntent{Action: chunkwire.StoreKeyEnvelope, Workspace: scope.Workspace, ActorNode: scope.Sender, Purpose: "delta", Dataset: scope.Dataset, Sender: scope.Sender, Receiver: scope.Receiver, KeyID: scope.KeyID, KeyEpoch: scope.KeyEpoch, RecoveryFingerprint: scope.RecoveryFingerprint, EnvelopeSHA256: envelope.EnvelopeSHA256}, Ciphertext: wire}, LocalWrapped: local}
	if len(local) != 71 || len(wire) != 1168 {
		t.Fatalf("actual local/recipient layouts changed: %d/%d", len(local), len(wire))
	}
	if err := authenticatePhysicalKey(k, protector, recovery); err != nil {
		t.Fatal("fresh key authentication failed", err)
	}
	path := filepath.Join(state, physicalPreparedFile)
	write := func(k nativePhysicalKey) {
		t.Helper()
		raw, err := json.Marshal(k)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(k)
	if got, err := readPhysicalKey(state, scope.Workspace, scope.Sender, protector, recovery); err != nil || !bytes.Equal(got.LocalWrapped, local) || !bytes.Equal(got.Envelope.Ciphertext, wire) {
		t.Fatal("retained real key not accepted", err)
	}
	// Both envelopes may be individually valid but must wrap the same key.
	other, err := snapshotstream.WrapDeltaKeyLocally(scope, bytes.Repeat([]byte{0x42}, 32), protector)
	if err != nil {
		t.Fatal(err)
	}
	bad := k
	bad.LocalWrapped = other
	write(bad)
	if _, err = readPhysicalKey(state, scope.Workspace, scope.Sender, protector, recovery); err == nil {
		t.Fatal("valid but mismatched local key accepted")
	}
	bad = k
	bad.LocalWrapped = bytes.Clone(local)
	bad.LocalWrapped[len(local)-1] ^= 1
	write(bad)
	if _, err = readPhysicalKey(state, scope.Workspace, scope.Sender, protector, recovery); err == nil {
		t.Fatal("tampered ciphertext accepted")
	}
	bad = k
	bad.LocalWrapped = local[:len(local)-1]
	write(bad)
	if _, err = readPhysicalKey(state, scope.Workspace, scope.Sender, protector, recovery); err == nil {
		t.Fatal("truncated ciphertext accepted")
	}
	write(k)
	otherRecovery, err := hpke.MLKEM768X25519().GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = readPhysicalKey(state, scope.Workspace, scope.Sender, protector, otherRecovery); err == nil {
		t.Fatal("wrong recipient accepted")
	}
}
