//go:build linux && !android

package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/sqlitepages"
)

func testActiveSelection(t *testing.T, op string) []byte {
	t.Helper()
	activation, _ := json.Marshal(map[string]any{"body": map[string]any{"operationId": op}, "signature": "x"})
	raw, e := json.Marshal(nodeclient.RebaselineSourceActivation{Approval: json.RawMessage(`{}`), Activation: activation, Finalized: true})
	if e != nil {
		t.Fatal(e)
	}
	return raw
}

func TestClassifyActivePhysicalErrorNamesStaleActivatedBase(t *testing.T) {
	state := t.TempDir()
	op := strings.Repeat("a", 64)
	root := strings.Repeat("b", 64)
	var target loadedPhysical
	target.state = filepath.Join(state, "rebaseline-"+op)
	target.policy.JournalDir = filepath.Join(target.state, "physical-chain")
	target.policy.MaxChangedBytes = 4096
	target.policy.Remote.Chain.RootReceiptSHA256 = root

	budget := errors.New("tick: " + sqlitepages.ErrDeltaBudget.Error())
	budget = errors.Join(budget, sqlitepages.ErrDeltaBudget)
	got := classifyActivePhysicalError(target, state, budget)
	if !errors.Is(got, errActiveBaselineBehind) || !errors.Is(got, sqlitepages.ErrDeltaBudget) {
		t.Fatalf("activated target budget error not classified: %v", got)
	}
	if reasonCode(got) != "rebaseline_active_base_behind" {
		t.Fatalf("reason code = %q", reasonCode(got))
	}
	for _, want := range []string{root[:12], op[:12], target.policy.JournalDir, "4096-byte"} {
		if !strings.Contains(got.Error(), want) {
			t.Fatalf("reason %q missing %q", got, want)
		}
	}

	// The original chain keeps its layout-review path and managed rebaseline trigger.
	orig := target
	orig.state = state
	if got := classifyActivePhysicalError(orig, state, sqlitepages.ErrDeltaBudget); got != sqlitepages.ErrDeltaBudget {
		t.Fatalf("original chain budget error relabelled: %v", got)
	}
	// Only the changed-page budget is relabelled; other failures pass through.
	for _, e := range []error{nil, sqlitepages.ErrVerifiedSchemaDrift, errPhysicalProvision, errPhysicalPreflight} {
		if got := classifyActivePhysicalError(target, state, e); got != e {
			t.Fatalf("error %v changed to %v", e, got)
		}
	}
}

func TestActiveBaselineBehindIsNotLayoutReview(t *testing.T) {
	if code := physicalRuntimeCode(true, physicalStatusActiveBehind); code != "paused" {
		t.Fatalf("runtime code = %q, want paused", code)
	}
	if code := physicalRuntimeCode(true, "Review baseline layout"); code != "layout-review" {
		t.Fatalf("layout review code changed: %q", code)
	}
	if _, ok := runtimeStatusCodes["physicalDelta"]["paused"]; !ok {
		t.Fatal("paused must be a shared Gate code")
	}
}

func TestActiveRebaselineChainDirUsesActivatedOperation(t *testing.T) {
	state := t.TempDir()
	op := strings.Repeat("c", 64)
	if _, _, e := activeRebaselineChainDir(state); e == nil {
		t.Fatal("missing selector accepted")
	}
	write := func(raw []byte) {
		t.Helper()
		if e := os.WriteFile(filepath.Join(state, rebaselineActiveFile), raw, 0o600); e != nil {
			t.Fatal(e)
		}
	}
	write(testActiveSelection(t, op))
	if _, _, e := activeRebaselineChainDir(state); e == nil || reasonCode(e) != "rebaseline_active_child_missing" {
		t.Fatalf("missing child: %v", e)
	}
	if e := os.Mkdir(filepath.Join(state, "rebaseline-"+op), 0o700); e != nil {
		t.Fatal(e)
	}
	dir, gotOp, e := activeRebaselineChainDir(state)
	if e != nil || gotOp != op || dir != filepath.Join(state, "rebaseline-"+op, "physical-chain") {
		t.Fatalf("dir=%q op=%q err=%v", dir, gotOp, e)
	}
	write(testActiveSelection(t, "../escape"))
	if _, _, e := activeRebaselineChainDir(state); e == nil || reasonCode(e) != "rebaseline_active_operation_invalid" {
		t.Fatalf("invalid operation: %v", e)
	}
	write([]byte("{}"))
	if _, _, e := activeRebaselineChainDir(state); e == nil || reasonCode(e) != "rebaseline_active_unreadable" {
		t.Fatalf("unreadable selector: %v", e)
	}
}
