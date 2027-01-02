//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"crypto/hpke"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yogasw/wick/internal/pqwrap"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
)

func TestRebaselineEnvelopePreparationRetainsOldAndStagesExactFreshKey(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(root, "state")
	cust := filepath.Join(root, "custody")
	for _, p := range []string{state, cust} {
		if err := os.Mkdir(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	dir, lock, err := nodeState(state)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	defer lock.Close()
	source, err := hpke.MLKEM768X25519().GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := hpke.MLKEM768X25519().GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	localPublic, localPrivate, workspacePublic := filepath.Join(cust, localRecoveryPublic), filepath.Join(cust, localRecoveryPrivate), filepath.Join(root, "workspace.pub")
	priv, err := source.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	defer clear(priv)
	for name, b := range map[string][]byte{localPublic: source.PublicKey().Bytes(), localPrivate: priv, workspacePublic: workspace.PublicKey().Bytes()} {
		if err = os.WriteFile(name, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	localFP, workspaceFP := provisioningHash(source.PublicKey().Bytes()), provisioningHash(workspace.PublicKey().Bytes())
	o := nodeOptions{state: state, credential: filepath.Join(root, "credential")}
	old := o
	old.envelopeKeyID = "original-snapshot"
	old.envelopeEpoch = 1
	old.recoveryPublic = localPublic
	old.recoveryFingerprint = localFP
	if err = prepareNativeBaselineEnvelope(old, dir, "ws", "node", io.Discard); err != nil {
		t.Fatal(err)
	}
	old.workspaceRecovery = true
	old.recoveryPublic = workspacePublic
	old.sourceRecoveryPrivate = localPrivate
	old.recoveryFingerprint = workspaceFP
	if err = prepareNativeBaselineEnvelope(old, dir, "ws", "node", io.Discard); err != nil {
		t.Fatal(err)
	}
	oldLocal, err := readPreparedBaselineEnvelope(state, "ws", "node")
	if err != nil {
		t.Fatal(err)
	}
	defer clear(oldLocal.Ciphertext)
	oldWorkspace, err := readPreparedEnvelopeMode(state, "ws", "node", true)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(oldWorkspace.Ciphertext)
	protector, err := pqwrap.Ensure(filepath.Join(root, "core-pq"))
	if err != nil {
		t.Fatal(err)
	}
	oldDeltaOptions := old
	oldDeltaOptions.envelopeKeyID = "old-delta"
	oldDeltaOptions.envelopeEpoch = 2
	oldDelta, err := preparePhysicalKeyInState(oldDeltaOptions, dir, "ws", "node", oldLocal, protector, source)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(oldDelta.LocalWrapped)
	defer clear(oldDelta.Envelope.Ciphertext)
	oldFiles := map[string][]byte{}
	for _, name := range []string{preparedBaselineEnvelopeFile, preparedWorkspaceEnvelopeFile, physicalPreparedFile} {
		b, e := os.ReadFile(filepath.Join(state, name))
		if e != nil {
			t.Fatal(e)
		}
		oldFiles[name] = b
	}
	now := time.Unix(1780000000, 0)
	graph := strings.Repeat("a", 64)
	rootReceipt := strings.Repeat("b", 64)
	chain := nodeclient.PhysicalChain{Workspace: "ws", Sender: "node", Receiver: "node", Dataset: "sqlite-db", KeyID: "old-delta", KeyEpoch: 2, GraphID: graph, RootReceiptSHA256: rootReceipt, PolicyEpoch: 3}
	cfg := loadedPhysical{root: baselineRootAnchor{Workspace: "ws", NodeID: "node", GraphID: graph, State: state,
		Credential: o.credential, LocalCustodyDir: cust}, digest: strings.Repeat("c", 64),
		policy: physicalLocalPolicy{Remote: physicalRemotePolicy{Chain: chain, BaselineManifestSHA256: strings.Repeat("d", 64),
			BaselineKeyID: oldLocal.Intent.KeyID, BaselineKeyEpoch: oldLocal.Intent.KeyEpoch, BaselinePolicyEpoch: 1,
			RecoveryFingerprint: localFP, BaselineEnvelopeSHA256: oldLocal.Intent.EnvelopeSHA256,
			DeltaEnvelopeSHA256: oldDelta.Envelope.Intent.EnvelopeSHA256, ExpiresAt: now.Unix() + 24000},
			LocalWrappedSHA256: provisioningHash(oldDelta.LocalWrapped)}}
	cfg.policy.Source.Capture.ExpectedSchema = strings.Repeat("9", 64)
	head := nodeclient.PhysicalHead{Generation: 1, ReceiptSHA256: rootReceipt}
	revoked := false
	calls := 0
	current := func(ctx context.Context) (nodeclient.PhysicalHead, error) {
		calls++
		if revoked {
			return nodeclient.PhysicalHead{}, errors.New("revoked")
		}
		return head, nil
	}
	operation := strings.Repeat("e", 64)
	timeNow := func() time.Time { return now }
	// Untrusted alias and revoked actor must fail before any protected selection.
	if _, e := prepareRebaselineEnvelopes(context.Background(), o, dir, cfg, protector, current, operation, localPublic, timeNow); e == nil {
		t.Fatal("alias accepted")
	}
	revoked = true
	if _, e := prepareRebaselineEnvelopes(context.Background(), o, dir, cfg, protector, current, operation, workspacePublic, timeNow); e == nil {
		t.Fatal("revoked accepted")
	} else {
		wantPreparationReason(t, e, "current_physical_head_unavailable: revoked")
	}
	revoked = false
	if _, e := os.Stat(filepath.Join(state, rebaselinePreparationFile)); !os.IsNotExist(e) {
		t.Fatal("unexpected selection")
	}
	target := strings.Repeat("8", 64)
	if e := retainRebaselineSchemaSelection(dir, cfg, operation, target); e != nil {
		t.Fatal(e)
	}
	// Symlinked deterministic child is rejected, never followed.
	child := filepath.Join(state, "rebaseline-"+operation)
	if e := os.Symlink(cust, child); e != nil {
		t.Fatal(e)
	}
	if _, e := prepareRebaselineEnvelopes(context.Background(), o, dir, cfg, protector, current, operation, workspacePublic, timeNow); e == nil {
		t.Fatal("symlink accepted")
	}
	if e := os.Remove(child); e != nil {
		t.Fatal(e)
	}
	first, e := prepareRebaselineEnvelopes(context.Background(), o, dir, cfg, protector, current, operation, workspacePublic, timeNow)
	if e != nil {
		t.Fatal(e)
	}
	if first.Preparation.ExpiresAt-first.Preparation.IssuedAt != 21600 {
		t.Fatal("exact six-hour window missing")
	}
	now = now.Add(2 * time.Hour)
	second, e := prepareRebaselineEnvelopes(context.Background(), o, dir, cfg, protector, current, operation, workspacePublic, timeNow)
	if e != nil || first != second {
		t.Fatal("retry changed candidate", e)
	}
	if first.Preparation.KeyEpoch != 3 || first.Preparation.PolicyEpoch != 4 || first.Preparation.KeyID != "rb-data-"+operation || first.Preparation.SnapshotID != "rb-"+operation || calls < 5 {
		t.Fatal("new target or authority checks missing")
	}
	candidateLocal, e := readPreparedBaselineEnvelope(child, "ws", "node")
	if e != nil {
		t.Fatal(e)
	}
	defer clear(candidateLocal.Ciphertext)
	candidateWS, e := readPreparedEnvelopeMode(child, "ws", "node", true)
	if e != nil {
		t.Fatal(e)
	}
	defer clear(candidateWS.Ciphertext)
	preparedDelta, e := readPhysicalKey(child, "ws", "node", protector, source)
	if e != nil {
		t.Fatal(e)
	}
	defer clear(preparedDelta.LocalWrapped)
	defer clear(preparedDelta.Envelope.Ciphertext)
	if preparedDelta.Envelope.Intent.KeyID != "rb-delta-"+operation || preparedDelta.Envelope.Intent.KeyEpoch != first.Preparation.KeyEpoch || preparedDelta.Envelope.Intent.EnvelopeSHA256 != first.DeltaEnvelopeSHA256 || provisioningHash(preparedDelta.LocalWrapped) != first.DeltaLocalWrappedSHA256 {
		t.Fatal("distinct delta envelope missing")
	}
	oldDeltaKey, e := snapshotstream.OpenDeltaKeyLocally(oldDelta.Envelope.scope().KeyScope, oldDelta.LocalWrapped, protector)
	if e != nil {
		t.Fatal(e)
	}
	defer clear(oldDeltaKey)
	freshDeltaKey, e := snapshotstream.OpenDeltaRecoveryEnvelope(preparedDelta.Envelope.scope(), preparedDelta.Envelope.Ciphertext, source)
	if e != nil {
		t.Fatal(e)
	}
	defer clear(freshDeltaKey)
	if bytes.Equal(oldDeltaKey, freshDeltaKey) {
		t.Fatal("old physical key reused")
	}
	if _, e = snapshotstream.OpenDeltaKeyLocally(preparedDelta.Envelope.scope().KeyScope, oldDelta.LocalWrapped, protector); e == nil {
		t.Fatal("old local wrapper accepted fresh physical scope")
	}
	sourceKey, e := snapshotstream.OpenSnapshotRecoveryEnvelope(candidateLocal.scope(), candidateLocal.Ciphertext, source)
	if e != nil {
		t.Fatal(e)
	}
	workspaceKey, e := snapshotstream.OpenChunkKeyForRecipient(candidateWS.scope().KeyScope, candidateWS.Ciphertext, workspace)
	if e != nil {
		t.Fatal(e)
	}
	payload := []byte("synthetic candidate only; no database capture")
	scope := snapshotstream.Scope{Workspace: "ws", Sender: "node", Receiver: "node", Dataset: "all", KeyID: first.Preparation.KeyID, SnapshotID: first.Preparation.SnapshotID, PlainBytes: int64(len(payload))}
	codec, e := snapshotstream.New(sourceKey, 1024)
	if e != nil {
		t.Fatal(e)
	}
	var sealed bytes.Buffer
	if e = codec.Seal(context.Background(), &sealed, bytes.NewReader(payload), scope); e != nil {
		t.Fatal(e)
	}
	decode, e := snapshotstream.New(workspaceKey, 1024)
	if e != nil {
		t.Fatal(e)
	}
	scratch := filepath.Join(root, "restore")
	if e = os.Mkdir(scratch, 0700); e != nil {
		t.Fatal(e)
	}
	restoredPath, e := decode.DecodeToStaging(context.Background(), scratch, bytes.NewReader(sealed.Bytes()), scope)
	if e != nil {
		t.Fatal("workspace recovery key mismatch", e)
	}
	restored, e := os.ReadFile(restoredPath)
	if e != nil || !bytes.Equal(restored, payload) {
		t.Fatal("workspace recovery key mismatch", e)
	}
	oldKey, e := snapshotstream.OpenSnapshotRecoveryEnvelope(oldLocal.scope(), oldLocal.Ciphertext, source)
	if e != nil {
		t.Fatal(e)
	}
	wrong, e := snapshotstream.New(oldKey, 1024)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = wrong.DecodeToStaging(context.Background(), scratch, bytes.NewReader(sealed.Bytes()), scope); e == nil {
		t.Fatal("old key decrypted new ciphertext")
	}
	for name, b := range oldFiles {
		after, e := os.ReadFile(filepath.Join(state, name))
		if e != nil || !bytes.Equal(after, b) {
			t.Fatal("original changed", name, e)
		}
	}
	if _, e = prepareRebaselineEnvelopes(context.Background(), o, dir, cfg, protector, current, strings.Repeat("f", 64), workspacePublic, timeNow); e == nil {
		t.Fatal("different operation accepted")
	}
	head = nodeclient.PhysicalHead{Generation: 2, ReceiptSHA256: strings.Repeat("1", 64)}
	if _, e = prepareRebaselineEnvelopes(context.Background(), o, dir, cfg, protector, current, operation, workspacePublic, timeNow); e == nil {
		t.Fatal("stale head accepted")
	} else {
		wantPreparationReason(t, e, "retained_selection_prior_physical_head_changed")
	}
	head = first.Preparation.PriorHead
	// Revocation after staging cannot return candidate evidence.
	checks := 0
	postRevoked := func(ctx context.Context) (nodeclient.PhysicalHead, error) {
		checks++
		if checks > 1 {
			return nodeclient.PhysicalHead{}, errors.New("revoked")
		}
		return head, nil
	}
	if _, e = prepareRebaselineEnvelopes(context.Background(), o, dir, cfg, protector, postRevoked, operation, workspacePublic, timeNow); e == nil || checks != 2 {
		t.Fatal("post-stage revocation accepted")
	} else {
		wantPreparationReason(t, e, "current_physical_head_unavailable_after_stage: revoked")
	}
	now = time.Unix(first.Preparation.ExpiresAt, 0)
	if _, e = prepareRebaselineEnvelopes(context.Background(), o, dir, cfg, protector, current, operation, workspacePublic, timeNow); e == nil {
		t.Fatal("expired operation accepted")
	} else {
		wantPreparationReason(t, e, "retained_selection_expired")
	}
	oldPrep, e := nodeRead(filepath.Join(state, rebaselinePreparationFile), 32<<10)
	if e != nil {
		t.Fatal(e)
	}
	oldChild, e := openNodeStateDirectory(child)
	if e != nil {
		t.Fatal(e)
	}
	defer oldChild.Close()
	recovers := 0
	recover := func(ctx context.Context, raw []byte) (nodeclient.RebaselineExpiredRecovery, error) {
		recovers++
		if !bytes.Equal(raw, oldPrep) {
			t.Fatal("changed exact preparation")
		}
		return nodeclient.RebaselineExpiredRecovery{Status: "expired-unsigned-abandoned", OperationID: operation,
			PreparationSHA256: nodeclient.RebaselinePreparationSHA256(raw)}, nil
	}
	if _, e = recordExpiredRecovery(context.Background(), oldChild, first.Preparation, target, recover, now.Unix()-1); e == nil || recovers != 0 {
		t.Fatal("unexpired operation used recovery")
	}
	if _, e = recordExpiredRecovery(context.Background(), oldChild, first.Preparation, target, func(context.Context, []byte) (nodeclient.RebaselineExpiredRecovery, error) {
		return nodeclient.RebaselineExpiredRecovery{Status: "expired-unsigned-abandoned", OperationID: "bad"}, nil
	}, now.Unix()); e == nil {
		t.Fatal("wrong response accepted")
	}
	record, e := recordExpiredRecovery(context.Background(), oldChild, first.Preparation, target, recover, now.Unix())
	if e != nil || record.NextOperationID == operation || recovers != 1 {
		t.Fatal("abandonment selection", e)
	}
	// Lost response/restart resumes the immutable result, never signs another
	// abandon and never removes the original physical/Join write fence.
	replay, e := recordExpiredRecovery(context.Background(), oldChild, first.Preparation, target, recover, now.Unix())
	if e != nil || *replay != *record || recovers != 1 {
		t.Fatal("recovery replay", e)
	}
	attempt, e := resolveRebaselineAttempt(state, cfg)
	if e != nil || attempt.Preparation != nil || attempt.OperationID != record.NextOperationID || attempt.Depth != 1 {
		t.Fatal("crash-resumable linked attempt", e)
	}
	oldAttempt := rebaselineAttempt{OperationID: operation, Preparation: &first.Preparation, TargetSchema: target}
	immediate, e := linkedRetryAfterRecovery(context.Background(), state, cfg, oldAttempt)
	if e != nil || immediate.OperationID != attempt.OperationID {
		t.Fatal("same-tick exact linked retry", e)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, e = linkedRetryAfterRecovery(cancelled, state, cfg, oldAttempt); e == nil {
		t.Fatal("cancelled tick created retry")
	}

	newChild, e := ensureRebaselineAttemptChild(dir, attempt.OperationID)
	if e != nil {
		t.Fatal(e)
	}
	defer newChild.Close()
	if e = retainRebaselineSchemaSelection(newChild, cfg, attempt.OperationID, target); e != nil {
		t.Fatal(e)
	}
	originalSelection, e := nodeRead(filepath.Join(newChild.Name(), rebaselineSchemaSelectionFile), 8192)
	if e != nil {
		t.Fatal(e)
	}
	newTarget := strings.Repeat("7", 64)
	approval := rebaselineSchemaRetarget{attempt.OperationID, record.Decision.PreparationSHA256, target, newTarget}
	checked := 0
	if e = recordRetrySchemaRetarget(t.Context(), newChild, cfg, attempt, approval, func(context.Context) error {
		checked++
		return nil
	}); e != nil || checked != 1 {
		t.Fatal("exact unprepared retry did not retain authorized target", e)
	}
	anchor := rebaselineSourceAnchor{TargetSchemaSHA256: &newTarget, RetrySchemaApproval: &approval}
	if !rebaselineAnchorMatchesAttempt(state, cfg, attempt.OperationID, newTarget, anchor) ||
		rebaselineAnchorMatchesAttempt(state, cfg, attempt.OperationID, newTarget, rebaselineSourceAnchor{TargetSchemaSHA256: &newTarget}) ||
		verifyRebaselineSchemaSelection(state, cfg, attempt.OperationID, newTarget) != nil ||
		verifyRebaselineSchemaSelection(state, cfg, attempt.OperationID, target) == nil {
		t.Fatal("retarget authorization not exact")
	}
	head = nodeclient.PhysicalHead{Generation: 2, ReceiptSHA256: strings.Repeat("1", 64)}
	if _, e = prepareRebaselineEnvelopes(context.Background(), o, dir, cfg, protector, current, attempt.OperationID, workspacePublic, timeNow); e == nil {
		t.Fatal("advanced old head accepted by retry")
	} else {
		wantPreparationReason(t, e, "linked_prior_attempt_prior_physical_head_changed")
	}
	head = first.Preparation.PriorHead
	retried, e := prepareRebaselineEnvelopes(context.Background(), o, dir, cfg, protector, current, attempt.OperationID, workspacePublic, timeNow)
	if e != nil || retried.Preparation.OperationID != record.NextOperationID ||
		retried.Preparation.KeyID == first.Preparation.KeyID || retried.LocalEnvelopeSHA256 == first.LocalEnvelopeSHA256 ||
		retried.DeltaEnvelopeSHA256 == first.DeltaEnvelopeSHA256 || retried.Preparation.PriorHead != head {
		t.Fatal("exact distinct encrypted retry", e)
	}
	// Every supervisor cycle re-runs preparation of the linked retry: the
	// retained selection must verify again, unchanged.
	again, e := prepareRebaselineEnvelopes(context.Background(), o, dir, cfg, protector, current, attempt.OperationID, workspacePublic, timeNow)
	if e != nil || again != retried {
		t.Fatal("linked retry re-preparation", e)
	}
	if pending, e := rebaselineSourcePending(state); e != nil || !pending {
		t.Fatal("old writes unfenced")
	}
	raw, e := nodeRead(filepath.Join(state, rebaselinePreparationFile), 32<<10)
	if e != nil || !bytes.Equal(raw, oldPrep) {
		t.Fatal("old prep not retained", e)
	}
	canonical, e := json.Marshal(retried.Preparation)
	if e != nil {
		t.Fatal(e)
	}
	raw, e = nodeRead(filepath.Join(newChild.Name(), rebaselinePreparationFile), 32<<10)
	if e != nil || !bytes.Equal(raw, canonical) {
		t.Fatal("new exact child missing", e)
	}
	raw, e = nodeRead(filepath.Join(newChild.Name(), rebaselineSchemaSelectionFile), 8192)
	if e != nil || !bytes.Equal(raw, originalSelection) {
		t.Fatal("original retry selection overwritten", e)
	}
	fresh, e := resolveRebaselineAttempt(state, cfg)
	if e != nil || fresh.TargetSchema != newTarget || fresh.SchemaRetarget == nil || *fresh.SchemaRetarget != approval ||
		fresh.Preparation == nil || *fresh.Preparation != retried.Preparation {
		t.Fatal("retarget restart lost exact prepared retry", e)
	}
	if e = recordRetrySchemaRetarget(t.Context(), newChild, cfg, fresh, approval, func(context.Context) error {
		t.Fatal("prepared retry retarget reached fresh check")
		return nil
	}); e == nil {
		t.Fatal("prepared retry could be retargeted")
	}
	// Simulate the operator changing the protected grant during a remote
	// owner-approval wait. The exact local authorization predicate used
	// immediately after the await and by capture's local fence must deny
	// even if the scalar pinned target itself remains unchanged.
	if !rebaselineAnchorMatchesAttempt(state, cfg, fresh.OperationID, newTarget, anchor) {
		t.Fatal("current exact approval rejected after preparation")
	}
	changed := approval
	changed.PriorPreparationSHA256 = strings.Repeat("6", 64)
	for _, mutated := range []rebaselineSourceAnchor{
		{TargetSchemaSHA256: &newTarget},
		{TargetSchemaSHA256: &newTarget, RetrySchemaApproval: &changed},
	} {
		if rebaselineAnchorMatchesAttempt(state, cfg, fresh.OperationID, newTarget, mutated) {
			t.Fatal("removed or changed grant could enter capture")
		}
	}

	for name, b := range oldFiles {
		after, e := os.ReadFile(filepath.Join(state, name))
		if e != nil || !bytes.Equal(after, b) {
			t.Fatal("original changed on retry", name, e)
		}
	}
}

func wantPreparationReason(t *testing.T, e error, reason string) {
	t.Helper()
	if !errors.Is(e, errRebaselinePreparation) || !strings.Contains(e.Error(), errRebaselinePreparation.Error()+": "+reason) {
		t.Fatalf("preparation refusal %q does not name %q", e, reason)
	}
}
