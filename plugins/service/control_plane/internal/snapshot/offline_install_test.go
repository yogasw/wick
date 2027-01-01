package snapshot

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestInstallOfflineSnapshot(t *testing.T) {
	ctx := context.Background()
	key := bytes.Repeat([]byte{2}, 32)
	scope := Scope{Workspace: "test", Dataset: "fixture", SourceNode: "source", Generation: 1, KeyVersion: 1}
	image, schema := offlineFixture(t, false)
	blob, err := Seal(key, scope, image)
	if err != nil {
		t.Fatal(err)
	}
	req := OfflineRestoreRequest{Scope: scope, ExpectedSchema: schema, EnvelopeDigest: Digest(blob), Destination: filepath.Join(t.TempDir(), "fresh", "offline.sqlite"), Scratch: offlineMemoryScratch(t)}
	allow := func(_ context.Context, r OfflineRestoreRequest) error {
		if r != req {
			return ErrOfflineRestoreDenied
		}
		return nil
	}
	calls := 0
	if err := InstallOfflineSnapshot(ctx, key, blob, req, func(ctx context.Context, r OfflineRestoreRequest) error {
		calls++
		if calls > 1 {
			return ErrOfflineRestoreDenied
		}
		return allow(ctx, r)
	}); !errors.Is(err, ErrOfflineRestoreDenied) {
		t.Fatalf("revocation: %v", err)
	}
	if _, err := os.Stat(req.Destination); !os.IsNotExist(err) {
		t.Fatal("revoked destination was created")
	}
	if err := InstallOfflineSnapshot(ctx, key, blob, req, allow); err != nil {
		t.Fatal(err)
	}
	restored, err := os.ReadFile(req.Destination)
	if err != nil || !bytes.Equal(restored, image) {
		t.Fatal("restored data mismatch")
	}
	if err := InstallOfflineSnapshot(ctx, key, blob, req, allow); !errors.Is(err, ErrOfflineRestoreDestination) {
		t.Fatalf("overwrite: %v", err)
	}
}
func TestInstallOfflineSnapshotRejectsSchemaAndForeignKeys(t *testing.T) {
	ctx := context.Background()
	key := bytes.Repeat([]byte{2}, 32)
	scope := Scope{Workspace: "test", Dataset: "fixture", SourceNode: "source", Generation: 1, KeyVersion: 1}
	for _, orphan := range []bool{false, true} {
		image, schema := offlineFixture(t, orphan)
		blob, err := Seal(key, scope, image)
		if err != nil {
			t.Fatal(err)
		}
		if !orphan {
			schema = Digest([]byte("wrong schema"))
		}
		req := OfflineRestoreRequest{Scope: scope, ExpectedSchema: schema, EnvelopeDigest: Digest(blob), Destination: filepath.Join(t.TempDir(), "fresh", "offline.sqlite"), Scratch: offlineMemoryScratch(t)}
		if err := InstallOfflineSnapshot(ctx, key, blob, req, func(context.Context, OfflineRestoreRequest) error { return nil }); !errors.Is(err, ErrOfflineRestoreStructure) {
			t.Fatalf("invalid snapshot: %v", err)
		}
		if _, err := os.Stat(req.Destination); !os.IsNotExist(err) {
			t.Fatal("invalid destination was created")
		}
	}
}
func offlineFixture(t *testing.T, orphan bool) ([]byte, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fixture.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec("PRAGMA foreign_keys=OFF; CREATE TABLE parent(id INTEGER PRIMARY KEY); CREATE TABLE child(id INTEGER REFERENCES parent(id)); INSERT INTO parent VALUES(1);"); err != nil {
		t.Fatal(err)
	}
	id := 1
	if orphan {
		id = 2
	}
	if _, err = db.Exec("INSERT INTO child VALUES (?)", id); err != nil {
		t.Fatal(err)
	}
	schema, err := OfflineSchemaDigest(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b, schema
}

func offlineMemoryScratch(t *testing.T) string {
	t.Helper()
	if verifyMemoryScratch("/dev/shm") != nil {
		t.Skip("verified memory scratch unavailable")
	}
	return "/dev/shm"
}
