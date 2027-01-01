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
