//go:build linux && !android

package main

import (
	"bytes"
	"crypto/hpke"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
)

func workspaceTestKey(t *testing.T) (hpke.PrivateKey, []byte, string) {
	seed := make([]byte, 32)
	rand.Read(seed)
	k, e := hpke.MLKEM768X25519().NewPrivateKey(seed)
	if e != nil {
		t.Fatal(e)
	}
	h := sha256.Sum256(k.PublicKey().Bytes())
	return k, seed, hex.EncodeToString(h[:])
}

func TestReleasedWorkspaceKeyOpensOnlyForBoundRecipientAndRetainsNewestEpoch(t *testing.T) {
	ws, wsSeed, wsFP := workspaceTestKey(t)
	dev, _, devFP := workspaceTestKey(t)
	other, _, _ := workspaceTestKey(t)
	b := workspaceKeyBinding{"lab", "device-b", devFP, wsFP, 1}
	info, e := b.info()
	if e != nil {
		t.Fatal(e)
	}
	sealed, e := hpke.Seal(dev.PublicKey(), hpke.HKDFSHA256(), hpke.AES256GCM(), info, wsSeed)
	if e != nil {
		t.Fatal(e)
	}
	key, seed, e := openReleasedWorkspaceKey(sealed, dev, b)
	if e != nil || !bytes.Equal(seed, wsSeed) || !bytes.Equal(key.PublicKey().Bytes(), ws.PublicKey().Bytes()) {
		t.Fatalf("open failed: %v", e)
	}
	if _, _, e = openReleasedWorkspaceKey(sealed, other, b); e == nil {
		t.Fatal("other device opened the workspace key")
	}
	b2 := b
	b2.Epoch = 2
	if _, _, e = openReleasedWorkspaceKey(sealed, dev, b2); e == nil {
		t.Fatal("epoch binding ignored")
	}
	wrongPin := b
	_, _, wrongPin.WorkspaceRecoveryFingerprint = workspaceTestKey(t)
	wrongInfo, _ := wrongPin.info()
	resealed, _ := hpke.Seal(dev.PublicKey(), hpke.HKDFSHA256(), hpke.AES256GCM(), wrongInfo, wsSeed)
	if _, _, e = openReleasedWorkspaceKey(resealed, dev, wrongPin); e == nil {
		t.Fatal("seed accepted for a different pinned workspace key")
	}
	forgetWorkspaceKey()
	t.Cleanup(forgetWorkspaceKey)
	if e = cacheWorkspaceKey(2, wsFP, wsSeed); e != nil {
		t.Fatal(e)
	}
	if e = cacheWorkspaceKey(1, wsFP, wsSeed); e == nil {
		t.Fatal("older epoch replaced a newer workspace key")
	}
	got, epoch, e := workspaceRecoveryPrivate()
	if e != nil || epoch != 2 || !bytes.Equal(got.PublicKey().Bytes(), ws.PublicKey().Bytes()) {
		t.Fatalf("cached key mismatch: %v epoch=%d", e, epoch)
	}
	// Legacy at-rest file is deleted by the migration; nothing is written.
	dir := t.TempDir()
	if e = os.WriteFile(filepath.Join(dir, legacyWorkspaceKeyFile), []byte("{}"), 0600); e != nil {
		t.Fatal(e)
	}
	removeLegacyWorkspaceKeyFile(dir)
	if _, e = os.Stat(filepath.Join(dir, legacyWorkspaceKeyFile)); !os.IsNotExist(e) {
		t.Fatal("legacy workspace key file not removed")
	}
	forgetWorkspaceKey()
	if _, _, e = workspaceRecoveryPrivate(); e == nil {
		t.Fatal("key survived forget")
	}
}

func TestSharedWorkspaceKeyOpensOriginalWorkspaceEnvelopeWithoutRewrap(t *testing.T) {
	ws, wsSeed, wsFP := workspaceTestKey(t)
	forgetWorkspaceKey()
	t.Cleanup(forgetWorkspaceKey)
	if e := cacheWorkspaceKey(1, wsFP, wsSeed); e != nil {
		t.Fatal(e)
	}
	h, e := snapshotstream.NewKeyset()
	if e != nil {
		t.Fatal(e)
	}
	scope := snapshotstream.ChunkKeyScope{Workspace: "lab", Dataset: "all", Sender: "source-a", Receiver: workspaceRecoveryReceiver,
		KeyID: "rb-data-" + strings.Repeat("a", 64), KeyEpoch: 3, RecoveryFingerprint: wsFP}
	wrapped, e := snapshotstream.WrapChunkKeyForRecipient(scope, ws.PublicKey().Bytes(), h)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = openWithSharedWorkspaceKey("lab", "all", "source-a", scope.KeyID, 3, wsFP, wrapped); e != nil {
		t.Fatalf("shared key could not open the original workspace envelope: %v", e)
	}
	if _, e = openWithSharedWorkspaceKey("lab", "all", "source-a", scope.KeyID, 4, wsFP, wrapped); e == nil {
		t.Fatal("key epoch binding ignored")
	}
}
