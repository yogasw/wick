//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/chunkwire"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
	"golang.org/x/sys/unix"
)

const rebaselineApprovalDomain = "wick/control-plane-rebaseline-approval/v1\x00"
const rebaselineProposalDomain = "wick/control-plane-rebaseline-proposal/v1\x00"

var errRebaselineSource = errors.New("staged rebaseline source unavailable: exact approved policy, protected source and custody required")

type rebaselineSourcePrior struct {
	BaselineManifestSHA256       string                   `json:"baselineManifestSHA256"`
	BaselineRootReceiptSHA256    string                   `json:"baselineRootReceiptSHA256"`
	BaselineCurrentReceiptSHA256 string                   `json:"baselineCurrentReceiptSHA256"`
	BaselinePolicySHA256         string                   `json:"baselinePolicySHA256"`
	BaselineKeyID                string                   `json:"baselineKeyId"`
	BaselineKeyEpoch             uint32                   `json:"baselineKeyEpoch"`
	BaselinePolicyEpoch          uint64                   `json:"baselinePolicyEpoch"`
	PhysicalPolicySHA256         string                   `json:"physicalPolicySHA256"`
	PhysicalChain                nodeclient.PhysicalChain `json:"physicalChain"`
	HeadGeneration               uint64                   `json:"headGeneration"`
	HeadReceiptSHA256            string                   `json:"headReceiptSHA256"`
}
type rebaselineSourceTarget struct {
	SnapshotID                string `json:"snapshotId"`
	KeyID                     string `json:"keyId"`
	KeyEpoch                  uint32 `json:"keyEpoch"`
	PolicyEpoch               uint64 `json:"policyEpoch"`
	Generation                uint64 `json:"generation"`
	EnvelopeSHA256            string `json:"envelopeSHA256"`
	SourceRecoveryFingerprint string `json:"sourceRecoveryFingerprint"`
	WorkspaceEnvelopeSHA256   string `json:"workspaceEnvelopeSHA256"`
	DeltaKeyID                string `json:"deltaKeyId"`
	DeltaKeyEpoch             uint32 `json:"deltaKeyEpoch"`
	DeltaEnvelopeSHA256       string `json:"deltaEnvelopeSHA256"`
	DeltaLocalWrappedSHA256   string `json:"deltaLocalWrappedSHA256"`
	MaxChangedBytes           int64  `json:"maxChangedBytes"`
	MaxCipherBytes            int64  `json:"maxCipherBytes"`
	RequestIntervalMillis     int64  `json:"requestIntervalMillis"`
	MaxPlainBytes             int64  `json:"maxPlainBytes"`
	MaxSpoolQuotaBytes        int64  `json:"maxSpoolQuotaBytes"`
	MaxScratchQuotaBytes      int64  `json:"maxScratchQuotaBytes"`
}
type rebaselineSourceProposal struct {
	Version                      int                            `json:"version"`
	SignerAudience               string                         `json:"signerAudience"`
	OperationID                  string                         `json:"operationId"`
	Workspace                    string                         `json:"workspace"`
	SourceNode                   string                         `json:"sourceNode"`
	Dataset                      string                         `json:"dataset"`
	Sender                       string                         `json:"sender"`
	Receiver                     string                         `json:"receiver"`
	GraphID                      string                         `json:"graphId"`
	Prior                        rebaselineSourcePrior          `json:"prior"`
	Target                       rebaselineSourceTarget         `json:"target"`
	Validator                    nodeclient.RebaselineValidator `json:"validator"`
	WorkspaceRecoveryFingerprint string                         `json:"workspaceRecoveryFingerprint"`
	SourcePinSHA256              string                         `json:"sourcePinSHA256"`
	SchemaSHA256                 string                         `json:"schemaSHA256"`
	IssuedAt                     int64                          `json:"issuedAt"`
	ExpiresAt                    int64                          `json:"expiresAt"`
}
type rebaselineSourceWitness struct {
	ProposalSHA256  string `json:"proposalSHA256"`
	IntentDigest    string `json:"intentDigest"`
	ChallengeDigest string `json:"challengeDigest"`
	NonceDigest     string `json:"nonceDigest"`
}
type signedRebaselineSourceApproval struct {
	Proposal  rebaselineSourceProposal `json:"proposal"`
	Witness   rebaselineSourceWitness  `json:"witness"`
	Signature string                   `json:"signature"`
}

