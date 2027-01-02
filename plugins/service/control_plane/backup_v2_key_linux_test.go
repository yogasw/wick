//go:build linux && !android

package main

import (
	"crypto/hpke"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"golang.org/x/crypto/chacha20poly1305"
)

func testHPKEKey(t *testing.T) hpke.PrivateKey {
	t.Helper()
	seed := make([]byte, 32)
	_, _ = rand.Read(seed)
	k, e := hpke.MLKEM768X25519().NewPrivateKey(seed)
	if e != nil {
		t.Fatal(e)
	}
	return k
}

const testWorkspace = "ws-test-0001"

// Source node: local custody recovery key + pinned workspace public key
// (no KMS release in memory) → seals to both, opens with the subkey.
func TestBackupV2KeyLocalCustodyAndKMSRestore(t *testing.T) {
	recovery, workspace := testHPKEKey(t), testHPKEKey(t)
	noMemory := func() (hpke.PrivateKey, uint32, error) { return nil, 0, errWorkspaceKey }
	source := backupV2KeySources{
		local:           func() (hpke.PrivateKey, error) { return recovery, nil },
		workspace:       noMemory,
		workspacePublic: func() (hpke.PublicKey, error) { return workspace.PublicKey(), nil },
	}
	k, e := buildBackupV2Keyring(testWorkspace, source)
	if e != nil {
		t.Fatal(e)
	}
	if k.source != "local_custody_subkey+workspace_public" || len(k.slots) != 2 || k.slots[1].private != nil {
		t.Fatalf("unexpected keyring %q %d", k.source, len(k.slots))
	}
	obj, e := packBackupV2([]byte("payload"), k)
	if e != nil {
		t.Fatal(e)
	}
	// Fresh process / restart: the subkey is re-derived from the same custody key.
	again, e := buildBackupV2Keyring(testWorkspace, source)
	if e != nil {
		t.Fatal(e)
	}
	if got, e := unpackBackupV2(obj, again, 1<<20); e != nil || string(got) != "payload" {
		t.Fatalf("fresh keyring must open: %v %q", e, got)
	}
	// New server: only the KMS-released workspace key, no local custody.
	fresh, e := buildBackupV2Keyring(testWorkspace, backupV2KeySources{
		local:     func() (hpke.PrivateKey, error) { return nil, errors.New("no anchor") },
		workspace: func() (hpke.PrivateKey, uint32, error) { return workspace, 7, nil },
	})
	if e != nil || fresh.source != "workspace_memory" {
		t.Fatalf("KMS keyring: %v %q", e, fresh.source)
	}
	if got, e := unpackBackupV2(obj, fresh, 1<<20); e != nil || string(got) != "payload" {
		t.Fatalf("KMS-released workspace key must open: %v %q", e, got)
	}
	// The subkey is dedicated: the raw recovery key never opens a backup.
	raw, _ := newBackupV2Keyring(recovery, backupV2LocalEpoch)
	if _, e := unpackBackupV2(obj, raw, 1<<20); e == nil || !strings.Contains(e.Error(), "backup_v2_key_mismatch") {
		t.Fatalf("recovery key itself must not open: %v", e)
	}
	// Another workspace derives another subkey.
	a, _ := deriveBackupV2Subkey(recovery, testWorkspace)
	b, _ := deriveBackupV2Subkey(recovery, "ws-test-0002")
	if string(a.PublicKey().Bytes()) == string(b.PublicKey().Bytes()) {
		t.Fatal("subkey must be bound to the workspace")
	}
}

func TestBackupV2KeyUnavailableReasons(t *testing.T) {
	_, e := buildBackupV2Keyring(testWorkspace, backupV2KeySources{
		local:           func() (hpke.PrivateKey, error) { return nil, errors.New("node is not in same-node-local custody") },
		workspace:       func() (hpke.PrivateKey, uint32, error) { return nil, 0, errWorkspaceKey },
		workspacePublic: func() (hpke.PublicKey, error) { return testHPKEKey(t).PublicKey(), nil },
	})
	if e == nil || backupV2Reason(e) != "backup_v2_key_unavailable" {
		t.Fatalf("seal-only keyring must be refused: %v", e)
	}
	for _, want := range []string{"local custody: node is not in same-node-local custody", "workspace key: not in memory"} {
		if !strings.Contains(e.Error(), want) {
			t.Fatalf("reason %q missing in %q", want, e)
		}
	}
}

