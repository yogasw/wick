//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/sqlitepages"
)

const rebaselineActiveFile = "rebaseline-active.json"
const rebaselineActiveLimit = 256 << 10
const rebaselineActivationDomain = "wick/control-plane-rebaseline-activation/v1\x00"

type rebaselineActiveTarget struct {
	BaselineManifestSHA256 string                   `json:"baselineManifestSHA256"`
	BaselineReceiptSHA256  string                   `json:"baselineReceiptSHA256"`
	PhysicalPolicySHA256   string                   `json:"physicalPolicySHA256"`
	PhysicalChain          nodeclient.PhysicalChain `json:"physicalChain"`
	DetachedProofSHA256    string                   `json:"detachedProofSHA256"`
}
type rebaselineActiveBody struct {
	Version        int                    `json:"version"`
	Audience       string                 `json:"audience"`
	OperationID    string                 `json:"operationId"`
	ProposalSHA256 string                 `json:"proposalSHA256"`
	Workspace      string                 `json:"workspace"`
	SourceNode     string                 `json:"sourceNode"`
	GraphID        string                 `json:"graphId"`
	Decision       string                 `json:"decision"`
	FreezeSHA256   string                 `json:"freezeSHA256"`
	Prior          rebaselineSourcePrior  `json:"prior"`
	Target         rebaselineActiveTarget `json:"target"`
	DecidedAt      int64                  `json:"decidedAt"`
}
type signedRebaselineActive struct {
	Body      rebaselineActiveBody `json:"body"`
	Signature string               `json:"signature"`
}

func verifyRebaselineActiveReceipt(raw []byte, pin *ecdsa.PublicKey, now int64) (signedRebaselineActive, error) {
	var r signedRebaselineActive
	if pin == nil || !decodeCanonicalBaseline(raw, &r) || r.Body.Version != 1 || r.Body.Audience != "wick-control-plane-rebaseline-activation-v1" || r.Body.Decision != "commit" || r.Body.DecidedAt <= 0 || r.Body.DecidedAt > now {
		return r, errRebaselineSource
	}
	for _, h := range []string{r.Body.OperationID, r.Body.ProposalSHA256, r.Body.GraphID, r.Body.FreezeSHA256, r.Body.Target.BaselineManifestSHA256, r.Body.Target.BaselineReceiptSHA256, r.Body.Target.PhysicalPolicySHA256, r.Body.Target.DetachedProofSHA256} {
		if !recoveryFingerprint.MatchString(h) {
			return r, errRebaselineSource
		}
	}
	body, _ := json.Marshal(r.Body)
	sig, e := base64.RawURLEncoding.Strict().DecodeString(r.Signature)
	sum := sha256.Sum256(append([]byte(rebaselineActivationDomain), body...))
	if e != nil || len(sig) != 64 || base64.RawURLEncoding.EncodeToString(sig) != r.Signature || !ecdsa.Verify(pin, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		return r, errRebaselineSource
	}
	return r, nil
}

