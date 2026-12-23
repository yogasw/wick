//go:build linux

package snapshot

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
)

func TestCaptureFullStreamLargerThanBoundedCodec(t *testing.T) {
	const blobBytes = 34 * 1024 * 1024
	ctx := context.Background()
	scratch := testMemoryScratch(t)
	sourcePath := filepath.Join(t.TempDir(), "source-large.sqlite")
	source, err := sql.Open("sqlite", sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	source.SetMaxOpenConns(1)
	if _, err := source.Exec("PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0; CREATE TABLE fixture (id INTEGER PRIMARY KEY, data BLOB)"); err != nil {
		t.Fatal(err)
	}
	if _, err := source.Exec("INSERT INTO fixture VALUES (1, zeroblob(?))", blobBytes); err != nil {
		t.Fatal(err)
	}
	handle, err := snapshotstream.NewKeyset()
	if err != nil {
		t.Fatal(err)
	}
	codec, err := snapshotstream.New(handle, 40*1024*1024)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.CreateTemp(t.TempDir(), "synthetic-encrypted-*.snapshot")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	opts := CaptureOptions{Source: sourcePath, Scratch: scratch}
	scope := snapshotstream.Scope{Workspace: "lab", Sender: "node-a", Receiver: "node-b", SnapshotID: "test-1", Dataset: "all", KeyID: "test-key"}
	if _, err := CaptureSealed(ctx, opts, make([]byte, 32), Scope{Workspace: "lab", Dataset: "all", SourceNode: "node-a", Generation: 1, KeyVersion: 1}); err == nil {
		t.Fatal("bounded capture accepted a 34 MiB database")
	}
	other := scope
	other.Dataset = "connector"
	if _, err := CaptureFullStream(ctx, opts, codec, f, other); err == nil {
		t.Fatal("full streaming capture was mislabeled as filtered")
	}
	measured, err := CaptureFullStream(ctx, opts, codec, f, scope)
	if err != nil || measured.PlainBytes <= maxImage {
		t.Fatalf("large snapshot did not capture: size %d: %v", measured.PlainBytes, err)
	}
	if _, err := f.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	private, err := os.MkdirTemp(scratch, "private-restore-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(private)
	restored, err := codec.DecodeToStaging(ctx, private, f, measured)
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(restored)
	db, err := sql.Open("sqlite", restored)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var integrity string
	var got int64
	if err := db.QueryRow("PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("streamed SQLite stage failed integrity check: %s %v", integrity, err)
	}
	if err := db.QueryRow("SELECT length(data) FROM fixture WHERE id = 1").Scan(&got); err != nil || got != blobBytes {
		t.Fatalf("streamed capture lost WAL payload: %d %v", got, err)
	}
}

// Exercise a realistic WAL-consistent physical baseline above the default
// provider bound with no private data or network. This is not an incremental
// enrollment or a provider receipt/restore test.
func TestCaptureFullStreamRealisticBaselineBudget(t *testing.T) {
	if testing.Short() {
		t.Skip("large synthetic SQLite fixture")
	}
	const rows = 88
	const rowBytes = 2 << 20
	const hardCipherLimit = 192 << 20
	ctx := t.Context()
	scratch := testMemoryScratch(t)
	sourcePath := filepath.Join(t.TempDir(), "synthetic-full.sqlite")
	source, err := sql.Open("sqlite", sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	source.SetMaxOpenConns(1)
	if _, err = source.Exec("PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0; CREATE TABLE fixture(id INTEGER PRIMARY KEY,data BLOB)"); err != nil {
		t.Fatal(err)
	}
	tx, err := source.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= rows; i++ {
		if _, err = tx.ExecContext(ctx, "INSERT INTO fixture VALUES(?,zeroblob(?))", i, rowBytes); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	// Ensure the snapshot captures committed WAL but not an open mutation.
	pending, err := source.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer pending.Rollback()
	if _, err = pending.ExecContext(ctx, "INSERT INTO fixture VALUES(?,zeroblob(1))", rows+1); err != nil {
		t.Fatal(err)
	}
	handle, err := snapshotstream.NewKeyset()
	if err != nil {
		t.Fatal(err)
	}
	codec, err := snapshotstream.New(handle, 190<<20)
	if err != nil {
		t.Fatal(err)
	}
	out, err := os.CreateTemp(t.TempDir(), "baseline-*.ciphertext")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	scope := snapshotstream.Scope{Workspace: "synthetic", Sender: "source", Receiver: "restore", SnapshotID: "baseline", Dataset: "all", KeyID: "temporary-test-key"}
	measured, err := CaptureFullStream(ctx, CaptureOptions{Source: sourcePath, Scratch: scratch}, codec, out, scope)
	if err != nil {
		t.Fatal(err)
	}
	size, err := out.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if measured.PlainBytes <= 160<<20 || size.Size() <= measured.PlainBytes || size.Size() > hardCipherLimit {
		t.Fatalf("realistic baseline outside reviewed test budget: plaintext=%d ciphertext=%d", measured.PlainBytes, size.Size())
	}
	t.Logf("synthetic SQLite baseline: plaintext=%d ciphertext=%d", measured.PlainBytes, size.Size())
	if _, err = out.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	restoreDir, err := os.MkdirTemp(scratch, "synthetic-restore-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(restoreDir)
	restored, err := codec.DecodeToStaging(ctx, restoreDir, out, measured)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", restored)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var integrity string
	if err = db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("integrity: %s %v", integrity, err)
	}
	var count int
	var total int64
	if err = db.QueryRowContext(ctx, "SELECT count(*),sum(length(data)) FROM fixture").Scan(&count, &total); err != nil || count != rows || total != int64(rows)*rowBytes {
		t.Fatalf("restore differs: rows=%d bytes=%d err=%v", count, total, err)
	}
}
