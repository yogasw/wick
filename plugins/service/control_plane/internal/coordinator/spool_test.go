//go:build linux

package coordinator

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshot"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/syncplan"
)

func TestSpoolSurvivesLostCommitAndReopening(t *testing.T) {
	ctx := context.Background()
	scratch := memoryScratch(t)
	first, sourceDB := prepareFixture(t, scratch)
	second, _ := prepareFixture(t, scratch)
	path := filepath.Join(t.TempDir(), "publisher-state.sqlite")
	db := mustSQLite(t, path)
	spool, err := OpenSpool(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if err := spool.Save(ctx, first); err != nil {
		t.Fatal(err)
	}
	if err := spool.Save(ctx, second); !errors.Is(err, ErrStale) {
		t.Fatalf("conflicting capture replaced the pending object: %v", err)
	}
	backend := &fixtureBackend{lostCommit: true}
	v := first.intent.Scope
	if delivered, err := spool.Deliver(ctx, backend, v.Workspace, v.Dataset, v.SourceNode); delivered || err == nil {
		t.Fatal("lost response was treated as acknowledged")
	}
	digest := first.intent.Digest
	first.Release()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = mustSQLite(t, path)
	spool, err = OpenSpool(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if delivered, err := spool.Deliver(ctx, backend, v.Workspace, v.Dataset, v.SourceNode); !delivered || err != nil {
		t.Fatalf("same snapshot was not deliverable after restart: %v", err)
	}
	if backend.publications != 1 || len(backend.objects) != 1 || backend.head.Digest != digest {
		t.Fatal("retry produced a duplicate publication or changed encrypted bytes")
	}
	archive, _ := fixtureArchive(t)
	if cursor, err := StageRestore(ctx, backend, archive, signedInput(t, v, digest, scratch)); err != nil || cursor.Digest != digest {
		t.Fatalf("receiver did not stage the same snapshot: %v", err)
	}
	if delivered, err := spool.Deliver(ctx, backend, v.Workspace, v.Dataset, v.SourceNode); delivered || err != nil {
		t.Fatalf("nothing should remain pending: %v", err)
	}
	if err := spool.Save(ctx, second); !errors.Is(err, ErrStale) {
		t.Fatalf("ack lost its generation fence: %v", err)
	}
	var body []byte
	if err := db.QueryRow("SELECT ciphertext FROM wick_cp_publish_spool").Scan(&body); err != nil || body != nil {
		t.Fatalf("acknowledged ciphertext still queued: %v", err)
	}
	mk := func(gen uint64, keyVersion uint32) *Prepared {
		c := snapshot.Scope{Workspace: v.Workspace, Dataset: v.Dataset, SourceNode: v.SourceNode, Generation: gen, KeyVersion: keyVersion}
		var sourcePath string
		if err := sourceDB.QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&sourcePath); err != nil {
			t.Fatal(err)
		}
		next, err := Prepare(ctx, syncplan.Selection{Mode: syncplan.All}, snapshot.CaptureOptions{Source: sourcePath, Scratch: scratch}, testKey, c)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(next.Release)
		return next
	}
	if err := spool.Save(ctx, mk(3, 1)); !errors.Is(err, ErrStale) {
		t.Fatalf("generation gap accepted: %v", err)
	}
	if err := spool.Save(ctx, mk(2, 2)); err != nil {
		t.Fatal(err)
	}
	if delivered, err := spool.Deliver(ctx, backend, v.Workspace, v.Dataset, v.SourceNode); !delivered || err != nil {
		t.Fatal(err)
	}
	if err := spool.Save(ctx, mk(3, 1)); !errors.Is(err, ErrStale) {
		t.Fatalf("key version downgrade accepted: %v", err)
	}
}
