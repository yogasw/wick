//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
)

const physicalCandidateFile = "physical-policy-candidate.json"

type physicalLocalDraft struct {
	Format                string               `json:"format"`
	Remote                physicalRemotePolicy `json:"remote"`
	Source                nodeBaselinePolicy   `json:"source"`
	ReceiptPublicPath     string               `json:"receipt_public_path"`
	LocalWrappedSHA256    string               `json:"local_wrapped_sha256"`
	JournalDir            string               `json:"journal_dir"`
	MaxChangedBytes       int64                `json:"max_changed_bytes"`
	RequestIntervalMillis int64                `json:"request_interval_millis"`
}
type physicalOwnerProposal struct {
	Trust           baselineProductionTrust `json:"trust"`
	TrustSignature  []byte                  `json:"trust_signature"`
	SourceSignature []byte                  `json:"source_signature"`
	Policy          physicalLocalDraft      `json:"policy"`
}

// preparePhysicalPolicyCandidate derives public, exact owner-review metadata
// from durable signed original source and acknowledged baseline. It grants no
// authority, creates no key or backup and never reads plaintext.
func preparePhysicalPolicyCandidate(ctx context.Context, o nodeOptions, dir *os.File, meta nodePinned, nodeID string, session *nodeclient.Session, out io.Writer) error {
	a, err := readBaselineRootAnchor(o)
	if err != nil || a.Workspace != meta.Workspace || a.NodeID != nodeID || a.MachineOrigin != meta.Origin || a.CustodyMode != baselineLocalMode || verifyLocalCorePins(a) != nil {
		return errPhysicalProvision
	}
	raw, err := nodeRead(filepath.Join(o.state, productionBundleFile), productionBundleLimit)
	if err != nil {
		return errPhysicalProvision
	}
	defer clear(raw)
	var bundle baselineProvisioningBundle
	if !decodeCanonicalBaseline(raw, &bundle) {
		return errPhysicalProvision
	}
	var t signedBaselineProductionTrust
	var tr baselineProductionTrust
	var p signedNodeBaselinePolicy
	var source nodeBaselinePolicy
	if !decodeCanonicalBaseline(bundle.Trust, &t) || !decodeCanonicalBaseline(t.Trust, &tr) || !decodeCanonicalBaseline(bundle.Policy, &p) || !decodeCanonicalBaseline(p.Policy, &source) {
		return errPhysicalProvision
	}
	owner, err := pinnedProvisioningPublic(bundle.OwnerPublicDER, a.OwnerFingerprint)
	if err != nil || !verifyProvisioningSignature(owner, baselineTrustDomain, t.Trust, t.Signature) || !verifyProvisioningSignature(owner, nodeBaselinePolicyDomain, p.Policy, p.Signature) {
		return errPhysicalProvision
	}
	if tr.Workspace != a.Workspace || tr.NodeID != a.NodeID || tr.GraphID != a.GraphID || tr.ReceiptFingerprint != source.ReceiptFingerprint || tr.RecoveryFingerprint != source.RecoveryFingerprint || source.Workspace != a.Workspace || source.NodeID != a.NodeID || source.Capture.Generation != 1 || source.GraphID != a.GraphID || !localCustodyApproved(source, tr) || exactProductionSource(source) != nil {
		return errPhysicalProvision
	}
	receiptKey, err := readPinnedBaselinePublic(tr.ReceiptPublicPath, tr.ReceiptFingerprint)
	if err != nil {
		return err
	}
	j, err := baselineJournal(dir, source)
	if err != nil {
		return err
	}
	prepared, ack, err := readAcknowledgedBaseline(j, source, receiptKey)
	if err != nil {
		return errPhysicalProvision
	}
	r, err := json.Marshal(ack.Receipt)
	if err != nil {
		return errPhysicalProvision
	}
	if _, e := os.Lstat(filepath.Join(o.state, physicalPreparedFile)); os.IsNotExist(e) {
		keyOptions := o
		keyOptions.envelopeKeyID = "physical-" + provisioningHash(r)
		keyOptions.envelopeEpoch = 1
		if e = preparePhysicalKey(keyOptions, dir, a.Workspace, a.NodeID, io.Discard); e != nil {
			return e
		}
	}
	key, err := readPinnedPhysicalKey(o.state, a.Workspace, a.NodeID, a)
	if err != nil {
		return err
	}
	i := key.Envelope.Intent
	if i.KeyID == source.Capture.Scope.KeyID || i.RecoveryFingerprint != source.RecoveryFingerprint {
		return errPhysicalProvision
	}
	now := time.Now().Unix()
	chain := nodeclient.PhysicalChain{Workspace: a.Workspace, Sender: a.NodeID, Receiver: a.NodeID, Dataset: "sqlite-db", KeyID: i.KeyID, KeyEpoch: i.KeyEpoch, GraphID: a.GraphID, RootReceiptSHA256: provisioningHash(r), PolicyEpoch: 1}
	remote := physicalRemotePolicy{Chain: chain, BaselineManifestSHA256: prepared.ManifestSHA256, BaselineKeyID: source.Capture.Scope.KeyID, BaselineKeyEpoch: source.Capture.KeyEpoch, BaselinePolicyEpoch: source.RemotePolicyEpoch, RecoveryFingerprint: i.RecoveryFingerprint, BaselineEnvelopeSHA256: source.EnvelopeSHA256, DeltaEnvelopeSHA256: i.EnvelopeSHA256, MaxCipherBytes: 8 << 20, IssuedAt: now, ExpiresAt: now + 30*24*60*60}
	budget := int64(4 << 20)
	if source.Capture.MaxPlainBytes < budget {
		budget = source.Capture.MaxPlainBytes
	}
	candidate := physicalOwnerProposal{Trust: tr, TrustSignature: t.Signature, SourceSignature: p.Signature, Policy: physicalLocalDraft{Format: physicalLocalFormat, Remote: remote, Source: source, ReceiptPublicPath: tr.ReceiptPublicPath, LocalWrappedSHA256: provisioningHash(key.LocalWrapped), JournalDir: filepath.Join(o.state, "physical-chain"), MaxChangedBytes: budget, RequestIntervalMillis: tr.RequestIntervalMillis}}
	renew := false
	if old, e := nodeRead(filepath.Join(o.state, physicalCandidateFile), productionBundleLimit); e == nil {
		defer clear(old)
		var existing physicalOwnerProposal
		if !decodeCanonicalBaseline(old, &existing) {
			return errPhysicalProvision
		}
		sameScope := candidate
		sameScope.Policy.Remote.IssuedAt = existing.Policy.Remote.IssuedAt
		sameScope.Policy.Remote.ExpiresAt = existing.Policy.Remote.ExpiresAt
		expected, e := json.Marshal(sameScope)
		if e != nil || !bytes.Equal(old, expected) {
			return errPhysicalProvision
		}
		if existing.Policy.Remote.ExpiresAt > now {
			status, e := session.ProposePhysicalSetup(ctx, old)
			if e != nil {
				return e
			}
			return json.NewEncoder(out).Encode(status)
		}
		if _, e = os.Lstat(filepath.Join(o.state, physicalLocalFile)); !os.IsNotExist(e) {
			return errPhysicalProvision
		}
		renew = true
	} else if !os.IsNotExist(e) {
		return errPhysicalProvision
	}
	public, err := json.Marshal(candidate)
	if err != nil {
		return errPhysicalProvision
	}
	if renew {
		err = replaceExpiredPhysicalCandidate(dir, public)
	} else {
		err = nodePublish(dir, physicalCandidateFile, public)
	}
	if err != nil {
		return err
	}
	status, err := session.ProposePhysicalSetup(ctx, public)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(status)
}

