//go:build linux && !android

package sqlitepages

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	_ "github.com/glebarez/go-sqlite"
)

func TestPhysicalJournalExactRetryAndAckRecovery(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	journalDir := filepath.Join(dir, "journal")
	if e := os.Mkdir(journalDir, 0700); e != nil {
		t.Fatal(e)
	}
	source := filepath.Join(dir, "db.sqlite")
	db, e := sql.Open("sqlite", source)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec("PRAGMA page_size=4096; CREATE TABLE t(id INTEGER PRIMARY KEY,b BLOB)"); e != nil {
		t.Fatal(e)
	}
	for n := 1; n <= 64; n++ {
		if _, e = db.Exec("INSERT INTO t VALUES(?,zeroblob(3900))", n); e != nil {
			t.Fatal(e)
		}
	}
	db.Close()
	base, e := os.ReadFile(source)
	if e != nil {
		t.Fatal(e)
	}
	const max = 8 << 20
	index, e := Index(ctx, bytes.NewReader(base), int64(len(base)), max, 1)
	if e != nil {
		t.Fatal(e)
	}
	key := bytes.Repeat([]byte{19}, 32)
	initialReceipt := []byte("synthetic-authority-baseline-receipt")
	rootReceipt := receiptHash(initialReceipt)
	scope := DeltaScope{Workspace: "lab", Sender: "kilo", Receiver: "kilo", Dataset: "all", KeyID: "physical", KeyEpoch: 1, RootReceiptSHA256: rootReceipt, PreviousReceiptSHA256: rootReceipt, Generation: 1}
	initialID := CipherIdentity{Bytes: 123, SHA: sha256.Sum256([]byte("synthetic baseline ciphertext"))}
	var pending PendingDelta
	receipt2 := []byte("synthetic-authority-delta-receipt")
	verify := func(_ context.Context, s DeltaScope, image Image, id CipherIdentity, receipt []byte) error {
		if s == scope && image == index.Image && id == initialID && bytes.Equal(receipt, initialReceipt) {
			return nil
		}
		if s == pending.Scope && image == pending.Target && id == pending.Identity && bytes.Equal(receipt, receipt2) {
			return nil
		}
		return errors.New("fixture receipt not authoritative")
	}
	j := Journal{Dir: journalDir}
	if e = j.Initialize(ctx, key, scope, index, initialID, initialReceipt, max, verify); e != nil {
		t.Fatal(e)
	}
	if e = j.Initialize(ctx, key, scope, index, initialID, initialReceipt, max, verify); e == nil {
		t.Fatal("overwrote checkpoint")
	}
	db, e = sql.Open("sqlite", source)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec("UPDATE t SET b=? WHERE id=3", bytes.Repeat([]byte{42}, 3900)); e != nil {
		t.Fatal(e)
	}
	db.Close()
	target, e := os.ReadFile(source)
	if e != nil {
		t.Fatal(e)
	}
	pending, e = j.Prepare(ctx, key, bytes.NewReader(target), int64(len(target)), max, 64<<10, verify)
	if e != nil {
		t.Fatal(e)
	}
	exact, e := os.ReadFile(filepath.Join(journalDir, "pending", "delta.enc"))
	if e != nil {
		t.Fatal(e)
	}
	again, e := j.Prepare(ctx, key, nil, 0, max, 64<<10, verify)
	if e != nil || again != pending {
		t.Fatal("retry did not retain exact artifact", e)
	}
	got, e := os.ReadFile(filepath.Join(journalDir, "pending", "delta.enc"))
	if e != nil || !bytes.Equal(got, exact) {
		t.Fatal("retry changed ciphertext")
	}
	if e = j.Acknowledge(ctx, key, pending, []byte("forged"), max, verify); e == nil {
		t.Fatal("forged receipt advanced")
	}
	if _, e = os.Stat(filepath.Join(journalDir, "pending", "delta.enc")); e != nil {
		t.Fatal("forged receipt removed artifact")
	}
	// Simulate interrupted cleanup after the atomic checkpoint replacement.
	extra := filepath.Join(journalDir, "pending", "unknown")
	if e = os.WriteFile(extra, []byte("fixture"), 0600); e != nil {
		t.Fatal(e)
	}
	if e = j.Acknowledge(ctx, key, pending, receipt2, max, verify); e == nil {
		t.Fatal("unreviewed cleanup file removed")
	}
	var cp checkpointRecord
	if e = readRecord(filepath.Join(journalDir, "checkpoint.json"), &cp); e != nil || cp.Image != pending.Target || cp.Scope.Generation != 2 {
		t.Fatal("valid receipt did not atomically advance")
	}
	os.Remove(extra)
	if e = j.Acknowledge(ctx, key, pending, receipt2, max, verify); e != nil {
		t.Fatal("committed cleanup retry failed", e)
	}
	if e = j.Acknowledge(ctx, key, pending, receipt2, max, verify); e != nil {
		t.Fatal("duplicate ack failed", e)
	}
	if _, e = j.Prepare(ctx, key, bytes.NewReader(target), int64(len(target)), max, 64<<10, verify); !errors.Is(e, ErrNoChanges) {
		t.Fatal("unexpected new upload after exact acknowledged target", e)
	}
}
