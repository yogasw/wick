//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"crypto/hpke"
	"os"
	"path/filepath"
	"testing"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/chunkwire"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
)

func TestWorkspaceDeltaPublishReusesBytesAndMirrorOpens(t *testing.T) {
	publishedWorkspaceDelta = ""
	state := t.TempDir()
	dir, err := os.Open(state)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	ws, err := hpke.MLKEM768X25519().GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	pub := ws.PublicKey().Bytes()
	pubPath := filepath.Join(t.TempDir(), "workspace-recovery.pub")
	if err = os.WriteFile(pubPath, pub, 0o600); err != nil {
		t.Fatal(err)
	}
	a := rebaselineSourceAnchor{WorkspaceRecoveryPublicPath: pubPath, WorkspaceRecoveryFingerprint: provisioningHash(pub)}
	delta := chunkwire.KeyEnvelopeIntent{Workspace: "lab", Dataset: "sqlite-db", Sender: "src", Receiver: "src", Purpose: chunkwire.KeyEnvelopeDelta, KeyID: "dk", KeyEpoch: 1}
	key := bytes.Repeat([]byte{0x5a}, 32)
	unwraps := 0
	unwrap := func(context.Context) ([]byte, error) { unwraps++; return bytes.Clone(key), nil }
	var sent [][]byte
	var scopes []snapshotstream.KeyEnvelopeScope
	publish := func(_ context.Context, s snapshotstream.KeyEnvelopeScope, b []byte) (bool, error) {
		sent, scopes = append(sent, bytes.Clone(b)), append(scopes, s)
		return true, nil
	}
	if err = publishWorkspaceDeltaKey(context.Background(), dir, delta, a, unwrap, publish); err != nil {
		t.Fatal(err)
	}
	publishedWorkspaceDelta = "" // simulate a restart: the stored copy is reused, not rewrapped
	if err = publishWorkspaceDeltaKey(context.Background(), dir, delta, a, unwrap, publish); err != nil {
		t.Fatal(err)
	}
	if unwraps != 1 || len(sent) != 2 || !bytes.Equal(sent[0], sent[1]) || scopes[0].Purpose != chunkwire.KeyEnvelopeWorkspaceDelta {
		t.Fatalf("retry must send the same stored bytes: unwraps=%d sent=%d", unwraps, len(sent))
	}
	if err = publishWorkspaceDeltaKey(context.Background(), dir, delta, a, unwrap, publish); err != nil || len(sent) != 2 {
		t.Fatal("acknowledged epoch republished")
	}
	got, err := openMirrorDeltaKey(context.Background(), func(context.Context, snapshotstream.KeyEnvelopeScope) ([]byte, error) {
		return bytes.Clone(sent[0]), nil
	}, scopes[0], ws)
	if err != nil || !bytes.Equal(got, key) {
		t.Fatal("mirror could not open the delta key", err)
	}
	delta.KeyEpoch = 2 // rotation: new key epoch gets a new envelope
	if err = publishWorkspaceDeltaKey(context.Background(), dir, delta, a, unwrap, publish); err != nil || unwraps != 2 || scopes[2].KeyScope.KeyEpoch != 2 {
		t.Fatal("new epoch not wrapped", err)
	}
	bad := a
	bad.WorkspaceRecoveryFingerprint = provisioningHash([]byte("other"))
	delta.KeyEpoch = 3
	if err = publishWorkspaceDeltaKey(context.Background(), dir, delta, bad, unwrap, publish); err == nil {
		t.Fatal("unpinned workspace public key accepted")
	}
}
