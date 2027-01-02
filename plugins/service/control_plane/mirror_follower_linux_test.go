//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"crypto/hpke"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	_ "github.com/glebarez/go-sqlite"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/chunkwire"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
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

type fakeMirrorSource struct {
	deltas []fakeMirrorDelta
}
type fakeMirrorDelta struct {
	scope    sqlitepages.DeltaScope
	identity sqlitepages.CipherIdentity
	body     []byte
	receipt  []byte
}

func (f *fakeMirrorSource) Next(_ context.Context, s sqlitepages.DeltaScope, g uint64) (*nodeclient.PhysicalDelivery, error) {
	for i, d := range f.deltas {
		if d.scope.Generation == g && d.scope.PreviousReceiptSHA256 == s.PreviousReceiptSHA256 {
			return &nodeclient.PhysicalDelivery{Manifest: strconv.Itoa(i), Receipt: d.receipt}, nil
		}
	}
	return nil, nil
}
func (f *fakeMirrorSource) Read(_ context.Context, d nodeclient.PhysicalDelivery) ([]byte, error) {
	i, _ := strconv.Atoi(d.Manifest)
	return bytes.Clone(f.deltas[i].body), nil
}

// End to end through the loop: source SQLite → sealed deltas with the delta key,
// delta key published as a workspace-delta envelope, mirror opens it with the
// in-memory workspace key and follows until caught up; page-for-page equal.
func TestMirrorFollowerLoopWithWorkspaceDeltaKey(t *testing.T) {
	const max, budget = 8 << 20, 64 << 10
	dir := t.TempDir()
	src, mirror := filepath.Join(dir, "source.sqlite"), filepath.Join(dir, "mirror.sqlite")
	mirrorExec(t, src, "PRAGMA page_size=4096; PRAGMA journal_mode=DELETE", "CREATE TABLE t(id INTEGER PRIMARY KEY,v TEXT)")
	for n := 0; n < 40; n++ {
		mirrorExec(t, src, "INSERT INTO t(v) VALUES('"+strings.Repeat("y", 700)+"')")
	}
	baseline, _ := os.ReadFile(src)
	if err := os.WriteFile(mirror, baseline, 0600); err != nil {
		t.Fatal(err)
	}
	ws, err := hpke.MLKEM768X25519().GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	key := bytes.Repeat([]byte{0x24}, 32)
	chain := sqlitepages.DeltaScope{Workspace: "lab", Sender: "source-a", Receiver: "source-a", Dataset: "all", KeyID: "physical-delta", KeyEpoch: 1}
	wsScope, envelope, err := snapshotstream.PrepareWorkspaceDeltaEnvelope(snapshotstream.ChunkKeyScope{Workspace: "lab", Dataset: "all", Sender: "source-a",
		Receiver: chunkwire.KeyEnvelopeWorkspace, KeyID: "physical-delta", KeyEpoch: 1, RecoveryFingerprint: provisioningHash(ws.PublicKey().Bytes())}, key, ws.PublicKey().Bytes())
	if err != nil {
		t.Fatal(err)
	}
	root := strings.Repeat("a", 64)
	source := &fakeMirrorSource{}
	prev := root
	for step, change := range []string{"UPDATE t SET v='one' WHERE id=3", "DELETE FROM t WHERE id>30", "INSERT INTO t(v) VALUES('tail')"} {
		before, _ := os.ReadFile(src)
		idx, err := sqlitepages.Index(t.Context(), bytes.NewReader(before), int64(len(before)), max, uint64(step+1))
		if err != nil {
			t.Fatal(err)
		}
		mirrorExec(t, src, change)
		target, _ := os.ReadFile(src)
		scope := chain
		scope.RootReceiptSHA256, scope.PreviousReceiptSHA256, scope.Generation = root, prev, uint64(step+2)
		var sealed bytes.Buffer
		f, _ := os.CreateTemp(dir, "seal-")
		identity, _, _, err := sqlitepages.SealIndexedDelta(t.Context(), f, key, scope, idx, idx.Image, bytes.NewReader(target), int64(len(target)), max, budget)
		if err != nil {
			t.Fatal(err)
		}
		f.Seek(0, 0)
		sealed.ReadFrom(f)
		f.Close()
		receipt := []byte(`{"receipt":` + strconv.Itoa(step) + `}`)
		source.deltas = append(source.deltas, fakeMirrorDelta{scope: scope, identity: identity, body: sealed.Bytes(), receipt: receipt})
		prev = provisioningHash(receipt)
	}
	keyReads := 0
	follower := mirrorFollower{Path: mirror, Scratch: dir, Chain: chain, Source: source, Max: max, Budget: budget,
		Decode: func(m []byte) (sqlitepages.DeltaScope, sqlitepages.CipherIdentity, error) {
			i, _ := strconv.Atoi(string(m))
			return source.deltas[i].scope, source.deltas[i].identity, nil
		},
		Key: func(ctx context.Context, s sqlitepages.DeltaScope) ([]byte, error) {
			keyReads++
			return openMirrorDeltaKey(ctx, func(context.Context, snapshotstream.KeyEnvelopeScope) ([]byte, error) {
				return bytes.Clone(envelope), nil
			}, wsScope, ws)
		},
		Authorize: func(context.Context, sqlitepages.DeltaScope, sqlitepages.CipherIdentity) error { return nil },
		Fence:     func(_ context.Context, _ string, swap func() error) error { return swap() },
	}
	head, err := mirrorBaselineHead(t.Context(), mirror, root, max)
	if err != nil {
		t.Fatal(err)
	}
	for applied := true; applied; {
		if head, applied, err = follower.Step(t.Context(), head); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := os.ReadFile(mirror)
	want, _ := os.ReadFile(src)
	if !bytes.Equal(got, want) || head.Generation != 4 || head.ReceiptSHA256 != prev || keyReads != 3 {
		t.Fatalf("mirror not caught up: gen=%d equal=%v keyReads=%d", head.Generation, bytes.Equal(got, want), keyReads)
	}
	// Wrong workspace key: the step fails with a reason, the mirror is untouched.
	other, _ := hpke.MLKEM768X25519().GenerateKey()
	follower.Key = func(ctx context.Context, s sqlitepages.DeltaScope) ([]byte, error) {
		return openMirrorDeltaKey(ctx, func(context.Context, snapshotstream.KeyEnvelopeScope) ([]byte, error) {
			return bytes.Clone(envelope), nil
		}, wsScope, other)
	}
	start, _ := mirrorBaselineHead(t.Context(), mirror, root, max)
	source.deltas[0].scope.PreviousReceiptSHA256 = root
	if _, _, err = follower.Step(t.Context(), start); !errors.Is(err, errMirrorKey) {
		t.Fatalf("wrong workspace key: %v", err)
	}
	if after, _ := os.ReadFile(mirror); !bytes.Equal(after, want) {
		t.Fatal("failed step changed the mirror")
	}
}
