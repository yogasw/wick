//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"crypto/hpke"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/chunkwire"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
)

func TestNativeEnvelopePrepareRetainsExactCiphertext(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(root, "state")
	if err := os.Mkdir(state, 0700); err != nil {
		t.Fatal(err)
	}
	dir, lock, err := nodeState(state)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	defer lock.Close()
	recovery, err := hpke.MLKEM768X25519().GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	pub := recovery.PublicKey().Bytes()
	fp := sha256.Sum256(pub)
	publicPath := filepath.Join(root, "recovery-public")
	if err = os.WriteFile(publicPath, pub, 0600); err != nil {
		t.Fatal(err)
	}
	o := nodeOptions{state: state, credential: filepath.Join(root, "credential"), recoveryPublic: publicPath, recoveryFingerprint: hex.EncodeToString(fp[:]), envelopeKeyID: "snapshot-key", envelopeEpoch: 1}
	var first, second bytes.Buffer
	wrong := o
	wrong.recoveryFingerprint = hex.EncodeToString(make([]byte, 32))
	if prepareNativeBaselineEnvelope(wrong, dir, "lab", "node", &first) == nil {
		t.Fatal("wrong fingerprint accepted")
	}
	if _, err = os.Stat(filepath.Join(state, preparedBaselineEnvelopeFile)); !os.IsNotExist(err) {
		t.Fatal("unexpected preparation")
	}
	if err = prepareNativeBaselineEnvelope(o, dir, "lab", "node", &first); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(state, preparedBaselineEnvelopeFile))
	if err != nil {
		t.Fatal(err)
	}
	if err = prepareNativeBaselineEnvelope(o, dir, "lab", "node", &second); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(filepath.Join(state, preparedBaselineEnvelopeFile))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) || !bytes.Equal(first.Bytes(), second.Bytes()) {
		t.Fatal("recovery key or ciphertext changed on retry")
	}
	var intent chunkwire.KeyEnvelopeIntent
	if json.Unmarshal(first.Bytes(), &intent) != nil || !intent.Valid() {
		t.Fatal("invalid public intent")
	}
	e, err := readPreparedBaselineEnvelope(state, "lab", "node")
	if err != nil {
		t.Fatal(err)
	}
	h, err := snapshotstream.OpenSnapshotRecoveryEnvelope(e.scope(), e.Ciphertext, recovery)
	if err != nil || h == nil {
		t.Fatal("hybrid recovery failed")
	}
	change := o
	change.envelopeEpoch = 2
	if prepareNativeBaselineEnvelope(change, dir, "lab", "node", &second) == nil {
		t.Fatal("replacement accepted")
	}
	// Rewrap the exact original keyset to the workspace custodian, while
	// preserving the source envelope and keeping a stable retained retry.
	custodian, err := hpke.MLKEM768X25519().GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	custPub, sourcePriv := filepath.Join(root, "workspace-public"), filepath.Join(root, "source-private")
	if err = os.WriteFile(custPub, custodian.PublicKey().Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	sourceBytes, err := recovery.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	defer clear(sourceBytes)
	if err = os.WriteFile(sourcePriv, sourceBytes, 0600); err != nil {
		t.Fatal(err)
	}
	escrow := o
	escrow.workspaceRecovery = true
	escrow.recoveryPublic = custPub
	custFp := sha256.Sum256(custodian.PublicKey().Bytes())
	escrow.recoveryFingerprint = hex.EncodeToString(custFp[:])
	escrow.sourceRecoveryPrivate = sourcePriv
	var ws1, ws2 bytes.Buffer
	if err = prepareNativeBaselineEnvelope(escrow, dir, "lab", "node", &ws1); err != nil {
		t.Fatal(err)
	}
	if err = prepareNativeBaselineEnvelope(escrow, dir, "lab", "node", &ws2); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(ws1.Bytes(), ws2.Bytes()) {
		t.Fatal("workspace envelope retry changed")
	}
	stored, err := readPreparedEnvelopeMode(state, "lab", "node", true)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Intent.Purpose != chunkwire.KeyEnvelopeWorkspace || stored.Intent.Receiver != chunkwire.KeyEnvelopeWorkspace {
		t.Fatal("workspace scope missing")
	}
	readIntent := stored.Intent
	readIntent.Action = chunkwire.ReadKeyEnvelope
	readIntent.ActorNode = chunkwire.KeyEnvelopeWorkspace
	if readIntent.Valid() {
		t.Fatal("workspace custodian accepted as device")
	}
	opened, err := snapshotstream.OpenChunkKeyForRecipient(stored.scope().KeyScope, stored.Ciphertext, custodian)
	if err != nil || opened == nil {
		t.Fatal("workspace rewrap rejected")
	}
	// Encrypt once using the original keyset; decrypt via the independently
	// wrapped workspace handle, proving both retained the same keyset.
	payload := []byte("synthetic existing snapshot before workspace custody")
	manifest := snapshotstream.Scope{Workspace: "lab", Sender: "node", Receiver: "node", Dataset: "all", KeyID: "snapshot-key", SnapshotID: "original", PlainBytes: int64(len(payload))}
	codec, err := snapshotstream.New(h, 1024)
	if err != nil {
		t.Fatal(err)
	}
	var oldCipher bytes.Buffer
	if err = codec.Seal(context.Background(), &oldCipher, bytes.NewReader(payload), manifest); err != nil {
		t.Fatal(err)
	}
	restore, err := snapshotstream.New(opened, 1024)
	if err != nil {
		t.Fatal(err)
	}
	scratch := filepath.Join(root, "restore")
	if err = os.Mkdir(scratch, 0700); err != nil {
		t.Fatal(err)
	}
	path, err := restore.DecodeToStaging(context.Background(), scratch, bytes.NewReader(oldCipher.Bytes()), manifest)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatal("workspace key did not open original ciphertext")
	}
	if _, err = snapshotstream.OpenChunkKeyForRecipient(stored.scope().KeyScope, stored.Ciphertext, recovery); err == nil {
		t.Fatal("source key accepted for workspace custody")
	}
	after, err = os.ReadFile(filepath.Join(state, preparedBaselineEnvelopeFile))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("source envelope overwritten")
	}
	if _, err = readPreparedBaselineEnvelope(state, "lab", "another-node"); err == nil {
		t.Fatal("cross-node scope accepted")
	}
	if publishNativeBaselineEnvelope(context.Background(), wrong, "lab", "node", nil, &second) == nil {
		t.Fatal("unapproved digest accepted")
	}
}