func readRebaselineSourceApproval(raw []byte, owner *ecdsa.PublicKey, now int64) (signedRebaselineSourceApproval, error) {
	var a signedRebaselineSourceApproval
	bad := signedRebaselineSourceApproval{}
	if owner == nil || len(raw) > productionBundleLimit || !decodeCanonicalBaseline(raw, &a) {
		return bad, errRebaselineSource
	}
	p := a.Proposal
	if p.Version != 1 || p.SignerAudience != "wick-control-plane-rebaseline-signer-v1" ||
		!recoveryFingerprint.MatchString(p.OperationID) || !syncReference.MatchString(p.Workspace) ||
		!syncReference.MatchString(p.SourceNode) || p.Dataset != "all" || p.Sender != p.SourceNode ||
		p.Receiver != p.SourceNode || !nodeclient.ValidatorModeMatches(p.Validator.Mode, p.SourceNode, p.Validator.NodeID) ||
		(p.Validator.Mode == nodeclient.SameNodeValidatorMode && !rebaselineAutoConfigured()) ||
		!syncReference.MatchString(p.Validator.NodeID) || !validReceiverFingerprint(p.Validator.ProofFingerprint) ||
		!recoveryFingerprint.MatchString(p.Validator.RecoveryFingerprint) ||
		p.Validator.RecoveryFingerprint == p.WorkspaceRecoveryFingerprint ||
		p.Validator.RecoveryFingerprint == p.Target.SourceRecoveryFingerprint || p.IssuedAt <= 0 || p.IssuedAt > now ||
		p.ExpiresAt <= now || p.ExpiresAt-p.IssuedAt > snapshotstream.StagedBaselineWindowMaxSeconds ||
		!validReceiverFingerprint(a.Witness.IntentDigest) {
		return bad, errRebaselineSource
	}
	for _, h := range []string{p.GraphID, p.Prior.BaselineManifestSHA256, p.Prior.BaselineRootReceiptSHA256,
		p.Prior.BaselineCurrentReceiptSHA256, p.Prior.BaselinePolicySHA256, p.Prior.PhysicalPolicySHA256,
		p.Prior.HeadReceiptSHA256, p.WorkspaceRecoveryFingerprint, p.SourcePinSHA256, p.SchemaSHA256, p.Target.EnvelopeSHA256,
		p.Target.SourceRecoveryFingerprint, p.Target.WorkspaceEnvelopeSHA256, p.Target.DeltaEnvelopeSHA256,
		p.Target.DeltaLocalWrappedSHA256, a.Witness.ChallengeDigest, a.Witness.NonceDigest} {
		if !recoveryFingerprint.MatchString(h) {
			return bad, errRebaselineSource
		}
	}
	body, _ := json.Marshal(p)
	if provisioningHash(append([]byte(rebaselineProposalDomain), body...)) != a.Witness.ProposalSHA256 {
		return bad, errRebaselineSource
	}
	signed, _ := json.Marshal(struct {
		Proposal rebaselineSourceProposal `json:"proposal"`
		Witness  rebaselineSourceWitness  `json:"witness"`
	}{p, a.Witness})
	h := sha256.Sum256(append([]byte(rebaselineApprovalDomain), signed...))
	sig, err := base64.RawURLEncoding.Strict().DecodeString(a.Signature)
	if err != nil || len(sig) != 64 || base64.RawURLEncoding.EncodeToString(sig) != a.Signature || !ecdsa.Verify(owner, h[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		return bad, errRebaselineSource
	}
	return a, nil
}

type stagedRebaselineSource struct {
	approval     signedRebaselineSourceApproval
	ownerPair    localOwnerProposal
	custody      verifiedBaselineProvisioning
	envelopePath string
}

func expectedRebaselineSourcePolicy(old nodeBaselinePolicy, p rebaselineSourceProposal) nodeBaselinePolicy {
	t := p.Target
	operation := "rebaseline-" + p.OperationID
	old.Revision = "rb-" + p.OperationID
	old.IssuedAt = p.IssuedAt
	old.ExpiresAt = p.ExpiresAt
	old.Capture.SpoolPath = filepath.Join(filepath.Dir(old.Capture.SpoolPath), operation, filepath.Base(old.Capture.SpoolPath))
	if old.RestoreCipherDir != "" {
		old.RestoreCipherDir = filepath.Join(old.RestoreCipherDir, operation)
	}
	if old.RecoveryTarget != "" {
		old.RecoveryTarget = filepath.Join(filepath.Dir(old.RecoveryTarget), operation, filepath.Base(old.RecoveryTarget))
	}
	old.Capture.Scope.SnapshotID = t.SnapshotID
	old.Capture.Scope.KeyID = t.KeyID
	old.Capture.Generation = 1
	old.Capture.KeyEpoch = t.KeyEpoch
	old.Capture.PolicyEpoch = t.PolicyEpoch
	old.Capture.ExpectedSchema = p.SchemaSHA256
	old.Capture.MaxPlainBytes = t.MaxPlainBytes
	old.Capture.SpoolQuotaBytes = t.MaxSpoolQuotaBytes
	old.Capture.ScratchQuotaBytes = t.MaxScratchQuotaBytes
	old.WrappedKeyRef = t.KeyID
	old.RemotePolicyEpoch = t.PolicyEpoch
	old.EnvelopeSHA256 = t.EnvelopeSHA256
	return old
}

// Only a protected child under the exactly retained operation can be used.
// Old owner trust may be historical, but its exact payload and signature
// must match the independently pinned owner and already verified old source.
func rebaselineSourcePolicy(o nodeOptions, cfg loadedPhysical, rawApproval []byte, pair localOwnerProposal) (signedRebaselineSourceApproval, nodeBaselinePolicy, error) {
	bad := signedRebaselineSourceApproval{}
	a, err := readRebaselineSourceApproval(rawApproval, cfg.owner, time.Now().Unix())
	if err != nil {
		return bad, nodeBaselinePolicy{}, err
	}
	p, t, q := a.Proposal, a.Proposal.Target, cfg.policy
	c := q.Remote.Chain
	if p.Workspace != c.Workspace || p.SourceNode != c.Sender || p.GraphID != c.GraphID || p.Prior.PhysicalChain != c ||
		p.Prior.PhysicalPolicySHA256 != cfg.digest || p.Prior.BaselineManifestSHA256 != q.Remote.BaselineManifestSHA256 ||
		p.Prior.BaselineRootReceiptSHA256 != c.RootReceiptSHA256 || p.Prior.BaselineKeyID != q.Remote.BaselineKeyID || p.Prior.BaselineKeyEpoch != q.Remote.BaselineKeyEpoch || p.Prior.BaselinePolicyEpoch != q.Remote.BaselinePolicyEpoch ||
		p.ExpiresAt > q.Remote.ExpiresAt || !recoveryFingerprint.MatchString(p.SchemaSHA256) || t.SourceRecoveryFingerprint != q.Remote.RecoveryFingerprint ||
		t.SnapshotID != "rb-"+p.OperationID || t.KeyID != "rb-data-"+p.OperationID || t.DeltaKeyID != "rb-delta-"+p.OperationID || t.Generation != 1 ||
		t.KeyEpoch != max(q.Remote.BaselineKeyEpoch, c.KeyEpoch)+1 || t.DeltaKeyEpoch != t.KeyEpoch || t.PolicyEpoch != max(q.Remote.BaselinePolicyEpoch, c.PolicyEpoch)+1 ||
		t.MaxChangedBytes != q.MaxChangedBytes || t.MaxCipherBytes != q.Remote.MaxCipherBytes ||
		t.RequestIntervalMillis != q.RequestIntervalMillis || t.MaxPlainBytes != q.Source.Capture.MaxPlainBytes ||
		t.MaxSpoolQuotaBytes != q.Source.Capture.SpoolQuotaBytes || t.MaxScratchQuotaBytes != q.Source.Capture.ScratchQuotaBytes ||
		!q.Source.AllowBackup || t.EnvelopeSHA256 == q.Remote.BaselineEnvelopeSHA256 || t.DeltaEnvelopeSHA256 == q.Remote.DeltaEnvelopeSHA256 || t.DeltaLocalWrappedSHA256 == q.LocalWrappedSHA256 {
		return bad, nodeBaselinePolicy{}, errRebaselineSource
	}
	oldRaw, err := nodeRead(filepath.Join(o.state, productionBundleFile), productionBundleLimit)
	if err != nil {
		return bad, nodeBaselinePolicy{}, errRebaselineSource
	}
	defer clear(oldRaw)
	var old baselineProvisioningBundle
	var oldT signedBaselineProductionTrust
	var oldP signedNodeBaselinePolicy
	var tr baselineProductionTrust
	var historical nodeBaselinePolicy
	if !decodeCanonicalBaseline(oldRaw, &old) || !decodeCanonicalBaseline(old.Trust, &oldT) || !decodeCanonicalBaseline(oldT.Trust, &tr) || !verifyProvisioningSignature(cfg.owner, baselineTrustDomain, oldT.Trust, oldT.Signature) ||
		!decodeCanonicalBaseline(old.Policy, &oldP) || !decodeCanonicalBaseline(oldP.Policy, &historical) || !verifyProvisioningSignature(cfg.owner, nodeBaselinePolicyDomain, oldP.Policy, oldP.Signature) || historical != q.Source || provisioningHash(old.Policy) != p.Prior.BaselinePolicySHA256 {
		return bad, nodeBaselinePolicy{}, errRebaselineSource
	}
	freshTrust, fresh, _, _, _, err := verifyBaselineOwnerPair(o, cfg.root, pair.OwnerPublicDER, []byte(pair.Trust), []byte(pair.Policy))
	tr.IssuedAt = p.IssuedAt
	tr.ExpiresAt = p.ExpiresAt
	if err != nil || freshTrust != tr || fresh != expectedRebaselineSourcePolicy(q.Source, p) || !localCustodyApproved(fresh, freshTrust) || exactProductionSource(fresh) != nil || verifyLocalCorePins(cfg.root) != nil {
		return bad, nodeBaselinePolicy{}, errRebaselineSource
	}
	return a, fresh, nil
}

func verifiedRebaselineSourceChild(o nodeOptions, p rebaselineSourceProposal, cfg loadedPhysical) (*os.File, error) {
	selectionPath, err := rebaselineOperationDirectory(o.state, cfg, p.OperationID)
	if err != nil {
		return nil, fmt.Errorf("%w: source_child_1", errRebaselineSource)
	}
	raw, err := nodeRead(filepath.Join(selectionPath, rebaselinePreparationFile), 32<<10)
	if err != nil {
		return nil, fmt.Errorf("%w: source_child_2", errRebaselineSource)
	}
	defer clear(raw)
	var saved rebaselinePreparation
	t := p.Target
	if !decodeCanonicalBaseline(raw, &saved) {
		return nil, fmt.Errorf("%w: source_child_preparation_decode", errRebaselineSource)
	}
	for name, mismatch := range map[string]bool{
		"Format":                       saved.Format != rebaselinePreparationFormat,
		"OperationID":                  saved.OperationID != p.OperationID,
		"Workspace":                    saved.Workspace != p.Workspace,
		"NodeID":                       saved.NodeID != p.SourceNode,
		"GraphID":                      saved.GraphID != p.GraphID,
		"PriorManifestSHA256":          saved.PriorManifestSHA256 != p.Prior.BaselineManifestSHA256,
		"PriorPhysicalProvisionSHA256": saved.PriorPhysicalProvisionSHA256 != p.Prior.PhysicalPolicySHA256,
		"PriorChain":                   saved.PriorChain != p.Prior.PhysicalChain,
		"PriorHead.Generation":         saved.PriorHead.Generation != p.Prior.HeadGeneration,
		"PriorHead.ReceiptSHA256":      saved.PriorHead.ReceiptSHA256 != p.Prior.HeadReceiptSHA256,
		"SnapshotID":                   saved.SnapshotID != t.SnapshotID,
		"KeyID":                        saved.KeyID != t.KeyID,
		"KeyEpoch":                     saved.KeyEpoch != t.KeyEpoch,
		"PolicyEpoch":                  saved.PolicyEpoch != t.PolicyEpoch,
		"DeltaKeyID":                   saved.DeltaKeyID != t.DeltaKeyID,
		"DeltaKeyEpoch":                saved.DeltaKeyEpoch != t.DeltaKeyEpoch,
		"LocalRecoveryFingerprint":     saved.LocalRecoveryFingerprint != t.SourceRecoveryFingerprint,
		"WorkspaceRecoveryFingerprint": saved.WorkspaceRecoveryFingerprint != p.WorkspaceRecoveryFingerprint,
		"IssuedAt":                     saved.IssuedAt != p.IssuedAt,
		"ExpiresAt":                    saved.ExpiresAt != p.ExpiresAt,
	} {
		if mismatch {
			return nil, fmt.Errorf("%w: source_child_preparation_%s", errRebaselineSource, name)
		}
	}
	child, err := openNodeStateDirectory(filepath.Join(o.state, "rebaseline-"+p.OperationID))
	if err != nil {
		return nil, fmt.Errorf("%w: source_child_4", errRebaselineSource)
	}
	ok := false
	defer func() {
		if !ok {
			child.Close()
		}
	}()
	if verifyRebaselineSchemaSelection(o.state, cfg, p.OperationID, p.SchemaSHA256) != nil {
		return nil, fmt.Errorf("%w: source_child_5", errRebaselineSource)
	}
	local, err := readPreparedBaselineEnvelope(child.Name(), p.Workspace, p.SourceNode)
	if err != nil {
		return nil, fmt.Errorf("%w: source_child_6", errRebaselineSource)
	}
	defer clear(local.Ciphertext)
	ws, err := readPreparedEnvelopeMode(child.Name(), p.Workspace, p.SourceNode, true)
	if err != nil {
		return nil, fmt.Errorf("%w: source_child_7", errRebaselineSource)
	}
	defer clear(ws.Ciphertext)
	protector, err := physicalProtector(cfg.root)
	if err != nil {
		return nil, fmt.Errorf("%w: source_child_8", errRebaselineSource)
	}
	private, err := readPinnedRecoveryKey(filepath.Join(cfg.root.LocalCustodyDir, localRecoveryPrivate), t.SourceRecoveryFingerprint)
	if err != nil {
		return nil, fmt.Errorf("%w: source_child_9", errRebaselineSource)
	}
	delta, err := readPhysicalKey(child.Name(), p.Workspace, p.SourceNode, protector, private)
	if err != nil {
		return nil, fmt.Errorf("%w: source_child_10", errRebaselineSource)
	}
	defer clear(delta.LocalWrapped)
	defer clear(delta.Envelope.Ciphertext)
	if local.Intent.KeyID != t.KeyID || local.Intent.KeyEpoch != t.KeyEpoch || local.Intent.RecoveryFingerprint != t.SourceRecoveryFingerprint || local.Intent.EnvelopeSHA256 != t.EnvelopeSHA256 ||
		ws.Intent.KeyID != t.KeyID || ws.Intent.KeyEpoch != t.KeyEpoch || ws.Intent.RecoveryFingerprint != p.WorkspaceRecoveryFingerprint || ws.Intent.EnvelopeSHA256 != t.WorkspaceEnvelopeSHA256 ||
		delta.Envelope.Intent.KeyID != t.DeltaKeyID || delta.Envelope.Intent.KeyEpoch != t.DeltaKeyEpoch ||
		delta.Envelope.Intent.RecoveryFingerprint != t.SourceRecoveryFingerprint ||
		delta.Envelope.Intent.EnvelopeSHA256 != t.DeltaEnvelopeSHA256 || provisioningHash(delta.LocalWrapped) != t.DeltaLocalWrappedSHA256 {
		return nil, fmt.Errorf("%w: source_child_11", errRebaselineSource)
	}
	ok = true
	return child, nil
}

// Only called with the existing enrolled device lock. The exact independent
// authority callback is proof-bound to this approval and verifies current
// staged scope, including all mirrored envelopes. No nil/fallback path.
type verifyRebaselineSourceCurrent func(context.Context, *nodeclient.Session, signedRebaselineSourceApproval) error

func stageNativeRebaselineSource(ctx context.Context, o nodeOptions, dir *os.File, meta nodePinned, node string, session *nodeclient.Session, rawApproval []byte, pair localOwnerProposal, current verifyRebaselineSourceCurrent) ([]byte, error) {
	if current == nil || ctx.Err() != nil || session == nil {
		return nil, errRebaselineSource
	}
	cfg, err := loadPhysicalProvision(o, dir, meta, node)
	if err != nil {
		return nil, err
	}
	current = reuseRebaselineSourceCurrent(current, rebaselineCurrentReuse, time.Now)
	return stagedLocalRebaselineSource(ctx, o, session, cfg, rawApproval, pair, current)
}
func stagedLocalRebaselineSource(ctx context.Context, o nodeOptions, session *nodeclient.Session, cfg loadedPhysical, rawApproval []byte, pair localOwnerProposal, current verifyRebaselineSourceCurrent) ([]byte, error) {
	a, p, err := rebaselineSourcePolicy(o, cfg, rawApproval, pair)
	if err != nil || current == nil || current(ctx, session, a) != nil {
		return nil, errRebaselineSource
	}
	child, err := verifiedRebaselineSourceChild(o, a.Proposal, cfg)
	if err != nil {
		return nil, err
	}
	defer child.Close()
	// Independent protected existing local custody signer generates a fresh
	// exact synthetic snapshot+core proof for the staged policy. The active
	// provisioning bundle and old key files are never replaced.
	var bundle []byte
	old, err := nodeRead(filepath.Join(child.Name(), productionBundleFile), productionBundleLimit)
	if err == nil {
		bundle = old
	} else if !os.IsNotExist(err) {
		return nil, errRebaselineSource
	} else {
		envelopeState := o
		envelopeState.state = child.Name()
		bundle, err = makeLocalBaselineCustodyBundle(ctx, o, envelopeState, cfg.root, pair)
		if err != nil {
			return nil, err
		}
		defer clear(bundle)
		if current(ctx, session, a) != nil || nodePublish(child, productionBundleFile, bundle) != nil {
			return nil, errRebaselineSource
		}
	}
	defer clear(bundle)
	verified, err := verifyBaselineProvisioning(o, cfg.root, bundle)
	if err != nil || verified.policy != p || !bytes.Equal(verified.bundle.Trust, []byte(pair.Trust)) || !bytes.Equal(verified.bundle.Policy, []byte(pair.Policy)) ||
		current(ctx, session, a) != nil {
		return nil, errRebaselineSource
	}
	return bytes.Clone(bundle), nil
}

// Capture uses original source coordination and standard authenticated
// chunk transport, whose trusted backend routes the exact new key to the
// staged namespace. The caller must only enter after current signed approval
// and verified committed staged envelope mirrors; no active pointer changes.
func captureNativeRebaselineSource(ctx context.Context, o nodeOptions, dir *os.File, meta nodePinned, node string, session *nodeclient.Session, rawApproval []byte, pair localOwnerProposal, current verifyRebaselineSourceCurrent, out io.Writer) error {
	if current == nil || session == nil || ctx.Err() != nil {
		return errRebaselineSource
	}
	cfg, err := loadPhysicalProvision(o, dir, meta, node)
	if err != nil {
		return err
	}
	current = reuseRebaselineSourceCurrent(current, rebaselineCurrentReuse, time.Now)
	a, p, err := rebaselineSourcePolicy(o, cfg, rawApproval, pair)
	if err != nil || current(ctx, session, a) != nil {
		return errRebaselineSource
	}
	child, err := verifiedRebaselineSourceChild(o, a.Proposal, cfg)
	if err != nil {
		return err
	}
	defer child.Close()
	bundle, err := nodeRead(filepath.Join(child.Name(), productionBundleFile), productionBundleLimit)
	if err != nil {
		return errRebaselineSource
	}
	defer clear(bundle)
	verified, err := verifyBaselineProvisioning(o, cfg.root, bundle)
	if err != nil || verified.policy != p || !bytes.Equal(verified.bundle.Trust, []byte(pair.Trust)) || !bytes.Equal(verified.bundle.Policy, []byte(pair.Policy)) {
		return errRebaselineSource
	}
	if err := ensureRebaselineSourceDirs(p, qOldPolicy(cfg)); err != nil {
		return err
	}
	if err := stagedSourceDiskReady(p); err != nil {
		return err
	}
	bundleSHA := provisioningHash(bundle)
	localCheck := func(c context.Context, _ *nodeclient.Session, policy nodeBaselinePolicy) error {
		fresh, e := loadPhysicalProvision(o, dir, meta, node)
		if c.Err() != nil || e != nil || fresh.digest != cfg.digest || !policy.validTime() || policy != p {
			return errRebaselineSource
		}
		if a.Proposal.SchemaSHA256 != cfg.policy.Source.Capture.ExpectedSchema {
			anchor, e := readRebaselineSourceAnchor(o, cfg, rebaselineSourceAnchorPath)
			if e != nil || !rebaselineAnchorMatchesAttempt(o.state, cfg, a.Proposal.OperationID, a.Proposal.SchemaSHA256, anchor) {
				return errRebaselineSource
			}
		}
		raw, e := nodeRead(filepath.Join(child.Name(), productionBundleFile), productionBundleLimit)
		defer clear(raw)
		if e != nil || provisioningHash(raw) != bundleSHA {
			return errRebaselineSource
		}
		return nil
	}
	check := func(c context.Context, s *nodeclient.Session, policy nodeBaselinePolicy) error {
		if localCheck(c, s, policy) != nil || current(c, session, a) != nil {
			return errRebaselineSource
		}
		return nil
	}
	b, err := stagedRebaselineBindings(p, cfg, child, verified, check, localCheck)
	if err != nil {
		return err
	}
	return runAuthorizedBaselineNode(ctx, "backup-baseline", session, child, out, b, p)
}
func qOldPolicy(c loadedPhysical) nodeBaselinePolicy { return c.policy.Source }

// rebaselineCurrentReuse bounds how long one successful remote staged-source
// verification (verify_setup, a full server-side proof pass of ~30 s live)
// is reused inside one capture. The snapshot prepare runs authorize, lease,
// codec and intent checks inside a fixed 2-minute window; re-running the
// remote check for each exhausted that window. Local checks still run on
// every call; only the remote readback is reused, for the exact approval.
const rebaselineCurrentReuse = 45 * time.Second

func reuseRebaselineSourceCurrent(current verifyRebaselineSourceCurrent, window time.Duration, now func() time.Time) verifyRebaselineSourceCurrent {
	var mu sync.Mutex
	var last time.Time
	var verified signedRebaselineSourceApproval
	return func(ctx context.Context, s *nodeclient.Session, a signedRebaselineSourceApproval) error {
		if current == nil || ctx.Err() != nil {
			return errRebaselineSource
		}
		mu.Lock()
		defer mu.Unlock()
		if !last.IsZero() && a == verified && now().Sub(last) < window {
			return nil
		}
		last = time.Time{}
		if err := current(ctx, s, a); err != nil {
			return err
		}
		last, verified = now(), a
		return nil
	}
}

func ensureRebaselineSourceDirs(p, old nodeBaselinePolicy) error {
	for _, x := range [][2]string{{filepath.Dir(p.Capture.SpoolPath), filepath.Dir(old.Capture.SpoolPath)}, {p.RestoreCipherDir, old.RestoreCipherDir}, {filepath.Dir(p.RecoveryTarget), filepath.Dir(old.RecoveryTarget)}} {
		if x[0] == "" || x[0] == "." {
			continue
		}
		if !localCustodyDirValid(x[1]) || filepath.Dir(x[0]) != x[1] {
			return errRebaselineSource
		}
		if err := os.Mkdir(x[0], 0700); err != nil && !os.IsExist(err) {
			return errRebaselineSource
		}
		if !localCustodyDirValid(x[0]) {
			return errRebaselineSource
		}
		parent, err := os.Open(x[1])
		if err != nil {
			return errRebaselineSource
		}
		err = parent.Sync()
		parent.Close()
		if err != nil {
			return errRebaselineSource
		}
	}
	return nil
}

// Retain the old lineage and reserve a whole new signed spool allowance
// plus a bounded 64 MiB safety margin before a fresh capture. A retained
// verified spool needs no second reservation; the normal journal verifies it.
func stagedSourceDiskReady(p nodeBaselinePolicy) error {
	if _, e := os.Lstat(p.Capture.SpoolPath); e == nil {
		return nil
	} else if !os.IsNotExist(e) {
		return errRebaselineSource
	}
	var fs unix.Statfs_t
	if p.Capture.SpoolQuotaBytes <= 0 || p.Capture.SpoolQuotaBytes > 1<<30 || unix.Statfs(filepath.Dir(p.Capture.SpoolPath), &fs) != nil || fs.Bsize <= 0 {
		return errRebaselineSource
	}
	required := uint64(p.Capture.SpoolQuotaBytes + (64 << 20))
	block := uint64(fs.Bsize)
	if fs.Bavail < (required+block-1)/block {
		return errRebaselineSource
	}
	return nil
}

func stagedRebaselineBindings(p nodeBaselinePolicy, cfg loadedPhysical, child *os.File, verified verifiedBaselineProvisioning, check, localCheck func(context.Context, *nodeclient.Session, nodeBaselinePolicy) error) (*nodeBaselineBindings, error) {
	if child == nil || check == nil || localCheck == nil || verified.policy != p {
		return nil, errRebaselineSource
	}
	pacer := &productionRequestPacer{}
	local := func(ctx context.Context, s *nodeclient.Session, q nodeBaselinePolicy) error {
		if ctx.Err() != nil || !p.validTime() || q != p || verifyLocalCorePins(cfg.root) != nil || localCheck(ctx, s, p) != nil {
			return errRebaselineSource
		}
		return nil
	}
	load := func(ctx context.Context, s *nodeclient.Session, q nodeBaselinePolicy) error {
		if local(ctx, s, q) != nil || check(ctx, s, p) != nil {
			return errRebaselineSource
		}
		return nil
	}
	return &nodeBaselineBindings{
		PolicyAuthority:        func(context.Context, *nodeclient.Session) (*ecdsa.PublicKey, error) { return verified.owner, nil },
		StagedReceiptWindow:    &snapshotstream.StagedBaselineWindow{OperationID: strings.TrimPrefix(p.Capture.Scope.SnapshotID, "rb-"), IssuedAt: p.IssuedAt, ExpiresAt: p.ExpiresAt},
		VerifyCurrent:          load,
		VerifyStagedChunkLocal: local,
		ReceiptAuthority: func(ctx context.Context, s *nodeclient.Session, q nodeBaselinePolicy) (*ecdsa.PublicKey, error) {
			if err := load(ctx, s, q); err != nil {
				return nil, err
			}
			return readPinnedBaselinePublic(verified.trust.ReceiptPublicPath, p.ReceiptFingerprint)
		},
		PrivateHTTPClient: func(ctx context.Context, s *nodeclient.Session, q nodeBaselinePolicy) (*http.Client, error) {
			if err := load(ctx, s, q); err != nil {
				return nil, err
			}
			return s.SessionBaselineHTTPClient(p.TransportEndpoint)
		},
		BeforePrivateRequest: func(ctx context.Context, s *nodeclient.Session, q nodeBaselinePolicy, i chunkwire.Intent) error {
			weight := 1
			if i.Action == "ensure_range" {
				weight = i.Count
			}
			if err := pacer.waitWeighted(ctx, time.Duration(verified.trust.RequestIntervalMillis)*time.Millisecond, weight); err != nil {
				return err
			}
			// Per-request current checked by outer operation before proof lock, not
			// re-entered here within the sequence lock.
			return local(ctx, s, q)
		},
		WithSourceFence: func(ctx context.Context, s *nodeclient.Session, q nodeBaselinePolicy, run func(context.Context, func(context.Context) error) error) error {
			if load(ctx, s, q) != nil {
				return errRebaselineSource
			}
			return withCoordinatedCoreSourceLease(ctx, p, func(c context.Context, recheck func(context.Context) error) error {
				verify := func(c context.Context) error {
					if c.Err() != nil || recheck(c) != nil || productionScratch(p, false) != nil || verifyLocalCorePins(cfg.root) != nil {
						return errRebaselineSource
					}
					return nil
				}
				if verify(c) != nil || productionScratch(p, true) != nil {
					return errRebaselineSource
				}
				if err := run(c, verify); err != nil {
					return err
				}
				return verify(c)
			})
		},
		ResolveCodec: func(ctx context.Context, s *nodeclient.Session, q nodeBaselinePolicy) (unwrappedNodeBaselineCodec, error) {
			bad := unwrappedNodeBaselineCodec{}
			if err := load(ctx, s, q); err != nil {
				return bad, err
			}
			private, err := readPinnedRecoveryKey(verified.trust.RecoveryPrivatePath, p.RecoveryFingerprint)
			if err != nil {
				return bad, err
			}
			e, err := readPreparedBaselineEnvelope(child.Name(), p.Workspace, p.NodeID)
			if err != nil {
				return bad, err
			}
			defer clear(e.Ciphertext)
			if e.Intent.KeyID != p.Capture.Scope.KeyID || e.Intent.KeyEpoch != p.Capture.KeyEpoch || e.Intent.RecoveryFingerprint != p.RecoveryFingerprint || e.Intent.EnvelopeSHA256 != p.EnvelopeSHA256 {
				return bad, errRebaselineSource
			}
			handle, err := snapshotstream.OpenSnapshotRecoveryEnvelope(e.scope(), e.Ciphertext, private)
			if err != nil {
				return bad, err
			}
			codec, err := snapshotstream.New(handle, p.Capture.MaxPlainBytes)
			if err != nil {
				return bad, err
			}
			if load(ctx, s, q) != nil {
				return bad, errRebaselineSource
			}
			return unwrappedNodeBaselineCodec{Codec: codec, Scope: p.Capture.Scope, Generation: p.Capture.Generation, KeyEpoch: p.Capture.KeyEpoch, WrappedKeyRef: p.WrappedKeyRef, RecoveryFingerprint: p.RecoveryFingerprint}, nil
		},
	}, nil
}

// Source-only explicit orchestration. The existing outer device lock is held
// by the caller; no candidate polling or automatic source upload is enabled.
// All transport operations are exact staged proof-bound endpoints.
const rebaselineProposalAckProgressPrefix = "Rebaseline proposal acknowledgement paused: "

func rebaselineProposalAckProgress(stage string) bool {
	return stage == "local-reference-publish" || nodeclient.ValidRebaselineProposalAckStage(stage)
}

func observeRebaselineProposalAck(out io.Writer, stage string) {
	if !rebaselineProposalAckProgress(stage) {
		return
	}
	// One fixed local observation per failed attempt, never a raw error or ID.
	line := rebaselineProposalAckProgressPrefix + stage
	if out != nil {
		_, _ = fmt.Fprintln(out, line)
	}
	fmt.Fprintln(os.Stderr, line)
}

func retainRebaselineProposalReference(child *os.File, ref nodeclient.RebaselineSourceProposalResult) error {
	raw, e := json.Marshal(ref)
	if e != nil || nodePublish(child, rebaselineSourceProposalFile, raw) != nil {
		return errRebaselineSource
	}
	return nil
}

// rebaselineSourceProgressFile lets a later supervisor cycle skip staged
// uploads this attempt already completed (envelope mirrors, custody record).
// It is a local work cache, never an authorization: the staged backend still
// requires the committed mirrors and verified custody before begin/commit,
// and any non-transient capture refusal drops the cache so they are redone.
const rebaselineSourceProgressFile = "rebaseline-source-progress.json"

type rebaselineSourceProgress struct {
	OperationID     string `json:"operationId"`
	ProposalSHA256  string `json:"proposalSHA256"`
	EnvelopesSHA256 string `json:"envelopesSHA256,omitempty"`
	CustodySHA256   string `json:"custodySHA256,omitempty"`
}

func readRebaselineSourceProgress(child *os.File, operationID, proposal string) rebaselineSourceProgress {
	fresh := rebaselineSourceProgress{OperationID: operationID, ProposalSHA256: proposal}
	raw, e := nodeRead(filepath.Join(child.Name(), rebaselineSourceProgressFile), 4096)
	if e != nil {
		return fresh
	}
	defer clear(raw)
	var p rebaselineSourceProgress
	if json.Unmarshal(raw, &p) != nil || p.OperationID != operationID || p.ProposalSHA256 != proposal {
		return fresh
	}
	return p
}

func writeRebaselineSourceProgress(child *os.File, p rebaselineSourceProgress) {
	raw, e := json.Marshal(p)
	if e == nil {
		e = replacePhysicalMetadata(child, rebaselineSourceProgressFile, raw)
	}
	if e != nil {
		fmt.Fprintf(os.Stderr, "control_plane rebaseline: progress not recorded (steps are redone next cycle): %v\n", e)
	}
}

// runNativeRebaselineSource tags any failure with the step it stopped at, so
// the supervisor observation and rebaseline-status name it.
func runNativeRebaselineSource(ctx context.Context, o nodeOptions, dir *os.File, meta nodePinned, node string, session *nodeclient.Session, operationID, workspacePublic, targetSchema string, out io.Writer) error {
	step := "local-checks"
	err := runNativeRebaselineSourceSteps(ctx, &step, o, dir, meta, node, session, operationID, workspacePublic, targetSchema, out)
	return rebaselineAtStep(step, err)
}

func runNativeRebaselineSourceSteps(ctx context.Context, step *string, o nodeOptions, dir *os.File, meta nodePinned, node string, session *nodeclient.Session, operationID, workspacePublic, targetSchema string, out io.Writer) error {
	if session == nil || dir == nil || ctx.Err() != nil {
		return rebaselineStop("rebaseline_session_unavailable", "no enrolled session or the supervisor is stopping")
	}
	cfg, err := loadPhysicalProvision(o, dir, meta, node)
	if err != nil {
		return rebaselineStop("rebaseline_physical_policy_unavailable", "physical provision does not load: "+err.Error())
	}
	if !recoveryFingerprint.MatchString(targetSchema) {
		return rebaselineStop("rebaseline_target_schema_invalid", "attempt target schema digest is malformed")
	}
	anchor, err := readRebaselineSourceAnchor(o, cfg, rebaselineSourceAnchorPath)
	if err != nil {
		return err
	}
	if anchor.WorkspaceRecoveryPublicPath != workspacePublic || !rebaselineAnchorMatchesAttempt(o.state, cfg, operationID, targetSchema, anchor) {
		return rebaselineStop("rebaseline_anchor_attempt_mismatch", "anchor no longer matches attempt "+operationID+" target "+targetSchema)
	}
	if verifyRebaselineSchemaSelection(o.state, cfg, operationID, targetSchema) != nil {
		return rebaselineStop("rebaseline_schema_selection_mismatch", "retained schema selection for "+operationID+" does not equal target "+targetSchema)
	}
	if targetSchema != cfg.policy.Source.Capture.ExpectedSchema {
		*step = "schema-check"
		if err = checkRebaselineSourceSchema(ctx, cfg.policy.Source, targetSchema); err != nil {
			return err
		}
	}
	*step = "preparation"
	prepared, err := prepareNativeRebaseline(ctx, o, dir, meta, node, session, operationID, workspacePublic)
	if err != nil {
		return rebaselineWrap(err, "rebaseline_preparation_failed", "preparing attempt "+operationID+": "+err.Error())
	}
	child, err := openNodeStateDirectory(filepath.Join(o.state, "rebaseline-"+operationID))
	if err != nil {
		return err
	}
	defer child.Close()
	if verifyRebaselineSchemaSelection(o.state, cfg, operationID, targetSchema) != nil {
		return errRebaselineSource
	}
	anchor, err = readRebaselineSourceAnchor(o, cfg, rebaselineSourceAnchorPath)
	if err != nil || anchor.WorkspaceRecoveryPublicPath != workspacePublic || !rebaselineAnchorMatchesAttempt(o.state, cfg, operationID, targetSchema, anchor) {
		return errRebaselineSource
	}
	if anchor.AutoRebaseline && targetSchema != cfg.policy.Source.Capture.ExpectedSchema {
		prepared.TargetSchemaSHA256 = targetSchema
	}
	const proposalFile = rebaselineSourceProposalFile
	*step = "proposal-reference"
	var ref nodeclient.RebaselineSourceProposalResult
	if raw, e := nodeRead(filepath.Join(child.Name(), proposalFile), 8192); e == nil {
		defer clear(raw)
		if !decodeCanonicalBaseline(raw, &ref) || !recoveryFingerprint.MatchString(ref.ProposalSHA256) || ref.Status != "awaiting-owner" {
			return errRebaselineSource
		}
	} else if !os.IsNotExist(e) {
		return errRebaselineSource
	} else {
		*step = "proposal-submit"
		body, e := json.Marshal(prepared)
		if e != nil {
			return errRebaselineSource
		}
		ref, e = resolveRebaselineCandidateAck(ctx, body, prepared.Preparation.ExpiresAt, time.Now, session.ReadRebaselineCandidateAck, session.ProposeRebaselineSource)
		if e != nil {
			observeRebaselineProposalAck(out, nodeclient.RebaselineProposalAckStage(e))
			return e
		}
		if retainRebaselineProposalReference(child, ref) != nil {
			observeRebaselineProposalAck(out, "local-reference-publish")
			return errRebaselineSource
		}
	}
	*step = "approval-read"
	rawApproval, err := session.ReadRebaselineSourceApproval(ctx, operationID, ref.ProposalSHA256)
	if err != nil {
		return err
	}
	*step = "approval-verify"
	cfg, err = loadPhysicalProvision(o, dir, meta, node)
	if err != nil {
		return err
	}
	a, err := readRebaselineSourceApproval(rawApproval, cfg.owner, time.Now().Unix())
	if err != nil || a.Witness.ProposalSHA256 != ref.ProposalSHA256 || a.Proposal.OperationID != operationID || a.Proposal.Workspace != meta.Workspace || a.Proposal.SourceNode != node || a.Proposal.Prior.PhysicalPolicySHA256 != cfg.digest || a.Proposal.SchemaSHA256 != targetSchema {
		return errRebaselineSource
	}
	anchor, err = readRebaselineSourceAnchor(o, cfg, rebaselineSourceAnchorPath)
	if err != nil || !rebaselineAnchorMatchesAttempt(o.state, cfg, operationID, targetSchema, anchor) || anchor.WorkspaceRecoveryPublicPath != workspacePublic {
		return errRebaselineSource
	}
	// Local scheduler observation only, never a grant. Only an exact verified
	// owner approval keeps active transfer retries on the short cadence.
	if _, err = fmt.Fprintln(out, "Native rebaseline approval verified."); err != nil {
		return err
	}
	if targetSchema != cfg.policy.Source.Capture.ExpectedSchema && checkRebaselineSourceSchema(ctx, cfg.policy.Source, targetSchema) != nil {
		return errRebaselineSource
	}
	*step = "local-envelopes"
	sealed, err := verifiedRebaselineSourceChild(o, a.Proposal, cfg)
	if err != nil {
		return err
	}
	defer sealed.Close()
	local, err := readPreparedBaselineEnvelope(sealed.Name(), meta.Workspace, node)
	if err != nil {
		return err
	}
	defer clear(local.Ciphertext)
	workspace, err := readPreparedEnvelopeMode(sealed.Name(), meta.Workspace, node, true)
	if err != nil {
		return err
	}
	defer clear(workspace.Ciphertext)
	protector, err := physicalProtector(cfg.root)
	if err != nil {
		return err
	}
	private, err := readPinnedRecoveryKey(filepath.Join(cfg.root.LocalCustodyDir, localRecoveryPrivate), a.Proposal.Target.SourceRecoveryFingerprint)
	if err != nil {
		return err
	}
	delta, err := readPhysicalKey(sealed.Name(), meta.Workspace, node, protector, private)
	if err != nil {
		return err
	}
	defer clear(delta.LocalWrapped)
	defer clear(delta.Envelope.Ciphertext)
	*step = "envelope-mirror"
	envelopes := []nativePreparedEnvelope{local, workspace, delta.Envelope}
	mirrored := provisioningHash([]byte(local.Intent.EnvelopeSHA256 + workspace.Intent.EnvelopeSHA256 + delta.Envelope.Intent.EnvelopeSHA256))
	progress := readRebaselineSourceProgress(child, operationID, ref.ProposalSHA256)
	if progress.EnvelopesSHA256 != mirrored {
		for _, e := range envelopes {
			if ctx.Err() != nil || time.Now().Unix() >= a.Proposal.ExpiresAt {
				return errRebaselineSource
			}
			if err = session.StoreRebaselineSourceEnvelope(ctx, operationID, ref.ProposalSHA256, e.Intent, e.Ciphertext); err != nil {
				return err
			}
		}
		progress.EnvelopesSHA256 = mirrored
		writeRebaselineSourceProgress(child, progress)
	} else if ctx.Err() != nil || time.Now().Unix() >= a.Proposal.ExpiresAt {
		return errRebaselineSource
	}
	*step = "setup-read"
	setup, err := session.ReadRebaselineSourceSetup(ctx, operationID, ref.ProposalSHA256)
	if err != nil {
		return err
	}
	if !bytes.Equal(setup.Approval, rawApproval) {
		return errRebaselineSource
	}
	pair := localOwnerProposal{Trust: setup.Package.Trust, Policy: setup.Package.Policy, OwnerPublicDER: setup.Package.OwnerPublicDER}
	current := func(c context.Context, s *nodeclient.Session, signed signedRebaselineSourceApproval) error {
		if signed != a || s == nil || time.Now().Unix() >= a.Proposal.ExpiresAt {
			return errRebaselineSource
		}
		return s.VerifyRebaselineSourceSetup(c, operationID, ref.ProposalSHA256)
	}
	*step = "staged-custody-bundle"
	bundle, err := stageNativeRebaselineSource(ctx, o, dir, meta, node, session, rawApproval, pair, current)
	if err != nil {
		return err
	}
	defer clear(bundle)
	*step = "custody-record"
	if custody := provisioningHash(bundle); progress.CustodySHA256 != custody {
		if err = session.RecordRebaselineSourceCustody(ctx, operationID, ref.ProposalSHA256, bundle); err != nil {
			return err
		}
		progress.CustodySHA256 = custody
		writeRebaselineSourceProgress(child, progress)
	}
	// The staged backend independently requires the retained verified
	// custody record before begin and commit; this native acknowledgement
	// alone is explicitly not an authority grant.
	*step = "staged-capture"
	if err = captureNativeRebaselineSource(ctx, o, dir, meta, node, session, rawApproval, pair, current, out); err != nil {
		if !rebaselineRetrySoon(err) {
			// The backend may have refused because a mirror or custody
			// record is missing: redo them on the next cycle.
			writeRebaselineSourceProgress(child, rebaselineSourceProgress{OperationID: operationID, ProposalSHA256: ref.ProposalSHA256})
		}
		return err
	}
	*step = "completion-record"
	_, policy, err := rebaselineSourcePolicy(o, cfg, rawApproval, pair)
	if err != nil {
		return err
	}
	return recordRebaselineSourceComplete(sealed, cfg, policy, operationID, ref.ProposalSHA256)
}