// Historical custody is verified at the signed activation time; expiry of
// the short full-baseline approval must not invalidate a separately signed
// still-current physical delta policy. No fresh backup is authorized here.
func verifyActivatedCustody(a baselineRootAnchor, child *os.File, p nodeBaselinePolicy, decidedAt int64) error {
	raw, e := nodeRead(filepath.Join(child.Name(), productionBundleFile), productionBundleLimit)
	if e != nil {
		return errRebaselineSource
	}
	defer clear(raw)
	var b baselineProvisioningBundle
	var t signedBaselineProductionTrust
	var tr baselineProductionTrust
	var policy signedNodeBaselinePolicy
	var q nodeBaselinePolicy
	var c signedBaselineRecoveryCustody
	var cu baselineRecoveryCustody
	if !decodeCanonicalBaseline(raw, &b) || b.Format != productionBundleFormat {
		return errRebaselineSource
	}
	owner, e := pinnedProvisioningPublic(b.OwnerPublicDER, a.OwnerFingerprint)
	if e != nil {
		return errRebaselineSource
	}
	signer, e := pinnedProvisioningPublic(b.CustodyPublicDER, a.CustodySignerFingerprint)
	if e != nil {
		return errRebaselineSource
	}
	if !decodeCanonicalBaseline(b.Trust, &t) || !decodeCanonicalBaseline(t.Trust, &tr) || !verifyProvisioningSignature(owner, baselineTrustDomain, t.Trust, t.Signature) ||
		!decodeCanonicalBaseline(b.Policy, &policy) || !decodeCanonicalBaseline(policy.Policy, &q) || !verifyProvisioningSignature(owner, nodeBaselinePolicyDomain, policy.Policy, policy.Signature) || q != p ||
		!decodeCanonicalBaseline(b.Custody, &c) || !decodeCanonicalBaseline(c.Custody, &cu) || !verifyProvisioningSignature(signer, productionCustodyDomain, c.Custody, c.Signature) {
		return errRebaselineSource
	}
	if tr.Format != baselineTrustFormat || tr.Workspace != a.Workspace || tr.NodeID != a.NodeID || tr.OwnerFingerprint != a.OwnerFingerprint || tr.GraphID != a.GraphID ||
		tr.ReceiptFingerprint != p.ReceiptFingerprint || tr.ReceiptFingerprint == a.OwnerFingerprint ||
		tr.ReceiptFingerprint == a.CustodySignerFingerprint || tr.RecoveryFingerprint != p.RecoveryFingerprint ||
		tr.IssuedAt != p.IssuedAt || tr.ExpiresAt != p.ExpiresAt || tr.IssuedAt > decidedAt || tr.ExpiresAt <= decidedAt ||
		cu.Format != productionCustodyFormat || cu.Workspace != p.Workspace || cu.NodeID != p.NodeID || cu.GraphID != p.GraphID || cu.RecoveryFingerprint != p.RecoveryFingerprint || cu.RecoveryPrivatePath != tr.RecoveryPrivatePath || !custodyEvidenceMatches(a, tr, p, cu) ||
		!recoveryFingerprint.MatchString(cu.SyntheticRecoveryProofSHA256) ||
		!recoveryFingerprint.MatchString(cu.CoreRecoveryProofSHA256) || cu.TrustSHA256 != provisioningHash(t.Trust) ||
		cu.PolicySHA256 != provisioningHash(policy.Policy) || cu.IssuedAt < p.IssuedAt || cu.IssuedAt > decidedAt ||
		cu.ExpiresAt <= decidedAt || cu.ExpiresAt > p.ExpiresAt {
		return errRebaselineSource
	}
	return nil
}