// The caller holds the device lock and has verified exact scope and expiry.
func replaceExpiredPhysicalCandidate(dir *os.File, raw []byte) error {
	return replacePhysicalMetadata(dir, physicalCandidateFile, raw)
}

// Replace only fixed native metadata names, never a caller-supplied path or
// any receipt, key, policy or spool. The caller holds the device lock.
func replacePhysicalMetadata(dir *os.File, name string, raw []byte) error {
	if name != physicalCandidateFile && name != physicalRecoveryStageFile && name != rebaselineSupervisorObservationFile && name != physicalLoopObservationFile && name != rebaselineSourceProgressFile && name != rebaselineValidatorObservationFile {
		return errPhysicalProvision
	}
	f, err := os.CreateTemp(dir.Name(), ".physical-metadata-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.Write(raw)
	syncErr := f.Sync()
	closeErr := f.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), filepath.Join(dir.Name(), name)); err != nil {
		return err
	}
	return dir.Sync()
}

func fetchPhysicalPolicy(ctx context.Context, o nodeOptions, dir *os.File, meta nodePinned, nodeID string, session *nodeclient.Session, out io.Writer) error {
	raw, err := nodeRead(filepath.Join(o.state, physicalCandidateFile), productionBundleLimit)
	if err != nil {
		return errPhysicalProvision
	}
	defer clear(raw)
	var proposal physicalOwnerProposal
	if !decodeCanonicalBaseline(raw, &proposal) {
		return errPhysicalProvision
	}
	digest := nodeclient.PhysicalProposalSHA256(raw)
	result, err := session.ReadPhysicalSetup(ctx, digest)
	if err != nil {
		return err
	}
	packageRaw := []byte(result.Provisioning)
	defer clear(packageRaw)
	cfg, err := verifyPhysicalProvision(o, dir, meta, nodeID, packageRaw)
	if err != nil {
		return err
	}
	signed := cfg.policy
	expected := proposal.Policy
	actual := physicalLocalDraft{Format: signed.Format, Remote: signed.Remote, Source: signed.Source, ReceiptPublicPath: signed.ReceiptPublicPath, LocalWrappedSHA256: signed.LocalWrappedSHA256, JournalDir: signed.JournalDir, MaxChangedBytes: signed.MaxChangedBytes, RequestIntervalMillis: signed.RequestIntervalMillis}
	if actual != expected {
		return errPhysicalProvision
	}
	prior, priorErr := nodeRead(filepath.Join(o.state, physicalLocalFile), productionBundleLimit)
	defer clear(prior)
	if (priorErr == nil && !bytes.Equal(prior, packageRaw)) || (priorErr != nil && !os.IsNotExist(priorErr)) {
		return errPhysicalProvision
	}

	// The exact signed proposal grants the already-prepared delta envelope.
	// Keep setup retryable until its encrypted upload is acknowledged.
	publishOptions := o
	publishOptions.approvedEnvelopeSHA = cfg.policy.Remote.DeltaEnvelopeSHA256
	if err = publishPhysicalKey(ctx, publishOptions, meta.Workspace, nodeID, session, io.Discard); err != nil {
		return err
	}
	if os.IsNotExist(priorErr) {
		if err = nodePublish(dir, physicalLocalFile, packageRaw); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintln(out, "Exact owner-approved physical provisioning and encrypted delta key acknowledged; recovery verification still required.")
	return err
}
