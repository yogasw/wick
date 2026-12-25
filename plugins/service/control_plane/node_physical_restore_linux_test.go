//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshot"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/sqlitepages"
	"golang.org/x/sys/unix"
)

type physicalReplayFixture struct {
	entry  nodeclient.PhysicalDelivery
	cipher []byte
}

func (f physicalReplayFixture) Next(_ context.Context, _ sqlitepages.DeltaScope, g uint64) (*nodeclient.PhysicalDelivery, error) {
	if g == 2 {
		return &f.entry, nil
	}
	return nil, errors.New("unexpected generation")
}
func (f physicalReplayFixture) Read(context.Context, nodeclient.PhysicalDelivery) ([]byte, error) {
	return bytes.Clone(f.cipher), nil
}
func TestPhysicalDetachedReplayChecksExactReceiptChain(t *testing.T) {
	ctx := t.Context()
	rootDir := t.TempDir()
	if err := os.Chmod(rootDir, 0700); err != nil {
		t.Fatal(err)
	}
	scratch := filepath.Join(rootDir, "scratch")
	journal := filepath.Join(rootDir, "journal")
	for _, d := range []string{scratch, journal} {
		if err := os.Mkdir(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	live := filepath.Join(rootDir, "live.sqlite")
	db, err := sql.Open("sqlite", live)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec("PRAGMA journal_mode=WAL; CREATE TABLE t(id INTEGER PRIMARY KEY,data TEXT); INSERT INTO t VALUES(1,'initial'),(2,'delete')"); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(live, 0600); err != nil {
		t.Fatal(err)
	}
	schema, err := snapshot.OfflineSchemaDigest(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	max := int64(8 << 20)
	basePath := filepath.Join(rootDir, "base.sqlite")
	guard := func(context.Context) error { return nil }
	baseImage, err := sqlitepages.CaptureOnline(ctx, live, basePath, max, guard)
	if err != nil {
		t.Fatal(err)
	}
	base, err := os.Open(basePath)
	if err != nil {
		t.Fatal(err)
	}
	defer base.Close()
	index, err := sqlitepages.Index(ctx, base, baseImage.Size, max, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("UPDATE t SET data='updated' WHERE id=1; DELETE FROM t WHERE id=2"); err != nil {
		t.Fatal(err)
	}
	targetPath := filepath.Join(rootDir, "target.sqlite")
	targetImage, err := sqlitepages.CaptureOnline(ctx, live, targetPath, max, guard)
	if err != nil {
		t.Fatal(err)
	}
	target, err := os.Open(targetPath)
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	scope := sqlitepages.DeltaScope{Workspace: "lab", Sender: "kilo", Receiver: "kilo", Dataset: "sqlite-db", KeyID: "delta", KeyEpoch: 1, Generation: 1, RootReceiptSHA256: strings.Repeat("a", 64), PreviousReceiptSHA256: strings.Repeat("a", 64)}
	next := scope
	next.Generation = 2
	key := bytes.Repeat([]byte{42}, 32)
	var sealed bytes.Buffer
	identity, _, _, err := sqlitepages.SealIndexedDelta(ctx, &sealed, key, next, index, baseImage, target, targetImage.Size, max, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	wire := sqlitepages.PhysicalWirePolicy{GraphID: strings.Repeat("b", 64), Epoch: 1}
	manifest, err := sqlitepages.EncodePhysicalWireManifest(sqlitepages.PendingDelta{Scope: next, Identity: identity}, wire)
	if err != nil {
		t.Fatal(err)
	}
	d := sha256.Sum256(manifest)
	claims := []any{"wick-physical-delta-receipt-v1", hex.EncodeToString(d[:]), next.Workspace, next.Sender, next.Receiver, next.Dataset, next.KeyID, next.KeyEpoch, wire.GraphID, wire.Epoch, next.RootReceiptSHA256, next.PreviousReceiptSHA256, next.Generation, identity.Bytes, hex.EncodeToString(identity.SHA[:])}
	raw, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	authority, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256(append([]byte("wick/physical-delta-receipt/v1\x00"), raw...))
	r, s, err := ecdsa.Sign(rand.Reader, authority, h[:])
	if err != nil {
		t.Fatal(err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	receipt, err := json.Marshal(struct {
		Body      string `json:"body"`
		Signature string `json:"signature"`
	}{string(raw), base64.RawURLEncoding.EncodeToString(sig)})
	if err != nil {
		t.Fatal(err)
	}
	if err = sqlitepages.VerifyPhysicalWireReceipt(ctx, next, identity, wire, &authority.PublicKey, receipt); err != nil {
		t.Fatal(err)
	}
	fixture := physicalReplayFixture{entry: nodeclient.PhysicalDelivery{Manifest: string(manifest), Receipt: receipt}, cipher: sealed.Bytes()}
	p := physicalLocalPolicy{Remote: physicalRemotePolicy{Chain: nodeclient.PhysicalChain{GraphID: wire.GraphID, PolicyEpoch: wire.Epoch}}, Source: nodeBaselinePolicy{Capture: snapshot.FullBaselineRequest{Scratch: scratch, MaxPlainBytes: max, ExpectedSchema: schema}}, JournalDir: journal, MaxChangedBytes: 1 << 20}
	head := nodeclient.PhysicalHead{Generation: 2, ReceiptSHA256: provisioningHash(receipt)}
	original, err := os.ReadFile(basePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"valid", "tampered", "wrong head", "revoked", "budget"} {
		staging := filepath.Join(scratch, "base.sqlite")
		if err = os.WriteFile(staging, original, 0600); err != nil {
			t.Fatal(err)
		}
		f := fixture
		want := head
		if mode == "tampered" {
			f.cipher = bytes.Clone(fixture.cipher)
			f.cipher[len(f.cipher)-1] ^= 1
		}
		if mode == "wrong head" {
			want.ReceiptSHA256 = strings.Repeat("f", 64)
		}
		auth := func() error {
			if mode == "revoked" {
				return errPhysicalProvision
			}
			return nil
		}
		err = replayPhysicalChain(ctx, staging, p, scope, want, key, f, auth, func(_, _ *os.File, targetBytes int64) error {
			if mode == "budget" {
				return errPhysicalProvision
			}
			if targetBytes != targetImage.Size {
				t.Fatalf("authenticated target bytes %d, want %d", targetBytes, targetImage.Size)
			}
			return nil
		})
		if mode == "valid" && err != nil {
			t.Fatal(err)
		}
		if mode != "valid" && err == nil {
			t.Fatalf("%s accepted", mode)
		}
		if e := os.Remove(staging); e != nil && !os.IsNotExist(e) {
			t.Fatal(e)
		}
		for _, d := range []string{scratch, journal} {
			entries, e := os.ReadDir(d)
			if e != nil || len(entries) != 0 {
				t.Fatalf("restore scratch not empty: %s %v", mode, e)
			}
		}
	}
	var data string
	var count int
	if err = db.QueryRow("SELECT data FROM t WHERE id=1").Scan(&data); err != nil || data != "updated" {
		t.Fatal("live source changed")
	}
	if err = db.QueryRow("SELECT count(*) FROM t WHERE id=2").Scan(&count); err != nil || count != 0 {
		t.Fatal("live delete altered")
	}
}

func TestPhysicalReplayScratchBudgetFitsTwoExactImages(t *testing.T) {
	const mib = int64(1 << 20)
	capture := snapshot.FullBaselineRequest{MaxPlainBytes: 256 * mib, ScratchQuotaBytes: 320 * mib}
	fs := unix.Statfs_t{Bsize: 4096, Blocks: uint64(320 * mib / 4096), Bavail: uint64(167 * mib / 4096)}
	tests := []struct {
		name                           string
		base, target, available, total int64
		ok                             bool
	}{
		{"current size", 153 * mib, 153 * mib, 167 * mib, 320 * mib, true},
		{"growing target", 153 * mib, 160 * mib, 167 * mib, 320 * mib, true},
		{"shrinking target", 153 * mib, 140 * mib, 167 * mib, 320 * mib, true},
		{"exact fit with headroom", 153 * mib, 166 * mib, 167 * mib, 320 * mib, true},
		{"target rounding exceeds capacity", 153 * mib, 166*mib + 1, 167 * mib, 320 * mib, false},
		{"another allocation reduced free space", 153 * mib, 153 * mib, 153 * mib, 320 * mib, false},
		{"aggregate exceeds signed capacity", 170 * mib, 160 * mib, 170 * mib, 320 * mib, false},
		{"changed mount cap above signed limit", 153 * mib, 153 * mib, 200 * mib, 321 * mib, false},
		{"unknown target length", 153 * mib, 0, 167 * mib, 320 * mib, false},
		{"target exceeds exact image cap", 1 * mib, 257 * mib, 300 * mib, 320 * mib, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			current := fs
			current.Blocks, current.Bavail = uint64(tt.total/4096), uint64(tt.available/4096)
			if err := physicalReplayScratchBudget(capture, current, tt.base, tt.target); (err == nil) != tt.ok {
				t.Fatalf("capacity verification: %v, want success %v", err, tt.ok)
			}
		})
	}
}
