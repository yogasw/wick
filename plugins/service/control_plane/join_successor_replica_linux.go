//go:build linux && !android

package main

import (
	"bytes"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/yogasw/wick/pkg/replica"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
)

const sourceSuccessorFile = "source-join-successor.json"
const successorReplicaTrustFile = "replica-trust.json"
const successorReplicaEpoch = 2

type retainedSourceSuccessor struct {
	Trust      nodeclient.SignedSourceJoinTrust `json:"trust"`
	Scope      nodeclient.JoinChallengeScope    `json:"scope"`
	AcceptedAt int64                            `json:"acceptedAt"`
}

// Same schema as the existing core reader. No new core route, arbitrary
// plugin trust selection or grant signing capability is introduced.
type successorReplicaTrust struct {
	Workspace             string `json:"workspace"`
	Graph                 string `json:"graph"`
	Node                  string `json:"node"`
	RecoveryFingerprint   string `json:"recoveryFingerprint"`
	Epoch                 uint64 `json:"epoch"`
	GrantPublicPath       string `json:"grantPublicPath"`
	ReceiptPublicPath     string `json:"receiptPublicPath"`
	RemoteApplyPublicPath string `json:"remoteApplyPublicPath"`
	RecoveryPrivatePath   string `json:"recoveryPrivatePath"`
	PermitDirectory       string `json:"permitDirectory"`
	LocalPolicyPath       string `json:"localPolicyPath"`
	OwnerPolicyPublicPath string `json:"ownerPolicyPublicPath"`
	LocalGrantPrivatePath string `json:"localGrantPrivatePath"`
	AuthorityStatePath    string `json:"authorityStatePath"`
}

func successorReplicaDescriptor(t r2JoinTrust) successorReplicaTrust {
	d := t.PermitDirectory
	return successorReplicaTrust{
		Workspace: t.Workspace, Graph: t.Graph, Node: t.Node, RecoveryFingerprint: t.RecoveryFingerprint, Epoch: successorReplicaEpoch,
		GrantPublicPath: filepath.Join(d, "grant.der"), ReceiptPublicPath: filepath.Join(d, "receipt.der"),
		RemoteApplyPublicPath: filepath.Join(d, "remote.der"), RecoveryPrivatePath: t.RecoveryPrivatePath, PermitDirectory: d,
		LocalPolicyPath: filepath.Join(d, "policy.json"), OwnerPolicyPublicPath: filepath.Join(d, "owner.der"),
		LocalGrantPrivatePath: filepath.Join(d, "grant.key"), AuthorityStatePath: filepath.Join(d, "authority-state.json"),
	}
}
func exactSuccessorFile(dir *os.File, name string, raw []byte) error {
	if old, e := nodeRead(filepath.Join(dir.Name(), name), int64(len(raw))); e == nil {
		if !bytes.Equal(old, raw) {
			return errJoinR2Native
		}
		return nil
	} else if !os.IsNotExist(e) {
		return e
	}
	return nodePublish(dir, name, raw)
}

func retainSourceSuccessor(dir *os.File, q retainedSourceSuccessor) error {
	raw, e := json.Marshal(q)
	if e != nil {
		return e
	}
	return exactSuccessorFile(dir, sourceSuccessorFile, raw)
}
func readSourceSuccessor(s pairingStatus, dir *os.File) (*retainedSourceSuccessor, *ecdsa.PublicKey, error) {
	raw, e := nodeRead(filepath.Join(s.State, sourceSuccessorFile), 16384)
	if os.IsNotExist(e) {
		return nil, nil, nil
	}
	if e != nil {
		return nil, nil, e
	}
	var q retainedSourceSuccessor
	if !decodeCanonicalBaseline(raw, &q) || q.AcceptedAt <= 0 || q.AcceptedAt > time.Now().UnixMilli() || q.Trust.Claims.Resume == nil {
		return nil, nil, errJoinR2Native
	}
	o := nodeOptions{state: s.State, credential: s.Credential}
	a, e := readBaselineRootAnchor(o)
	if e != nil {
		return nil, nil, e
	}
	v, active, e := sourceJoinProvision(o, dir, a)
	if e != nil || !active {
		return nil, nil, errJoinR2Native
	}
	d := q.Trust.Claims.Decision
	pin, e := verifySourceJoinTrust(&q.Trust, d, a, v, time.UnixMilli(q.AcceptedAt), q.Scope)
	if e != nil || sourceJoinEvidence(o, dir, d) != nil || d.SourceNode != s.NodeID || d.Workspace != s.Workspace {
		return nil, nil, errJoinR2Native
	}
	return &q, pin, nil
}

