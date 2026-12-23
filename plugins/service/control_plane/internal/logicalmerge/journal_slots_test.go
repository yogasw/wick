package logicalmerge

import (
	"context"
	"crypto/hpke"
	"path/filepath"
	"strings"
	"testing"
)

func TestCaptureSlotExactRetryAndOldJournalMigration(t *testing.T) {
	ctx := t.Context()
	db := sqliteFixture(t, filepath.Join(t.TempDir(), "journal.db"))
	graph := strings.Repeat("a", 64)
	j, err := OpenLogicalJournal(ctx, db, graph, "workspace", "kilo")
	if err != nil {
		t.Fatal(err)
	}
	key, err := hpke.MLKEM768X25519().GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	grant := Recipient{Node: "kilo", RecoveryFingerprint: fingerprint(key.PublicKey().Bytes()), GrantEpoch: 1}
	draft := Revision{Workspace: "workspace", Key: Key{Dataset: "connector", ID: "stable"}, Actor: "kilo", Seq: 1, Epoch: 1}
	seal := func(label string) OutgoingLogical {
		v, e := SealMetadataRevision(ctx, draft, Metadata{Kind: "fixture", Label: label}, []RecipientPublic{{Grant: grant, Public: key.PublicKey().Bytes()}}, func(context.Context, Event, Recipient) error { return nil })
		if e != nil {
			t.Fatal(e)
		}
		o, e := PrepareLogicalPublication(graph, v)
		if e != nil {
			t.Fatal(e)
		}
		return o
	}
	first := seal("Original")
	id, err := j.Enqueue(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	prior, err := j.FindCapture(ctx, draft)
	if err != nil || prior == nil || prior.ID != id || prior.Data.Manifest != first.Manifest {
		t.Fatal("exact bytes not recovered")
	}
	if _, err = j.Enqueue(ctx, seal("fork")); err == nil {
		t.Fatal("same seq accepted different ciphertext")
	}
	if _, err = j.Enqueue(ctx, first); err != nil {
		t.Fatal("exact retry rejected", err)
	}
	// The pre-slot pilot journal preserves the original encrypted outbox and
	// reconstructs its indexed reservations without resetting the cursor.
	if _, err = db.Exec(`DROP TABLE logical_journal_slots`); err != nil {
		t.Fatal(err)
	}
	j, err = OpenLogicalJournal(ctx, db, graph, "workspace", "kilo")
	if err != nil {
		t.Fatal(err)
	}
	prior, err = j.FindCapture(ctx, draft)
	if err != nil || prior == nil || prior.ID != id {
		t.Fatal("old journal migration lost pending capture")
	}
	bad := draft
	bad.Epoch = 2
	if _, err = j.FindCapture(ctx, bad); err == nil {
		t.Fatal("changed draft reused slot")
	}
}
