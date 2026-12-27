//go:build linux && !android

package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
)

func TestExpiredRebaselineRetainedAndLocalSignedEvidence(t *testing.T) {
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
	op := strings.Repeat("a", 64)
	cfg := loadedPhysical{root: baselineRootAnchor{Workspace: "ws", NodeID: "node", GraphID: strings.Repeat("b", 64)}, digest: strings.Repeat("c", 64)}
	cfg.policy.Remote.BaselineManifestSHA256 = strings.Repeat("d", 64)
	cfg.policy.Remote.ExpiresAt = 500
	cfg.policy.Source.Capture.ExpectedSchema = strings.Repeat("e", 64)
	p := rebaselinePreparation{Format: rebaselinePreparationFormat, OperationID: op, Workspace: "ws", NodeID: "node",
		GraphID: cfg.root.GraphID, PriorPhysicalProvisionSHA256: cfg.digest, PriorManifestSHA256: cfg.policy.Remote.BaselineManifestSHA256,
		PriorChain: cfg.policy.Remote.Chain, IssuedAt: 100, ExpiresAt: 200}
	raw, e := json.Marshal(p)
	if e != nil || nodePublish(dir, rebaselinePreparationFile, raw) != nil {
		t.Fatal("retain fixture")
	}
	child, e := ensureRebaselineAttemptChild(dir, op)
	if e != nil {
		t.Fatal(e)
	}
	defer child.Close()
	proposal := strings.Repeat("f", 64)
	calls := 0
	recover := func(ctx context.Context, b []byte) (nodeclient.RebaselineExpiredRecovery, error) {
		calls++
		return nodeclient.RebaselineExpiredRecovery{Status: "retained", OperationID: op,
			PreparationSHA256: nodeclient.RebaselinePreparationSHA256(raw), ProposalSHA256: proposal}, nil
	}
	refRaw, _ := json.Marshal(nodeclient.RebaselineSourceProposalResult{ProposalSHA256: strings.Repeat("1", 64), Status: "awaiting-owner"})
	if e = nodePublish(child, rebaselineSourceProposalFile, refRaw); e != nil {
		t.Fatal(e)
	}
	if _, e = recordExpiredRecovery(t.Context(), child, p, cfg.policy.Source.Capture.ExpectedSchema, recover, 200); e == nil {
		t.Fatal("mismatched local exact proposal accepted")
	}
	// Synthetic fixture setup only: preserve contradictory signed evidence,
	// ensure no request would abandon and no next attempt can be created.
	if e = nodePublish(child, productionBundleFile, []byte("synthetic signed evidence")); e != nil {
		t.Fatal(e)
	}
	if _, e = recordExpiredRecovery(t.Context(), child, p, cfg.policy.Source.Capture.ExpectedSchema, recover, 200); e == nil || calls != 1 {
		t.Fatal("local signed evidence triggered abandon request", e, calls)
	}
	attempt, e := resolveRebaselineAttempt(state, cfg)
	if e != nil || attempt.OperationID != op || attempt.Recovery != nil {
		t.Fatal("ambiguous selection rotated", e)
	}
	// A separate isolated synthetic operation without local signed artifacts
	// receives an exact authority-retained response, not a retry.
	other := t.TempDir()
	if e := os.Chmod(other, 0700); e != nil {
		t.Fatal(e)
	}
	otherDir, otherLock, e := nodeState(other)
	if e != nil {
		t.Fatal(e)
	}
	defer otherDir.Close()
	defer otherLock.Close()
	if e = nodePublish(otherDir, rebaselinePreparationFile, raw); e != nil {
		t.Fatal(e)
	}
	otherChild, e := ensureRebaselineAttemptChild(otherDir, op)
	if e != nil {
		t.Fatal(e)
	}
	defer otherChild.Close()
	r, e := recordExpiredRecovery(t.Context(), otherChild, p, cfg.policy.Source.Capture.ExpectedSchema, recover, 200)
	if e != nil || r.NextOperationID != "" || r.Decision.Status != "retained" {
		t.Fatal("retained response rotated", e)
	}
	attempt, e = resolveRebaselineAttempt(other, cfg)
	if e != nil || attempt.OperationID != op || attempt.Recovery == nil || attempt.Recovery.Decision.ProposalSHA256 != proposal {
		t.Fatal("retained exact reference missing", e)
	}
	if _, e = os.Stat(filepath.Join(other, "rebaseline-"+retryRebaselineOperation(p, r.Decision.PreparationSHA256))); !os.IsNotExist(e) {
		t.Fatal("retained operation created new attempt")
	}
}