func sourceSuccessorIntentMatches(q retainedSourceSuccessor, i nodeclient.JoinRestoreIntent) bool {
	d, r := q.Trust.Claims.Decision, q.Trust.Claims.Resume
	return r != nil &&
		i.Workspace == d.Workspace &&
		i.GraphID == d.GraphID &&
		i.TicketHash == d.TicketHash &&
		i.SourceNode == d.SourceNode &&
		i.RecipientNode == r.RecipientNode &&
		i.RecipientFingerprint == r.RecipientFingerprint &&
		i.RecipientRecoveryFingerprint == r.RecoveryFingerprint &&
		i.SourceRecoveryFingerprint == q.Trust.Claims.SourceRecoveryFingerprint &&
		i.ManifestDigest == d.ManifestDigest &&
		i.ReceiptDigest == d.ReceiptDigest &&
		i.Generation == d.Generation &&
		i.KeyEpoch == d.KeyEpoch &&
		i.Dataset == d.Dataset &&
		i.WorkspaceRecoveryFingerprint != "" &&
		i.WorkspaceRecoveryEnvelopeSHA256 != "" &&
		i.WorkspaceRecoveryKeyID != ""
}

func sourceSuccessorSchemaMatches(cfg loadedPhysical, p nodeclient.SignedJoinRestorePermit) bool {
	target := cfg.policy.Source.Capture.ExpectedSchema
	return recoveryFingerprint.MatchString(target) && p.Preview != nil && p.SchemaDigest == target && p.Preview.SchemaDigest == target
}

func currentSourceSuccessorIntent(s pairingStatus, dir *os.File, q retainedSourceSuccessor, p nodeclient.SignedJoinRestorePermit) bool {
	i := p.Intent
	if !sourceSuccessorIntentMatches(q, i) || p.Preview == nil {
		return false
	}
	o := nodeOptions{state: s.State, credential: s.Credential}
	a, e := readBaselineRootAnchor(o)
	if e != nil {
		return false
	}
	cfg, e := loadPhysicalProvision(o, dir, nodePinned{a.MachineOrigin, a.Workspace, "linux"}, a.NodeID)
	if e != nil || cfg.state == o.state || !sourceSuccessorSchemaMatches(cfg, p) ||
		!sourceJoinDecisionMatchesPhysical(q.Trust.Claims.Decision, cfg) || i.PolicyEpoch != cfg.policy.Remote.BaselinePolicyEpoch || i.WorkspaceRecoveryKeyID != cfg.policy.Remote.BaselineKeyID {
		return false
	}
	w, e := readPreparedEnvelopeMode(cfg.state, a.Workspace, a.NodeID, true)
	if e != nil {
		return false
	}
	defer clear(w.Ciphertext)
	return w.Intent.KeyID == i.WorkspaceRecoveryKeyID && w.Intent.KeyEpoch == i.KeyEpoch && w.Intent.RecoveryFingerprint == i.WorkspaceRecoveryFingerprint && w.Intent.EnvelopeSHA256 == i.WorkspaceRecoveryEnvelopeSHA256
}

