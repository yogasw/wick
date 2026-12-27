//go:build linux && !android

package main

import (
	"context"
	"encoding/json"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRebaselineSupervisorPendingFence(t *testing.T) {
	state := t.TempDir()
	pending, e := rebaselineSourcePending(state)
	if e != nil || pending {
		t.Fatal("unconfigured idle source must not poll")
	}
	if e = os.WriteFile(filepath.Join(state, rebaselinePreparationFile), []byte("bad"), 0600); e != nil {
		t.Fatal(e)
	}
	if pending, e = rebaselineSourcePending(state); e != nil || !pending {
		t.Fatal("corrupt pending selection must fence writes")
	}
	if e = os.WriteFile(filepath.Join(state, rebaselineActiveFile), []byte("bad"), 0600); e != nil {
		t.Fatal(e)
	}
	if pending, e = rebaselineSourcePending(state); e != nil || pending {
		t.Fatal("active selector must be validated by ordinary loader, not fallback")
	}
}

func TestRebaselineSupervisorCompletionIsExact(t *testing.T) {
	state := t.TempDir()
	if e := os.Chmod(state, 0700); e != nil {
		t.Fatal(e)
	}
	dir, e := openNodeStateDirectory(state)
	if e != nil {
		t.Fatal(e)
	}
	defer dir.Close()
	op, digest := strings.Repeat("a", 64), strings.Repeat("b", 64)
	if complete, e := rebaselineSourceCompletedLocally(dir, op, digest); e != nil || complete {
		t.Fatal("missing completion must not authorize")
	}
	m := rebaselineSourceCompleted{op, digest, strings.Repeat("c", 64), strings.Repeat("d", 64)}
	raw, _ := json.Marshal(m)
	if e = nodePublish(dir, rebaselineSourceCompletedFile, raw); e != nil {
		t.Fatal(e)
	}
	if complete, e := rebaselineSourceCompletedLocally(dir, op, digest); e != nil || !complete {
		t.Fatal("retained exact completion must suppress repeat upload")
	}
	if complete, e := rebaselineSourceCompletedLocally(dir, op, op); e == nil || complete {
		t.Fatal("foreign proposal completion accepted")
	}
}

func TestRebaselineValidatorSupervisorHintBoundToOptInAndScope(t *testing.T) {
	enabled := "false"
	c := newPairingController(func(string) string { return enabled }, nil)
	s := pairingStatus{State: "state", Fingerprint: "proof", NodeID: "recipient", Enrolled: true}
	a := nodeclient.RebaselineValidationAssignment{OperationID: strings.Repeat("a", 64), ProposalSHA256: strings.Repeat("b", 64)}
	c.rebaselineAssignment = &a
	c.rebaselineAssignmentScope = pairScope(s)
	if got, _ := c.rebaselineValidationFor(s); got != nil {
		t.Fatal("disabled validator selected")
	}
	enabled = "true"
	other := s
	other.NodeID = "source"
	if got, _ := c.rebaselineValidationFor(other); got != nil {
		t.Fatal("other device used recipient assignment")
	}
	if got, done := c.rebaselineValidationFor(s); got == nil || *got != a || done {
		t.Fatal("exact current assignment not selected")
	}
	c.rebaselineCompleted = &a
	if got, done := c.rebaselineValidationFor(s); got == nil || !done {
		t.Fatal("acknowledged exact report not suppressed")
	}
	c.rebaselineAssignment = nil
	if got, _ := c.rebaselineValidationFor(s); got != nil {
		t.Fatal("withdrawn assignment selected")
	}
}

func TestStagedBaselineRequestChecksQuotaBoundaries(t *testing.T) {
	ctx := t.Context()
	full, local := 0, 0
	f := func(context.Context) error { full++; return nil }
	l := func(context.Context) error { local++; return nil }
	for _, action := range []string{"receipt", "begin", "local-spool", "status", "stage", "promote", "verify", "ensure", "ensure_range", "commit", "unknown"} {
		if e := baselineDeliveryCurrent(ctx, action, true, f, l); e != nil {
			t.Fatal(e)
		}
	}
	if full != 4 || local != 7 {
		t.Fatalf("staged redundant checks: full=%d local=%d", full, local)
	}
	if e := baselineDeliveryCurrent(ctx, "ensure", false, f, l); e != nil || full != 5 {
		t.Fatal("legacy current check changed")
	}
	denied := func(context.Context) error { return errRebaselineSource }
	if e := baselineDeliveryCurrent(ctx, "ensure", true, f, denied); e == nil {
		t.Fatal("staged local revocation bypass")
	}
	full, local = 0, 0
	for _, action := range []string{"receipt", "begin"} {
		if e := baselineDeliveryCurrent(ctx, action, true, f, l); e != nil {
			t.Fatal(e)
		}
	}
	for i := 0; i < 154; i++ {
		for _, action := range []string{"local-spool", "ensure"} {
			if e := baselineDeliveryCurrent(ctx, action, true, f, l); e != nil {
				t.Fatal(e)
			}
		}
	}
	if e := baselineDeliveryCurrent(ctx, "commit", true, f, l); e != nil || full != 3 || local != 308 {
		t.Fatalf("154-chunk dispatch: full=%d local=%d", full, local)
	}
	if e := baselineDeliveryCurrent(ctx, "commit", true, denied, l); e == nil {
		t.Fatal("staged commit current authority bypass")
	}
}
