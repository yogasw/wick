//go:build linux

package snapshot

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/outbox"
)

func TestCaptureWALAndReplayTwoFixtures(t *testing.T) {
	ctx := context.Background()
	scratch := testMemoryScratch(t)
	sourcePath := filepath.Join(t.TempDir(), "source.sqlite")
	source, err := sql.Open("sqlite", sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	source.SetMaxOpenConns(1)
	if _, err := source.Exec(`
		PRAGMA journal_mode = WAL;
		PRAGMA wal_autocheckpoint = 0;
		CREATE TABLE fixture (id INTEGER PRIMARY KEY, value TEXT);
		PRAGMA wal_checkpoint(TRUNCATE);
		INSERT INTO fixture VALUES (1,'synthetic-source-commit');
	`); err != nil {
		t.Fatal(err)
	}
	writer, err := source.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback()
	if _, err := writer.Exec("INSERT INTO fixture VALUES (2,'uncommitted-at-capture')"); err != nil {
		t.Fatal(err)
	}
	walPath := sourcePath + "-wal"
	before, err := os.Stat(walPath)
	if err != nil || before.Size() == 0 {
		t.Fatal("fixture did not contain a live WAL")
	}
	key := bytes.Repeat([]byte{11}, 32)
	scope := Scope{Workspace: "lab", Dataset: "all", SourceNode: "node-a", Generation: 1, KeyVersion: 1}
	ct, err := CaptureSealed(ctx, CaptureOptions{Source: sourcePath, Scratch: scratch}, key, scope)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(ct, []byte("synthetic-source-commit")) {
		t.Fatal("plaintext appeared in returned capture")
	}
	after, err := os.Stat(walPath)
	if err != nil || after.Size() != before.Size() {
		t.Fatal("capture changed live WAL size")
	}
	if err := writer.Commit(); err != nil {
		t.Fatalf("source still locked or unavailable after capture: %v", err)
	}
	entries, err := os.ReadDir(scratch)
	if err != nil || len(entries) != 0 {
		t.Fatalf("plaintext staging not cleaned: %v", err)
	}

	authority, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	manifest := Manifest{Scope: scope, Receiver: "node-b", Digest: Digest(ct), IssuedAt: now.Unix(), ExpiresAt: now.Add(time.Minute).Unix()}
	sig, err := SignManifest(authority, manifest)
	if err != nil {
		t.Fatal(err)
	}
	policy := ReceiverPolicy{Workspace: "lab", Dataset: "all", SourceNode: "node-a", Receiver: "node-b", MinGeneration: 1, MinKeyVersion: 1}
	restored, _, err := StageApproved(now, &authority.PublicKey, policy, key, manifest, sig, nil, ct)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(restored)
	restoredPath := filepath.Join(scratch, "test-restore.sqlite")
	if err := os.WriteFile(restoredPath, restored, 0600); err != nil {
		t.Fatal(err)
	}
	isolated, err := sql.Open("sqlite", restoredPath)
	if err != nil {
		t.Fatal(err)
	}
	defer isolated.Close()
	var value, integrity string
	var count int
	if err := isolated.QueryRow("PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("capture failed SQLite integrity check: %s %v", integrity, err)
	}
	if err := isolated.QueryRow("SELECT count(*), max(value) FROM fixture").Scan(&count, &value); err != nil || count != 1 || value != "synthetic-source-commit" {
		t.Fatalf("logical image missed the committed WAL state or included later write: %d %q %v", count, value, err)
	}

	receiver, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "receiver.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer receiver.Close()
	if err := outbox.Migrate(ctx, receiver); err != nil {
		t.Fatal(err)
	}
	if _, err := receiver.Exec("CREATE TABLE fixture (id INTEGER PRIMARY KEY, value TEXT)"); err != nil {
		t.Fatal(err)
	}
	event := outbox.Event{Stream: "lab/all/node-a", Generation: 1, KeyVersion: 1, Digest: manifest.Digest}
	apply := func(w outbox.ReplayWriter) error {
		_, err := w.ExecContext(ctx, "INSERT INTO fixture VALUES (1,?)", value)
		return err
	}
	for i := 0; i < 2; i++ {
		if err := outbox.Apply(ctx, receiver, event, 1, apply); err != nil {
			t.Fatal(err)
		}
	}
	if err := receiver.QueryRow("SELECT count(*),max(value) FROM fixture").Scan(&count, &value); err != nil || count != 1 || value != "synthetic-source-commit" {
		t.Fatalf("synthetic replay changed the fixture twice: %d %q %v", count, value, err)
	}
}

func TestCaptureRejectsCancellationAndFilteredScope(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	key := bytes.Repeat([]byte{11}, 32)
	scope := Scope{Workspace: "lab", Dataset: "all", SourceNode: "node-a", Generation: 1, KeyVersion: 1}
	scratch := t.TempDir()
	opts := CaptureOptions{Source: filepath.Join(scratch, "missing.sqlite"), Scratch: scratch}
	if _, err := CaptureSealed(ctx, opts, key, scope); err != context.Canceled {
		t.Fatalf("capture did not stop before opening source: %v", err)
	}
	scope.Dataset = "connector"
	if _, err := CaptureSealed(context.Background(), opts, key, scope); err == nil {
		t.Fatal("full capture accepted filtered scope")
	}
	if entries, err := os.ReadDir(scratch); err != nil || len(entries) != 0 {
		t.Fatalf("capture created files on early rejection: %v", err)
	}
}

func TestCaptureMissingDatabaseDoesNotCreateIt(t *testing.T) {
	parent := testMemoryScratch(t)
	missing := filepath.Join(parent, "missing.sqlite")
	scope := Scope{Workspace: "lab", Dataset: "all", SourceNode: "node-a", Generation: 1, KeyVersion: 1}
	_, err := CaptureSealed(context.Background(), CaptureOptions{Source: missing, Scratch: parent}, bytes.Repeat([]byte{11}, 32), scope)
	if err == nil {
		t.Fatal("missing source was accepted")
	}
	entries, readErr := os.ReadDir(parent)
	if readErr != nil || len(entries) != 0 {
		t.Fatalf("missing source capture left files: %v", readErr)
	}
}

func testMemoryScratch(t *testing.T) string {
	t.Helper()
	scratch := t.TempDir()
	if err := verifyMemoryScratch(scratch); err != nil {
		// Many CI hosts place TMPDIR on disk even on Linux.
		scratch = "/dev/shm"
		if err := verifyMemoryScratch(scratch); err != nil {
			t.Skip("no accessible tmpfs scratch")
		}
		dir, err := os.MkdirTemp(scratch, "wick-capture-test-")
		if err != nil {
			t.Skipf("cannot create fixture on tmpfs: %v", err)
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
		scratch = dir
	}
	return scratch
}