func verifyActiveRebaselineSource(o nodeOptions, old loadedPhysical, selection nodeclient.RebaselineSourceActivation) (loadedPhysical, error) {
	var bad loadedPhysical
	if !selection.Finalized || len(selection.Provisioning) > productionBundleLimit {
		return bad, fmt.Errorf("%w: selection_not_finalized", errRebaselineSource)
	}
	receipt, e := verifyRebaselineActiveReceipt(selection.Activation, old.receipt, time.Now().Unix())
	if e != nil {
		return bad, fmt.Errorf("active_receipt: %w", e)
	}
	body := receipt.Body
	a, e := readRebaselineSourceApproval(selection.Approval, old.owner, body.DecidedAt)
	if e != nil {
		return bad, fmt.Errorf("active_approval: %w", e)
	}
	p, t := a.Proposal, a.Proposal.Target
	for i, bad1 := range []bool{
		body.OperationID != p.OperationID,
		body.ProposalSHA256 != a.Witness.ProposalSHA256,
		body.Workspace != p.Workspace,
		body.SourceNode != p.SourceNode,
		body.GraphID != p.GraphID,
		body.Prior != p.Prior,
		p.Prior.PhysicalPolicySHA256 != old.digest,
		p.Prior.PhysicalChain != old.policy.Remote.Chain,
		p.Prior.BaselineManifestSHA256 != old.policy.Remote.BaselineManifestSHA256,
		p.Prior.BaselineKeyID != old.policy.Remote.BaselineKeyID,
		p.Prior.BaselineKeyEpoch != old.policy.Remote.BaselineKeyEpoch,
		p.Prior.BaselinePolicyEpoch != old.policy.Remote.BaselinePolicyEpoch,
		t.KeyID != "rb-data-"+p.OperationID,
		t.DeltaKeyID != "rb-delta-"+p.OperationID,
		t.SnapshotID != "rb-"+p.OperationID,
		t.KeyEpoch <= max(old.policy.Remote.BaselineKeyEpoch,
			old.policy.Remote.Chain.KeyEpoch),
		t.PolicyEpoch <= max(old.policy.Remote.BaselinePolicyEpoch, old.policy.Remote.Chain.PolicyEpoch),
		t.MaxPlainBytes != old.policy.Source.Capture.MaxPlainBytes,
		t.MaxSpoolQuotaBytes != old.policy.Source.Capture.SpoolQuotaBytes,
		t.MaxScratchQuotaBytes != old.policy.Source.Capture.ScratchQuotaBytes,
		t.MaxChangedBytes != old.policy.MaxChangedBytes,
		t.MaxCipherBytes != old.policy.Remote.MaxCipherBytes,
		t.RequestIntervalMillis != old.policy.RequestIntervalMillis,
		body.Target.PhysicalPolicySHA256 != provisioningHash([]byte(selection.Provisioning)),
		body.Target.BaselineManifestSHA256 == p.Prior.BaselineManifestSHA256,
		body.Target.BaselineReceiptSHA256 == p.Prior.BaselineRootReceiptSHA256,
	} {
		if bad1 {
			return bad, fmt.Errorf("%w: prior_target_check_%d", errRebaselineSource, i)
		}
	}
	child, e := verifiedRebaselineSourceChild(o, p, old)
	if e != nil {
		return bad, fmt.Errorf("active_source_child: %w", e)
	}
	defer child.Close()
	target, e := verifyPhysicalProvisionInState(o, old.root, child, []byte(selection.Provisioning))
	if e != nil {
		return bad, fmt.Errorf("active_target_provision: %w", e)
	}
	q, c := target.policy, target.policy.Remote.Chain
	for i, bad2 := range []bool{
		c != body.Target.PhysicalChain,
		c.RootReceiptSHA256 != body.Target.BaselineReceiptSHA256,
		q.Remote.BaselineManifestSHA256 != body.Target.BaselineManifestSHA256,
		c.KeyID != t.DeltaKeyID,
		c.KeyEpoch != t.DeltaKeyEpoch,
		c.PolicyEpoch != t.PolicyEpoch,
		q.Remote.BaselineKeyID != t.KeyID,
		q.Remote.BaselineKeyEpoch != t.KeyEpoch,
		q.Remote.BaselinePolicyEpoch != t.PolicyEpoch,
		q.Remote.RecoveryFingerprint != t.SourceRecoveryFingerprint,
		q.Remote.BaselineEnvelopeSHA256 != t.EnvelopeSHA256,
		q.Remote.DeltaEnvelopeSHA256 != t.DeltaEnvelopeSHA256,
		q.Remote.MaxCipherBytes != t.MaxCipherBytes,
		q.LocalWrappedSHA256 != t.DeltaLocalWrappedSHA256,
		q.MaxChangedBytes != t.MaxChangedBytes,
		q.RequestIntervalMillis != t.RequestIntervalMillis,
		q.Remote.IssuedAt != p.IssuedAt,
		q.Remote.ExpiresAt > old.policy.Remote.ExpiresAt,
		q.Source != expectedRebaselineSourcePolicy(old.policy.Source, p),
		q.Source.Capture.ExpectedSchema != p.SchemaSHA256,
		verifyActivatedCustody(old.root, child, q.Source, body.DecidedAt) != nil,
	} {
		if bad2 {
			return bad, fmt.Errorf("%w: target_policy_check_%d", errRebaselineSource, i)
		}
	}
	return target, nil
}