// Source child directory is derived from the exact signed new ticket, not
// from the latest permit. Existing configured child is accepted only for
// the same derived exact path. Local recovery custody is not copied.
func sourceSuccessorChild(s pairingStatus, t r2JoinTrust, q retainedSourceSuccessor) (r2JoinTrust, error) {
	home, e := os.UserHomeDir()
	if e != nil {
		return t, e
	}
	child := filepath.Join(home, ".config", "wick-control-plane", "source-join-successor-"+q.Trust.Claims.Decision.TicketHash)
	if !nodePathsDisjoint(child, s.State) || !nodePathsDisjoint(child, s.Credential) || !nodePathsDisjoint(child, t.RecoveryPrivatePath) || t.PermitDirectory != child && !nodePathsDisjoint(child, t.PermitDirectory) {
		return t, errJoinR2Native
	}
	dir, e := privatePairParent(home, child)
	if e != nil {
		return t, e
	}
	dir.Close()
	t.PermitDirectory = child
	return t, nil
}

// Prepare the new protected trust descriptor only after the exact independently
// signed historical preview. No grant/private policy is generated by plugin;
// core's existing PrepareCoreProposal generates a fresh grant for this child
// when the operator explicitly selects it and the fresh catalog pair is ready.
func prepareSuccessorReplicaTrust(s pairingStatus, t r2JoinTrust, pin *ecdsa.PublicKey, d nodeclient.JoinDecision, p nodeclient.SignedJoinRestorePermit, pins nodeclient.JoinBootstrapPins, previousDir string) error {
	if previousDir == "" || !canonicalNodePath(previousDir) {
		return errJoinR2Native
	}
	if previousDir != t.PermitDirectory {
		priorDir, e := openNodeStateDirectory(previousDir)
		if e != nil {
			return e
		}
		defer priorDir.Close()
		if !nodePathsDisjoint(previousDir, t.PermitDirectory) {
			return errJoinR2Native
		}
		for _, name := range []string{"automatic-approval.json", "policy.json", "authority-state.json"} {
			if _, e := os.Lstat(filepath.Join(previousDir, name)); !os.IsNotExist(e) {
				return errJoinR2Native
			}
		}
	}
	if !s.Enrolled || t.Node != s.NodeID || t.Workspace != s.Workspace || t.Graph != d.GraphID || t.RecoveryFingerprint == "" ||
		!nodePathsDisjoint(t.PermitDirectory, s.State) ||
		!nodePathsDisjoint(t.PermitDirectory, s.Credential) ||
		!nodePathsDisjoint(t.PermitDirectory, t.RecoveryPrivatePath) || nodeclient.VerifyHistoricalJoinRestorePreview(p, pin, d, s.NodeID, t.RecoveryFingerprint, time.Now()) != nil {
		return errJoinR2Native
	}
	if _, e := r2JoinRecovery(t); e != nil {
		return e
	}
	dir, e := openNodeStateDirectory(t.PermitDirectory)
	if e != nil {
		return e
	}
	defer dir.Close()
	seen := map[string]bool{}
	for i, x := range []struct{ name, value string }{{"join.der", pins.JoinPublicDER}, {"owner.der", pins.OwnerPublicDER}, {"receipt.der", pins.ReceiptPublicDER}, {"remote.der", pins.RemotePublicDER}} {
		k, raw, e := parseJoinPin(x.value)
		if e != nil || seen[x.value] || i == 0 && (pin == nil || !pin.Equal(k)) {
			return errJoinR2Native
		}
		seen[x.value] = true
		if previousDir != t.PermitDirectory {
			prior, e := nodeRead(filepath.Join(previousDir, x.name), 4096)
			if e != nil || !bytes.Equal(prior, raw) {
				return errJoinR2Native
			}
		}
		if e = exactSuccessorFile(dir, x.name, raw); e != nil {
			return e
		}
	}
	raw, e := json.Marshal(p)
	if e != nil {
		return e
	}
	if e = exactSuccessorFile(dir, "r2-import-ready.json", raw); e != nil {
		return e
	}
	descriptor := successorReplicaDescriptor(t)
	raw, e = json.Marshal(descriptor)
	if e != nil {
		return e
	}
	// Core independently generates grant only on fresh child path. No old
	// draft/proposal/owner approval, grant or policy is copied into it.
	return exactSuccessorFile(dir, successorReplicaTrustFile, raw)
}

