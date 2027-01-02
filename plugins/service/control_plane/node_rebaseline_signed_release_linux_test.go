//go:build linux && !android

package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
)

func TestExpiredSignedCompleteAttemptAsksAuthorityOnlyInAutoReleaseMode(t *testing.T) {
	state := t.TempDir()
	if e := os.Chmod(state, 0700); e != nil {
		t.Fatal(e)
	}
	dir, lock, e := nodeState(state)
	if e != nil {
		t.Fatal(e)
	}
	defer dir.Close()
	defer lock.Close()
	op, proposal := strings.Repeat("a", 64), strings.Repeat("f", 64)
	cfg := loadedPhysical{root: baselineRootAnchor{Workspace: "ws", NodeID: "node", GraphID: strings.Repeat("b", 64)}, digest: strings.Repeat("c", 64)}
	cfg.policy.Remote.BaselineManifestSHA256 = strings.Repeat("d", 64)
	cfg.policy.Remote.ExpiresAt = 500
	cfg.policy.Source.Capture.ExpectedSchema = strings.Repeat("e", 64)
	target := cfg.policy.Source.Capture.ExpectedSchema
	p := rebaselinePreparation{Format: rebaselinePreparationFormat, OperationID: op, Workspace: "ws", NodeID: "node",
		GraphID: cfg.root.GraphID, PriorPhysicalProvisionSHA256: cfg.digest, PriorManifestSHA256: cfg.policy.Remote.BaselineManifestSHA256,
		PriorChain: cfg.policy.Remote.Chain, IssuedAt: 100, ExpiresAt: 200}
	raw, _ := json.Marshal(p)
	if nodePublish(dir, rebaselinePreparationFile, raw) != nil {
		t.Fatal("retain fixture")
	}
	child, e := ensureRebaselineAttemptChild(dir, op)
	if e != nil {
		t.Fatal(e)
	}
	defer child.Close()
	refRaw, _ := json.Marshal(nodeclient.RebaselineSourceProposalResult{ProposalSHA256: proposal, Status: "awaiting-owner"})
	// Synthetic signed + completed staged source (the live case).
	for name, body := range map[string][]byte{rebaselineSourceProposalFile: refRaw, productionBundleFile: []byte("synthetic signed evidence"),
		rebaselineSourceCompletedFile: []byte("{}")} {
		if nodePublish(child, name, body) != nil {
			t.Fatal("fixture", name)
		}
	}
	status, calls := "retained", 0
	recover := func(context.Context, []byte) (nodeclient.RebaselineExpiredRecovery, error) {
		calls++
		return nodeclient.RebaselineExpiredRecovery{Status: status, OperationID: op,
			PreparationSHA256: nodeclient.RebaselinePreparationSHA256(raw), ProposalSHA256: proposal}, nil
	}
	// Default (manual) mode: local signed evidence still blocks any request.
	if _, e = recordExpiredRecoveryMode(t.Context(), child, p, target, "", recover, 200, false); e == nil || calls != 0 {
		t.Fatalf("manual mode asked the authority: %v calls=%d", e, calls)
	}
	// Auto release mode: asks; a retained answer is recorded, nothing rotates.
	r, e := recordExpiredRecoveryMode(t.Context(), child, p, target, "", recover, 200, true)
	if e != nil || calls != 1 || r.Decision.Status != "retained" || r.NextOperationID != "" {
		t.Fatalf("retained answer: %v %+v calls=%d", e, r, calls)
	}
	pending := rebaselineAttempt{OperationID: op, TargetSchema: target, Preparation: &p}
	if w := rebaselineReleasePending(child, pending, errRebaselinePending, time.Now()); !rebaselinePollSoon(w) || !strings.Contains(w.Error(), "rebaseline_release_pending") {
		t.Fatalf("retained release must poll every minute: %v", w)
	}
	if w := rebaselineReleasePending(child, pending, errRebaselinePending, time.Now().Add(rebaselineActivationFastWindow+time.Minute)); rebaselinePollSoon(w) || !strings.Contains(w.Error(), "rebaseline_release_pending_slow") {
		t.Fatalf("release poll must slow down after the window: %v", w)
	}
	if w := rebaselineReleasePending(child, pending, errRebaselineSource, time.Now()); rebaselinePollSoon(w) || !strings.Contains(w.Error(), "rebaseline_retry_link_pending") {
		t.Fatalf("hard error must keep its reason and cadence: %v", w)
	}
	// Asked again while retained; the authority now releases it.
	status = "expired-unsigned-abandoned"
	r, e = recordExpiredRecoveryMode(t.Context(), child, p, target, "", recover, 200, true)
	if e != nil || calls != 2 || r.Decision.Status != status || r.NextOperationID != retryRebaselineOperation(p, r.Decision.PreparationSHA256) {
		t.Fatalf("release not recorded: %v %+v calls=%d", e, r, calls)
	}
	if !r.SignedRelease {
		t.Fatal("signed release marker missing")
	}
	// An abandonment, once recorded, is never asked again.
	if again, e := recordExpiredRecoveryMode(t.Context(), child, p, target, "", recover, 200, true); e != nil || calls != 2 || *again != *r {
		t.Fatalf("abandonment repeated: %v calls=%d", e, calls)
	}
	attempt, e := resolveRebaselineAttempt(state, cfg)
	if e != nil || attempt.OperationID == op || attempt.PreviousPreparation == nil {
		t.Fatalf("next attempt not linked: %v %+v", e, attempt)
	}
	// A local activation selector for the released operation blocks the link.
	if e = os.WriteFile(filepath.Join(state, rebaselineActiveFile), []byte(`{"operationId":"`+op+`"}`), 0o600); e != nil {
		t.Fatal(e)
	}
	if _, e = resolveRebaselineAttempt(state, cfg); e == nil {
		t.Fatal("locally activated operation must not link a retry")
	}
}

func TestLocalActivationSelectorBlocksSignedRelease(t *testing.T) {
	state := t.TempDir()
	op := strings.Repeat("a", 64)
	if rebaselineActivatedLocally(state, op) {
		t.Fatal("no selector must not count as activated")
	}
	if e := os.WriteFile(filepath.Join(state, rebaselineActiveFile), []byte(`{"operationId":"`+strings.Repeat("b", 64)+`"}`), 0o600); e != nil {
		t.Fatal(e)
	}
	if rebaselineActivatedLocally(state, op) {
		t.Fatal("a selector for another operation must not block")
	}
	if e := os.WriteFile(filepath.Join(state, rebaselineActiveFile), []byte(`{"operationId":"`+op+`"}`), 0o600); e != nil {
		t.Fatal(e)
	}
	if !rebaselineActivatedLocally(state, op) {
		t.Fatal("a selector naming this operation must block release")
	}
}