// Explicit finalized source activation. Only the enrolled route can return
// the durable receipt after cross-DO settlement. A fresh physical status
// proves the new epoch is open before the immutable local selector is written.
// If anything fails, the old local bundle remains untouched; no fallback
// after a selector exists.
func activateNativeRebaselineSource(ctx context.Context, o nodeOptions, dir *os.File, meta nodePinned, node string, session *nodeclient.Session, operationID, proposalSHA256 string) error {
	if ctx.Err() != nil || session == nil || dir == nil || dir.Name() != o.state {
		return errRebaselineSource
	}
	selection, e := session.ReadRebaselineSourceActivation(ctx, operationID, proposalSHA256)
	if e != nil {
		return e
	}
	old, e := loadOriginalPhysicalProvision(o, dir, meta, node)
	if e != nil {
		return e
	}
	cfg, e := verifyActiveRebaselineSource(o, old, selection)
	if e != nil {
		return e
	}
	raw, e := json.Marshal(selection)
	if e != nil {
		return errRebaselineSource
	}
	if retained, e := nodeRead(filepath.Join(o.state, rebaselineActiveFile), rebaselineActiveLimit); e == nil {
		defer clear(retained)
		if !bytes.Equal(raw, retained) {
			return errRebaselineSource
		}
		return nil
	} else if !os.IsNotExist(e) {
		return errRebaselineSource
	}
	c := cfg.policy.Remote.Chain
	transport, e := nodeclient.NewPhysicalDeltaTransport(session, sqlitepages.PhysicalWirePolicy{GraphID: c.GraphID, Epoch: c.PolicyEpoch}, cfg.receipt)
	if e != nil {
		return e
	}
	defer func() {
		// Once this operation is the retained active selector, expired and
		// abandoned attempt folders are never read again: remove them.
		if saved, e := nodeRead(filepath.Join(o.state, rebaselineActiveFile), rebaselineActiveLimit); e == nil {
			if bytes.Equal(saved, raw) {
				_, _ = cleanupSupersededRebaselineAttempts(o.state, operationID)
			}
			clear(saved)
		}
	}()
	return finalizeNativeRebaselineSelector(ctx, dir, raw, c.RootReceiptSHA256,
		func(cctx context.Context) (nodeclient.PhysicalHead, error) {
			return transport.Status(cctx, physicalScope(c))
		},
		func(cctx context.Context) (nodeclient.RebaselineSourceActivation, error) {
			return session.ReadRebaselineSourceActivation(cctx, operationID, proposalSHA256)
		})
}

// Internal seam for the two exact independently authorized transport checks.
// Only the verified receipt/child caller above may supply selector bytes.
func finalizeNativeRebaselineSelector(ctx context.Context, dir *os.File, raw []byte, rootReceipt string,
	status func(context.Context) (nodeclient.PhysicalHead, error), finalized func(context.Context) (nodeclient.RebaselineSourceActivation, error)) error {
	if ctx.Err() != nil || status == nil || finalized == nil || !recoveryFingerprint.MatchString(rootReceipt) {
		return errRebaselineSource
	}
	head, e := status(ctx)
	if e != nil || head.Generation != 1 || head.ReceiptSHA256 != rootReceipt {
		return errRebaselineSource
	}
	// Re-read authoritative finalized decision after the separate status;
	// both calls allocate fresh admitted proofs. No source may self-settle.
	latest, e := finalized(ctx)
	if e != nil {
		return e
	}
	again, e := json.Marshal(latest)
	if e != nil || !bytes.Equal(again, raw) || ctx.Err() != nil {
		return errRebaselineSource
	}
	return retainVerifiedRebaselineSelector(dir, raw)
}

// No replace or repair of an existing selector. Retry is only the identical
// bytes that were already independently accepted by the caller.
func retainVerifiedRebaselineSelector(dir *os.File, raw []byte) error {
	if dir == nil || len(raw) == 0 || len(raw) > rebaselineActiveLimit {
		return errRebaselineSource
	}
	if saved, e := nodeRead(filepath.Join(dir.Name(), rebaselineActiveFile), rebaselineActiveLimit); e == nil {
		defer clear(saved)
		if bytes.Equal(saved, raw) {
			return nil
		}
		return errRebaselineSource
	} else if !os.IsNotExist(e) {
		return errRebaselineSource
	}
	return nodePublish(dir, rebaselineActiveFile, raw)
}

// cleanupSupersededRebaselineAttempts removes every rebaseline-<op> folder
// except the active operation's. Call only after rebaseline-active.json for
// activeOperation is retained. Returns the number of folders removed.
func cleanupSupersededRebaselineAttempts(state, activeOperation string) (int, error) {
	if !recoveryFingerprint.MatchString(activeOperation) || !canonicalNodePath(state) {
		return 0, errRebaselineSource
	}
	entries, e := os.ReadDir(state)
	if e != nil {
		return 0, e
	}
	removed := 0
	for _, entry := range entries {
		name := entry.Name()
		op, ok := strings.CutPrefix(name, "rebaseline-")
		if !ok || !entry.IsDir() || !recoveryFingerprint.MatchString(op) || op == activeOperation {
			continue
		}
		if e = os.RemoveAll(filepath.Join(state, name)); e != nil {
			return removed, e
		}
		removed++
	}
	return removed, nil
}
