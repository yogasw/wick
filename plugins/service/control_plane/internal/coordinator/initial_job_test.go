//go:build linux

package coordinator

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshot"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/syncplan"
)

func TestInitialJobBlocksImplicitOrUnauthorizedCapture(t *testing.T) {
	ctx := context.Background()
	spool, err := OpenSpool(ctx, mustSQLite(t, filepath.Join(t.TempDir(), "work.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	backend := &fixtureBackend{}
	calls := 0
	job := InitialJob{
		Scope: fixtureScope, Spool: spool, Backend: backend,
		Allow: func(_ context.Context, s snapshot.Scope) error {
			calls++
			if s != fixtureScope {
				t.Fatal("wrong authorization scope")
			}
			return errors.New("fixture policy denied")
		},
		LoadKey: func(context.Context, snapshot.Scope) ([]byte, error) {
			t.Fatal("captured without authorization")
			return nil, nil
		},
	}
	if _, err := job.Run(ctx); !errors.Is(err, ErrInitialDisabled) {
		t.Fatal(err)
	}
	job.Enabled = true
	if _, err := job.Run(ctx); !errors.Is(err, syncplan.ErrFilteredCaptureUnsupported) {
		t.Fatal(err)
	}
	job.Selection = syncplan.Selection{Mode: syncplan.All}
	if _, err := job.Run(ctx); !errors.Is(err, ErrInitialDenied) {
		t.Fatal(err)
	}
	if calls != 1 || backend.puts != 0 {
		t.Fatal("disabled or denied path had side effects")
	}
	if digest, pending, err := job.inspect(ctx); digest != "" || pending || err != nil {
		t.Fatalf("unexpected job state: %t %v", pending, err)
	}
}

func TestInitialJobResumesExactCiphertextOnlyWhileAuthorized(t *testing.T) {
	ctx := context.Background()
	scratch := memoryScratch(t)
	statePath := filepath.Join(t.TempDir(), "spool.sqlite")
	db := mustSQLite(t, statePath)
	spool, err := OpenSpool(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	sourcePath := filepath.Join(t.TempDir(), "live.sqlite")
	source := mustSQLite(t, sourcePath)
	if _, err := source.Exec(`PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0;
  CREATE TABLE fixture(value TEXT); INSERT INTO fixture VALUES ('initial-fixture')`); err != nil {
		t.Fatal(err)
	}
	backend := &fixtureBackend{lostCommit: true}
	grants := 0
	allowed := true
	job := InitialJob{
		Enabled: true, Scope: fixtureScope, Selection: syncplan.Selection{Mode: syncplan.All},
		Capture: snapshot.CaptureOptions{Source: sourcePath, Scratch: scratch},
		Spool:   spool, Backend: backend,
		Allow: func(_ context.Context, s snapshot.Scope) error {
			if !allowed || s != fixtureScope {
				return ErrInitialDenied
			}
			return nil
		},
		LoadKey: func(_ context.Context, s snapshot.Scope) ([]byte, error) {
			grants++
			if s != fixtureScope {
				t.Fatal("wrong key scope")
			}
			return bytes.Clone(testKey), nil
		},
	}
	if _, err := job.Run(ctx); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("lost commit response: %v", err)
	}
	original := backend.head.Digest
	if original == "" || grants != 1 || backend.publications != 1 {
		t.Fatal("first run did not commit exactly once")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenSpool(ctx, mustSQLite(t, statePath))
	if err != nil {
		t.Fatal(err)
	}
	job.Spool = reopened
	job.LoadKey = nil
	job.Capture = snapshot.CaptureOptions{}
	if _, err := source.Exec("UPDATE fixture SET value='new value after initial publish'"); err != nil {
		t.Fatal(err)
	}
	allowed = false
	if _, err := job.Run(ctx); !errors.Is(err, ErrInitialDenied) || backend.puts != 1 {
		t.Fatalf("retry after permission revoked: %v", err)
	}
	allowed = true
	if got, err := job.Run(ctx); err != nil || got.Digest != original || got.AlreadyPublished {
		t.Fatalf("resume: %+v %v", got, err)
	}
	if len(backend.objects) != 1 || backend.publications != 1 || backend.puts != 2 {
		t.Fatal("resume re-encrypted or published more than once")
	}
	if got, err := job.Run(ctx); err != nil || got.Digest != original || !got.AlreadyPublished || backend.puts != 2 {
		t.Fatalf("completed rerun: %+v %v", got, err)
	}
	archive, _ := fixtureArchive(t)
	input := signedInput(t, fixtureScope, original, scratch)
	cursor, err := StageRestore(ctx, backend, archive, input)
	if err != nil || cursor.Digest != original {
		t.Fatalf("quarantine restore: %+v %v", cursor, err)
	}
	schema, err := snapshot.OfflineSchemaDigest(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "new", "restored.sqlite")
	if err := archive.InstallQuarantined(ctx, input, schema, dest, func(context.Context, Intent, string, string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	var value string
	if err := mustSQLite(t, dest).QueryRow("SELECT value FROM fixture").Scan(&value); err != nil || value != "initial-fixture" {
		t.Fatalf("restore did not recover original SQLite contents: %q, %v", value, err)
	}
	if err := source.QueryRow("SELECT value FROM fixture").Scan(&value); err != nil || value != "new value after initial publish" {
		t.Fatalf("restore changed active source: %q, %v", value, err)
	}
}
