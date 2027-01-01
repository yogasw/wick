//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/glebarez/go-sqlite"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/sqlitepages"
)

func mirrorExec(t *testing.T, path string, stmts ...string) {
	t.Helper()
	db, e := sql.Open("sqlite", path)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	for _, s := range stmts {
		if _, e = db.Exec(s); e != nil {
			t.Fatal(e)
		}
	}
}

func TestMirrorFollowerAppliesSourceDeltasPageForPage(t *testing.T) {
	const max, budget = 8 << 20, 64 << 10
	dir := t.TempDir()
	src, mirror := filepath.Join(dir, "source.sqlite"), filepath.Join(dir, "mirror.sqlite")
	mirrorExec(t, src, "PRAGMA page_size=4096; PRAGMA journal_mode=DELETE", "CREATE TABLE t(id INTEGER PRIMARY KEY,v TEXT)")
	for n := 0; n < 50; n++ {
		mirrorExec(t, src, "INSERT INTO t(v) VALUES('"+strings.Repeat("x", 900)+"')")
	}
	baseline, e := os.ReadFile(src)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(mirror, baseline, 0600); e != nil { // restored baseline
		t.Fatal(e)
	}
	root := strings.Repeat("a", 64)
	head, e := mirrorBaselineHead(t.Context(), mirror, root, max)
	if e != nil {
		t.Fatal(e)
	}
	key := bytes.Repeat([]byte{0x42}, 32)
	authorize := func(context.Context, sqlitepages.DeltaScope, sqlitepages.CipherIdentity) error { return nil }
	fenced := 0
	fence := func(_ context.Context, _ string, swap func() error) error { fenced++; return swap() }
	prev := root
	for step, change := range []string{"UPDATE t SET v='changed-one' WHERE id=7", "DELETE FROM t WHERE id>40", "INSERT INTO t(v) VALUES('appended')"} {
		before, _ := os.ReadFile(src)
		idx, e := sqlitepages.Index(t.Context(), bytes.NewReader(before), int64(len(before)), max, uint64(step+1))
		if e != nil {
			t.Fatal(e)
		}
		mirrorExec(t, src, change)
		target, _ := os.ReadFile(src)
		scope := sqlitepages.DeltaScope{Workspace: "lab", Sender: "source-a", Receiver: "source-a", Dataset: "all", KeyID: "physical-delta", KeyEpoch: 1,
			RootReceiptSHA256: root, PreviousReceiptSHA256: prev, Generation: uint64(step + 2)}
		sealed, e := os.CreateTemp(dir, "delta-")
		if e != nil {
			t.Fatal(e)
		}
		identity, _, _, e := sqlitepages.SealIndexedDelta(t.Context(), sealed, key, scope, idx, idx.Image, bytes.NewReader(target), int64(len(target)), max, budget)
		if e != nil {
			t.Fatal(e)
		}
		receipt := strings.Repeat(string("bcd"[step]), 64)
		d := mirrorDelta{Sealed: sealed, Identity: identity, Scope: scope, ReceiptSHA256: receipt, Key: key}
		if step == 0 {
			// Out-of-order and other-lineage deltas are refused with reasons.
			bad := d
			bad.Scope.Generation = 5
			if _, e = applyMirrorDelta(t.Context(), mirror, head, bad, authorize, fence, max, budget); !errors.Is(e, errMirrorOrder) {
				t.Fatalf("out of order accepted: %v", e)
			}
			bad = d
			bad.Scope.RootReceiptSHA256 = strings.Repeat("f", 64)
			if _, e = applyMirrorDelta(t.Context(), mirror, head, bad, authorize, fence, max, budget); !errors.Is(e, errMirrorLineage) {
				t.Fatalf("other lineage accepted: %v", e)
			}
		}
		if head, e = applyMirrorDelta(t.Context(), mirror, head, d, authorize, fence, max, budget); e != nil {
			t.Fatalf("step %d: %v", step, e)
		}
		sealed.Close()
		got, _ := os.ReadFile(mirror)
		if !bytes.Equal(got, target) {
			t.Fatalf("step %d: mirror differs from source (%d vs %d bytes)", step, len(got), len(target))
		}
		prev = receipt
	}
	if fenced != 3 || head.Generation != 4 || head.ReceiptSHA256 != prev {
		t.Fatalf("head=%+v fenced=%d", head, fenced)
	}
	// A new rebaseline switches the lineage; old-lineage deltas are refused.
	next, e := mirrorBaselineHead(t.Context(), mirror, strings.Repeat("e", 64), max)
	if e != nil || next.Lineage == head.Lineage || next.Generation != 1 {
		t.Fatalf("lineage switch failed: %+v %v", next, e)
	}
}
