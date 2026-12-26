//go:build linux && !android

package sqlitepages

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hpke"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	_ "github.com/glebarez/go-sqlite"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshot"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
)

func TestBootstrapExactHistoricalEncryptedSpool(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	scratch, err := os.MkdirTemp("/dev/shm", "wick-physical-bootstrap-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(scratch)
	if err = os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(root, "source.sqlite")
	db, err := sql.Open("sqlite", src)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec("PRAGMA journal_mode=WAL; CREATE TABLE t(id INTEGER PRIMARY KEY, data TEXT); INSERT INTO t VALUES (1,'initial'),(2,'remove')"); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(src, 0600); err != nil {
		t.Fatal(err)
	}
	schema, err := snapshot.OfflineSchemaDigest(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	max := int64(8 << 20)
	plain := filepath.Join(root, "base.sqlite")
	im, err := CaptureOnline(ctx, src, plain, max, func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	h, err := snapshotstream.NewKeyset()
	if err != nil {
		t.Fatal(err)
	}
	codec, err := snapshotstream.New(h, max)
	if err != nil {
		t.Fatal(err)
	}
	i := snapshotstream.BaselineIntent{Scope: snapshotstream.Scope{Workspace: "lab", Sender: "kilo", Receiver: "kilo", SnapshotID: "snapshot", Dataset: "all", KeyID: "snapshot-key", PlainBytes: im.Size}, Generation: 1, KeyEpoch: 1, GraphID: string(bytes.Repeat([]byte("a"), 64)), PolicyEpoch: 1}
	spool := filepath.Join(root, "baseline.spool")
	f, err := os.Open(plain)
	if err != nil {
		t.Fatal(err)
	}
	err = codec.PrepareBaseline(ctx, spool, f, i)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	m, d, err := snapshotstream.InspectChunkedBaseline(ctx, spool, i, func(context.Context, snapshotstream.BaselineIntent) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	authority, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(-time.Hour).Unix()
	claims := []any{"wick-chunk-receipt-v1", d, m.Workspace, m.Dataset, m.Sender, m.Receiver, m.SnapshotID, m.KeyID, m.KeyEpoch, m.Generation, m.Generation - 1, m.PlainBytes, m.CipherBytes, m.CipherSHA256, now, now + 60}
	raw, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(append([]byte("wick/snapshot-chunk-receipt/v1\x00"), raw...))
	sig, err := ecdsa.SignASN1(rand.Reader, authority, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	var receipt snapshotstream.ChunkReceipt
	if err = json.Unmarshal(raw, &receipt.Claims); err != nil {
		t.Fatal(err)
	}
	receipt.Signature = sig
	if err = snapshotstream.VerifyHistoricalChunkReceipt(&authority.PublicKey, i, m, d, &receipt); err != nil {
		t.Fatal(err)
	}
	receiptRaw, err := json.Marshal(&receipt)
	if err != nil {
		t.Fatal(err)
	}
	receiptSHA := receiptHash(receiptRaw)
	recovery, err := hpke.MLKEM768X25519().GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	fp := sha256.Sum256(recovery.PublicKey().Bytes())
	keyScope := snapshotstream.ChunkKeyScope{Workspace: i.Scope.Workspace, Dataset: i.Scope.Dataset, Sender: i.Scope.Sender, Receiver: i.Scope.Receiver, KeyID: i.Scope.KeyID, KeyEpoch: i.KeyEpoch, RecoveryFingerprint: hex.EncodeToString(fp[:])}
	old, oldWire, err := snapshotstream.PrepareSnapshotRecoveryEnvelope(keyScope, recovery.PublicKey().Bytes(), h)
	if err != nil {
		t.Fatal(err)
	}
	keyScope.Dataset = "sqlite-db"
	keyScope.KeyID = "delta-key"
	key := bytes.Repeat([]byte{18}, 32)
	delta, deltaWire, err := snapshotstream.PrepareDeltaRecoveryEnvelope(keyScope, key, recovery.PublicKey().Bytes())
	if err != nil {
		t.Fatal(err)
	}
	scope := DeltaScope{Workspace: "lab", Sender: "kilo", Receiver: "kilo", Dataset: "sqlite-db", KeyID: "delta-key", KeyEpoch: 1, RootReceiptSHA256: receiptSHA, PreviousReceiptSHA256: receiptSHA, Generation: 1}
	allowed := true
	authorize := func(context.Context) error {
		if !allowed {
			return ErrJournal
		}
		return nil
	}
	journalDir := filepath.Join(root, "journal")
	if err = os.Mkdir(journalDir, 0700); err != nil {
		t.Fatal(err)
	}
	b := HistoricalBootstrap{Journal: Journal{Dir: journalDir}, Spool: spool, Scratch: scratch, ExpectedSchema: schema, Intent: i, Manifest: m, ManifestSHA: d, ReceiptSHA: receiptSHA, Receipt: &receipt, Authority: &authority.PublicKey, Scope: scope, SnapshotEnvelope: old, DeltaEnvelope: delta, SnapshotCiphertext: oldWire, DeltaCiphertext: deltaWire, Recovery: recovery, MaxImageBytes: max, Authorize: authorize}
	checkEmpty := func() {
		t.Helper()
		entries, e := os.ReadDir(scratch)
		if e != nil || len(entries) != 0 {
			t.Fatalf("plaintext scratch not empty: %d, %v", len(entries), e)
		}
	}
	stages := map[string]string{
		"wrong manifest": "historical-receipt", "wrong receipt": "bootstrap-scope",
		"wrong key": "bootstrap-scope", "wrong schema": "detached-schema",
		"revoked": "authorization", "missing spool": "retained-spool",
		"wrong snapshot envelope": "snapshot-envelope",
	}
	for _, mode := range []string{"wrong manifest", "wrong receipt", "wrong key", "wrong schema", "revoked", "missing spool", "wrong snapshot envelope"} {
		bad := b
		switch mode {
		case "wrong manifest":
			bad.ManifestSHA = string(bytes.Repeat([]byte("b"), 64))
		case "wrong receipt":
			bad.ReceiptSHA = string(bytes.Repeat([]byte("c"), 64))
		case "wrong key":
			bad.Scope.KeyID = i.Scope.KeyID
		case "wrong schema":
			bad.ExpectedSchema = string(bytes.Repeat([]byte("d"), 64))
		case "revoked":
			allowed = false
		case "missing spool":
			bad.Spool = filepath.Join(root, "absent.spool")
		case "wrong snapshot envelope":
			bad.SnapshotCiphertext = bytes.Clone(bad.SnapshotCiphertext)
			bad.SnapshotCiphertext[0] ^= 1
		}
		if e := BootstrapHistorical(ctx, bad); e == nil || snapshotstream.RecoveryStage(e) != stages[mode] {
			t.Fatalf("%s: expected stage %s, got %s", mode, stages[mode], snapshotstream.RecoveryStage(e))
		}
		allowed = true
		checkEmpty()
		if _, e := os.Stat(filepath.Join(journalDir, "checkpoint.json")); !os.IsNotExist(e) {
			t.Fatalf("checkpoint created for %s", mode)
		}
	}
	if err = BootstrapHistorical(ctx, b); err != nil {
		t.Fatal(err)
	}
	checkEmpty()
	if err = BootstrapHistorical(ctx, b); err == nil || snapshotstream.RecoveryStage(err) != "journal-initialize" {
		t.Fatal("bootstrap overwrote checkpoint or lost failure stage")
	}
	checkEmpty()
	verify := func(_ context.Context, s DeltaScope, image Image, id CipherIdentity, got []byte) error {
		if s != scope || image != im || !bytes.Equal(got, receiptRaw) || id.Bytes != m.CipherBytes {
			return ErrJournal
		}
		return nil
	}
	checkpoint, index, err := b.Journal.checkpoint(ctx, key, max, verify)
	if err != nil || checkpoint.Scope != scope || index.Image != im {
		t.Fatalf("checkpoint evidence mismatch: %v", err)
	}
	if _, err = db.Exec("UPDATE t SET data='updated' WHERE id=1; DELETE FROM t WHERE id=2"); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "target.sqlite")
	targetIm, err := CaptureOnline(ctx, src, target, max, authorize)
	if err != nil {
		t.Fatal(err)
	}
	targetFile, err := os.Open(target)
	if err != nil {
		t.Fatal(err)
	}
	defer targetFile.Close()
	pending, err := b.Journal.Prepare(ctx, key, targetFile, targetIm.Size, max, 1<<20, verify)
	if err != nil {
		t.Fatal(err)
	}
	if pending.Scope.Generation != 2 || pending.Scope.PreviousReceiptSHA256 != receiptSHA || pending.Target != targetIm {
		t.Fatal("incorrect generation or target")
	}
}
