//go:build linux && !android

package main

import (
	"context"
	"encoding/json"
	"errors"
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

func TestExpiredRebaselineLinkedRetryDepthBound(t *testing.T) {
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
	cfg := loadedPhysical{root: baselineRootAnchor{Workspace: "ws", NodeID: "node", GraphID: strings.Repeat("b", 64)}, digest: strings.Repeat("c", 64)}
	cfg.policy.Remote.BaselineManifestSHA256 = strings.Repeat("d", 64)
	cfg.policy.Remote.ExpiresAt = 10000
	cfg.policy.Source.Capture.ExpectedSchema = strings.Repeat("e", 64)
	op := strings.Repeat("a", 64)
	p := rebaselinePreparation{
		Format: rebaselinePreparationFormat, OperationID: op, Workspace: "ws", NodeID: "node",
		GraphID: cfg.root.GraphID, PriorPhysicalProvisionSHA256: cfg.digest, PriorManifestSHA256: cfg.policy.Remote.BaselineManifestSHA256,
		PriorChain: cfg.policy.Remote.Chain, SnapshotID: "rb-" + op, KeyID: "rb-data-" + op, DeltaKeyID: "rb-delta-" + op,
		KeyEpoch: 2, DeltaKeyEpoch: 2, PolicyEpoch: 2, LocalRecoveryFingerprint: strings.Repeat("1", 64), WorkspaceRecoveryFingerprint: strings.Repeat("2", 64),
		IssuedAt: 100, ExpiresAt: 200,
	}
	publish := func(d *os.File, p rebaselinePreparation) []byte {
		t.Helper()
		raw, err := json.Marshal(p)
		if err != nil || nodePublish(d, rebaselinePreparationFile, raw) != nil {
			t.Fatal("retain exact fixture preparation", err)
		}
		return raw
	}
	initial := publish(dir, p)
	calls := 0
	for depth := 0; depth < 4; depth++ {
		attempt, err := resolveRebaselineAttempt(state, cfg)
		if err != nil || attempt.Depth != depth || attempt.OperationID != p.OperationID || attempt.Preparation == nil || *attempt.Preparation != p {
			t.Fatalf("depth %d not resolved: %v", depth, err)
		}
		child, err := ensureRebaselineAttemptChild(dir, p.OperationID)
		if err != nil {
			t.Fatal(err)
		}
		current := p
		r, err := recordExpiredRecovery(t.Context(), child, current, attempt.TargetSchema,
			func(_ context.Context, body []byte) (nodeclient.RebaselineExpiredRecovery, error) {
				calls++
				return nodeclient.RebaselineExpiredRecovery{Status: "expired-unsigned-abandoned", OperationID: current.OperationID,
					PreparationSHA256: nodeclient.RebaselinePreparationSHA256(body)}, nil
			}, current.ExpiresAt)
		child.Close()
		if err != nil || r.NextOperationID == current.OperationID {
			t.Fatalf("depth %d exact unsigned link rejected: %v", depth, err)
		}
		next, err := linkedRetryAfterRecovery(t.Context(), state, cfg, attempt)
		if err != nil || next.Depth != depth+1 || next.OperationID != r.NextOperationID || next.Preparation != nil {
			t.Fatalf("depth %d did not select exactly one new child: %v", depth, err)
		}
		p.OperationID = next.OperationID
		p.SnapshotID, p.KeyID, p.DeltaKeyID = "rb-"+p.OperationID, "rb-data-"+p.OperationID, "rb-delta-"+p.OperationID
		p.IssuedAt, p.ExpiresAt = current.ExpiresAt, current.ExpiresAt+100
		nextChild, err := ensureRebaselineAttemptChild(dir, p.OperationID)
		if err != nil {
			t.Fatal(err)
		}
		publish(nextChild, p)
		nextChild.Close()
	}
	final, err := resolveRebaselineAttempt(state, cfg)
	if err != nil || final.Depth != 4 || final.OperationID != p.OperationID || calls != 4 || final.Recovery != nil {
		t.Fatal("exact four linked retries not retained", err, calls)
	}
	child, err := ensureRebaselineAttemptChild(dir, p.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	defer child.Close()
	// The managed source must reject another abandonment before it could
	// consult the nil authority transport. All four previous links persist.
	if err = recoverManagedExpiredRebaseline(t.Context(), nodeOptions{}, dir, child, nodePinned{}, cfg.root.NodeID, nil, cfg, final); !errors.Is(err, errRebaselinePending) {
		t.Fatal("depth four dispatched a fifth recovery", err)
	}
	if existing, err := readExpiredRecovery(child, p, final.TargetSchema); err != nil || existing != nil {
		t.Fatal("fifth recovery marker created", err)
	}
	// An unexpected but otherwise canonical fifth link on disk is also
	// fenced by the resolver. Fixture only: never call a real authority.
	body, _ := json.Marshal(p)
	digest := nodeclient.RebaselinePreparationSHA256(body)
	extra := rebaselineExpiredRecoveryRecord{Decision: nodeclient.RebaselineExpiredRecovery{
		Status: "expired-unsigned-abandoned", OperationID: p.OperationID, PreparationSHA256: digest,
	}, TargetSchemaSHA256: final.TargetSchema, NextOperationID: retryRebaselineOperation(p, digest)}
	raw, _ := json.Marshal(extra)
	if err = nodePublish(child, rebaselineExpiredRecoveryFile, raw); err != nil {
		t.Fatal(err)
	}
	if _, err = resolveRebaselineAttempt(state, cfg); !errors.Is(err, errRebaselinePending) {
		t.Fatal("resolver accepted fifth linked retry", err)
	}
	if _, err = os.Stat(filepath.Join(state, "rebaseline-"+extra.NextOperationID)); !os.IsNotExist(err) {
		t.Fatal("fifth attempt directory created", err)
	}
	// Remove only the synthetic unapproved extra record; an exact authorized
	// continuation must preserve every earlier link and still be terminal.
	if err = os.Remove(filepath.Join(child.Name(), rebaselineExpiredRecoveryFile)); err != nil {
		t.Fatal(err)
	}
	grant := strings.Repeat("9", 64)
	approval, e := continuationApprovalFor(p, final.TargetSchema, grant, 9000)
	if e != nil {
		t.Fatal(e)
	}
	if e = continuationRequestReady(child, approval, 9000); !errors.Is(e, errRebaselinePending) {
		t.Fatal("expired unused grant accepted", e)
	}
	if e = continuationRequestReady(child, approval, 8999); e != nil {
		t.Fatal(e)
	}
	if e = continuationRequestReady(child, approval, 9001); e != nil {
		t.Fatal("bounded idempotent replay denied", e)
	}
	if e = continuationRequestReady(child, approval, 9300); !errors.Is(e, errRebaselinePending) {
		t.Fatal("unbounded replay", e)
	}
	bad := approval
	bad.ContinuationGrantSHA256 = strings.Repeat("8", 64)
	if e = continuationRequestReady(child, bad, 8999); !errors.Is(e, errRebaselinePending) {
		t.Fatal("changed grant accepted", e)
	}
	ret := func(_ context.Context, b []byte) (nodeclient.RebaselineExpiredRecovery, error) {
		return nodeclient.RebaselineExpiredRecovery{Status: "expired-unsigned-abandoned", OperationID: p.OperationID, PreparationSHA256: nodeclient.RebaselinePreparationSHA256(b), ProposalSHA256: strings.Repeat("7", 64), ContinuationGrantSHA256: grant, ContinuationGrantExpiresAt: 9000}, nil
	}
	if _, e = recordExpiredRecoveryGrant(t.Context(), child, p, final.TargetSchema, bad.ContinuationGrantSHA256, ret, p.ExpiresAt); e == nil {
		t.Fatal("wrong grant response accepted")
	}
	cont, e := recordExpiredRecoveryGrant(t.Context(), child, p, final.TargetSchema, grant, ret, p.ExpiresAt)
	if e != nil {
		t.Fatal(e)
	}
	next, e := linkedRetryAfterRecovery(t.Context(), state, cfg, final)
	if e != nil || next.Depth != 5 || next.ContinuationApproval == nil || *next.ContinuationApproval != approval || next.OperationID != cont.NextOperationID || next.OperationID == retryRebaselineOperation(p, digest) {
		t.Fatal("exact one continuation link rejected", e)
	}
	anchor := rebaselineSourceAnchor{RetryContinuationApproval: &approval}
	if !rebaselineAnchorMatchesAttempt(state, cfg, next.OperationID, final.TargetSchema, anchor) {
		t.Fatal("exact anchor missing")
	}
	anchor.RetryContinuationApproval = nil
	if rebaselineAnchorMatchesAttempt(state, cfg, next.OperationID, final.TargetSchema, anchor) {
		t.Fatal("revoked grant accepted")
	}
	anchor.RetryContinuationApproval = &bad
	if rebaselineAnchorMatchesAttempt(state, cfg, next.OperationID, final.TargetSchema, anchor) {
		t.Fatal("altered grant accepted")
	}
	p.OperationID = next.OperationID
	p.SnapshotID, p.KeyID, p.DeltaKeyID = "rb-"+p.OperationID, "rb-data-"+p.OperationID, "rb-delta-"+p.OperationID
	p.IssuedAt, p.ExpiresAt = p.ExpiresAt, p.ExpiresAt+100
	nextDir, e := ensureRebaselineAttemptChild(dir, p.OperationID)
	if e != nil {
		t.Fatal(e)
	}
	defer nextDir.Close()
	publish(nextDir, p)
	terminal, e := resolveRebaselineAttempt(state, cfg)
	if e != nil || terminal.Depth != 5 {
		t.Fatal("terminal continuation missing", e)
	}
	if e = recoverManagedExpiredRebaseline(t.Context(), nodeOptions{}, dir, nextDir, nodePinned{}, cfg.root.NodeID, nil, cfg, terminal); !errors.Is(e, errRebaselinePending) {
		t.Fatal("continuation attempted sixth recovery", e)
	}
	saved, err := os.ReadFile(filepath.Join(state, rebaselinePreparationFile))
	if err != nil || string(saved) != string(initial) {
		t.Fatal("original durable write fence removed or changed", err)
	}
}
