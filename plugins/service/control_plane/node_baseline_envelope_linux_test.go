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
	if _, err = readPreparedBaselineEnvelope(state, "lab", "another-node"); err == nil {
		t.Fatal("cross-node scope accepted")
	}
	if publishNativeBaselineEnvelope(context.Background(), wrong, "lab", "node", nil, &second) == nil {
		t.Fatal("unapproved digest accepted")
	}
}