// Objects written by earlier builds (v1, one slot) still open.
func TestBackupV2V1ObjectOpens(t *testing.T) {
	k := testBackupKeyring(t)
	s := k.slots[0]
	dek := make([]byte, chacha20poly1305.KeySize)
	_, _ = rand.Read(dek)
	wrapped, e := hpke.Seal(s.public, hpke.HKDFSHA256(), hpke.AES256GCM(), s.info(), dek)
	if e != nil {
		t.Fatal(e)
	}
	head := append([]byte(backupV2Magic), backupV2VersionV1, backupV2CodecFlate)
	head = binary.BigEndian.AppendUint32(head, s.epoch)
	head = append(head, s.fingerprint[:]...)
	head = binary.BigEndian.AppendUint16(head, uint16(len(wrapped)))
	head = append(head, wrapped...)
	nonce := make([]byte, chacha20poly1305.NonceSizeX)
	head = append(head, nonce...)
	aead, _ := chacha20poly1305.NewX(dek)
	// flate stream of "v1" produced by packBackupV2's compressor settings.
	v2, _ := packBackupV2([]byte("v1"), k)
	plainZ := func() []byte { // recover the compressed body through a v2 round trip
		off := len(backupV2Magic) + 3 + 38 + int(binary.BigEndian.Uint16(v2[len(backupV2Magic)+3+36:]))
		n := v2[off : off+chacha20poly1305.NonceSizeX]
		d, e := hpke.Open(s.private, hpke.HKDFSHA256(), hpke.AES256GCM(), s.info(), v2[len(backupV2Magic)+3+38:off])
		if e != nil {
			t.Fatal(e)
		}
		a, _ := chacha20poly1305.NewX(d)
		z, e := a.Open(nil, n, v2[off+len(n):], v2[:off+len(n)])
		if e != nil {
			t.Fatal(e)
		}
		return z
	}()
	obj := aead.Seal(head, nonce, plainZ, head)
	if got, e := unpackBackupV2(obj, k, 1<<20); e != nil || string(got) != "v1" {
		t.Fatalf("v1 object: %v %q", e, got)
	}
}

func TestBackupV2TickStatusReasons(t *testing.T) {
	state := t.TempDir()
	cfg := map[string]string{cfgPairState: state, cfgPairCredential: filepath.Join(t.TempDir(), "device-key"), cfgBackupV2: "false"}
	c := newPairingController(func(k string) string { return cfg[k] }, nil)
	c.backupV2Tick()
	if s := readBackupV2Status(state); s.State != "disabled" || s.Reason != "backup_v2_disabled" || s.LastCheckAt.IsZero() {
		t.Fatalf("disabled must be recorded: %+v", s)
	}
	cfg[cfgBackupV2] = ""
	c.backupV2Tick()
	if s := readBackupV2Status(state); s.Reason != "backup_v2_disabled" {
		t.Fatalf("not enrolled inside the start grace must not be reported: %+v", s)
	}
	c.backupV2NotEnrolledSince = time.Now().Add(-backupV2NotEnrolledGrace - time.Second)
	c.backupV2Tick()
	if s := readBackupV2Status(state); s.State != "skipped" || s.Reason != "backup_v2_not_enrolled" || s.Detail == "" {
		t.Fatalf("not enrolled past the grace must be recorded: %+v", s)
	}
}

func TestBackupV2ReportFrom(t *testing.T) {
	req := nodeclient.BackupV2Intent{ID: "req-1", Intent: "backup_v2_run", Force: true}
	ok := backupV2ReportFrom(req, backupV2Status{State: "verified", Verified: true, Size: 42, LastSuccessAt: time.UnixMilli(5)}, nil)
	if ok.State != "verified" || !ok.Verified || ok.Size != 42 || ok.LastSuccessAt != 5 || ok.RequestID != "req-1" {
		t.Fatalf("verified report: %+v", ok)
	}
	bad := backupV2ReportFrom(req, backupV2Status{State: "idle"}, errors.New("backup_v2_presign_failed: 503"))
	if bad.State != "failed" || bad.Reason != "backup_v2_presign_failed" || bad.Verified || bad.Detail == "" {
		t.Fatalf("failed report must carry the raw error: %+v", bad)
	}
	if empty := backupV2ReportFrom(req, backupV2Status{}, nil); empty.State != "unknown" || empty.Reason != "backup_v2_status_missing" {
		t.Fatalf("missing status must have a reason: %+v", empty)
	}
}

func TestResolveBackupV2DB(t *testing.T) {
	t.Setenv("DATABASE_URL", "")
	t.Setenv("WICK_DATA_DIR", "")
	if _, why := resolveBackupV2DB("relative.db"); why != "sqlite_path_not_absolute" {
		t.Fatal(why)
	}
	if p, why := resolveBackupV2DB(" /data/wick.db "); p != "/data/wick.db" || why != "" {
		t.Fatal(p, why)
	}
	if _, why := resolveBackupV2DB(""); why != "sqlite_path_missing" {
		t.Fatal(why)
	}
	dir := t.TempDir()
	db := testSourceDB(t)
	raw, _ := os.ReadFile(db)
	_ = os.WriteFile(filepath.Join(dir, "wick.db"), raw, 0o600)
	t.Setenv("WICK_DATA_DIR", dir)
	if p, _ := resolveBackupV2DB(""); p != filepath.Join(dir, "wick.db") {
		t.Fatalf("WICK_DATA_DIR fallback: %q", p)
	}
	t.Setenv("DATABASE_URL", "postgres://user@db.example.com/wick")
	if _, why := resolveBackupV2DB(""); why != "sqlite_path_missing" {
		t.Fatal("PostgreSQL URL must not be used as a SQLite path")
	}
	t.Setenv("DATABASE_URL", "file:"+db+"?_pragma=busy_timeout(5000)")
	if p, _ := resolveBackupV2DB(""); p != db {
		t.Fatalf("DATABASE_URL fallback: %q", p)
	}
}