// Check exact selected protected child and public pins, not the existence
// of a stale epoch-1 marker or mere configured path. This is advisory local
// gating; core still requires its new independent owner-signed mapping.
func selectedSuccessorReplicaTrust(s pairingStatus, t r2JoinTrust, pin *ecdsa.PublicKey, d nodeclient.JoinDecision, pins nodeclient.JoinBootstrapPins, match func(nodeclient.SignedJoinRestorePermit) bool) bool {
	if match == nil {
		return false
	}
	home, e := os.UserHomeDir()
	if e != nil {
		return false
	}
	path := filepath.Join(t.PermitDirectory, successorReplicaTrustFile)
	if replica.ConfiguredTrustFile(home) != path {
		return false
	}
	raw, e := nodeRead(path, 16384)
	if e != nil {
		return false
	}
	var got successorReplicaTrust
	if !decodeCanonicalBaseline(raw, &got) || got != successorReplicaDescriptor(t) {
		return false
	}
	for _, x := range []struct{ name, value string }{{"join.der", pins.JoinPublicDER}, {"owner.der", pins.OwnerPublicDER}, {"receipt.der", pins.ReceiptPublicDER}, {"remote.der", pins.RemotePublicDER}} {
		_, expected, e := parseJoinPin(x.value)
		if e != nil {
			return false
		}
		found, e := nodeRead(filepath.Join(t.PermitDirectory, x.name), 4096)
		if e != nil || !bytes.Equal(found, expected) {
			return false
		}
	}
	raw, e = nodeRead(filepath.Join(t.PermitDirectory, "r2-import-ready.json"), 16384)
	if e != nil {
		return false
	}
	var p nodeclient.SignedJoinRestorePermit
	return json.Unmarshal(raw, &p) == nil && match(p) && nodeclient.VerifyHistoricalJoinRestorePreview(p, pin, d, s.NodeID, t.RecoveryFingerprint, time.Now()) == nil
}

func (c *pairingController) successorReplicaSelected(s pairingStatus) bool {
	if !s.Enrolled || !c.successorJoinFence() {
		return false
	}
	t, pin, e := readR2JoinTrust()
	if e != nil || t.SameNodeValidationOnly {
		return false
	}
	if x, e := readRetainedJoinSuccessor(s, t, pin); e != nil {
		return false
	} else if x != nil {
		old, e := readOriginalJoinBootstrap(s)
		if e != nil {
			return false
		}
		if filepath.Base(t.PermitDirectory) != "join-successor-"+x.Successor.Body.Decision.TicketHash {
			return false
		}
		child, e := successorJoinTrust(s, t, x)
		if e != nil || child.PermitDirectory != t.PermitDirectory {
			return false
		}
		return selectedSuccessorReplicaTrust(s, child, pin, x.Successor.Body.Decision, old.Token.Pins, func(p nodeclient.SignedJoinRestorePermit) bool { return x.Successor.MatchesRestoreIntent(p.Intent) })
	}
	dir, e := openNodeStateDirectory(s.State)
	if e != nil {
		return false
	}
	defer dir.Close()
	q, sourcePin, e := readSourceSuccessor(s, dir)
	if e != nil || q == nil || !sourcePin.Equal(pin) {
		return false
	}
	if filepath.Base(t.PermitDirectory) != "source-join-successor-"+q.Trust.Claims.Decision.TicketHash {
		return false
	}
	child, e := sourceSuccessorChild(s, t, *q)
	if e != nil || child.PermitDirectory != t.PermitDirectory {
		return false
	}
	return selectedSuccessorReplicaTrust(s, child, pin, q.Trust.Claims.Decision, q.Trust.Claims.Pins, func(p nodeclient.SignedJoinRestorePermit) bool { return currentSourceSuccessorIntent(s, dir, *q, p) })
}

var errSuccessorReplicaSelection = errors.New("select exact protected successor replica trust before new mapping")
