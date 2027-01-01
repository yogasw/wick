//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/hpke"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/yogasw/wick/pkg/replica"
	"os"
	"path/filepath"
	"reflect"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshot"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
)

const cfgJoinSourcePin = "logical_join_source_public_pin"

// Source offer checks current local signed baseline policy and exact retained
// same-node signed receipt, not DB contents or the dashboard's status label.
func sourceJoinEvidence(o nodeOptions, dir *os.File, d nodeclient.JoinDecision) error {
	a, e := readBaselineRootAnchor(o)
	if e != nil {
		return e
	}
	v, active, e := sourceJoinProvision(o, dir, a)
	if e != nil {
		return e
	}
	if active {
		cfg, e := loadPhysicalProvision(o, dir, nodePinned{a.MachineOrigin, a.Workspace, "linux"}, a.NodeID)
		if e != nil {
			return e
		}
		if !sourceJoinDecisionMatchesPhysical(d, cfg) {
			return errJoinSourceRuntime
		}
		return nil
	}
	if d.Workspace != v.policy.Workspace || d.SourceNode != v.policy.NodeID || d.GraphID != v.policy.GraphID || d.Dataset != v.policy.Capture.Scope.Dataset || d.Generation != v.policy.Capture.Generation || d.KeyEpoch != v.policy.Capture.KeyEpoch || d.Strategy != "logical-merge" {
		return errJoinSourceRuntime
	}
	j, e := baselineJournal(dir, v.policy)
	if e != nil {
		return e
	}
	var intent snapshotstream.BaselineIntent
	have, e := j.read("intent", &intent)
	if e != nil || !have || !baselineIntentAllowed(v.policy, intent) {
		return errJoinSourceRuntime
	}
	var prepared snapshot.PreparedFullBaseline
	have, e = j.read("prepared", &prepared)
	if e != nil || !have || !preparedBaselineAllowed(v.policy, intent, prepared) || prepared.ManifestSHA256 != d.ManifestDigest {
		return errJoinSourceRuntime
	}
	var ack nodeBaselineAck
	have, e = j.read("receipt", &ack)
	if e != nil || !have {
		return errJoinSourceRuntime
	}
	pin, e := readPinnedBaselinePublic(v.trust.ReceiptPublicPath, v.policy.ReceiptFingerprint)
	if e != nil || !validBaselineAck(prepared, pin, ack) {
		return errJoinSourceRuntime
	}
	hash, e := sourceJoinReceiptDigest(ack.Receipt.Claims, ack.Receipt.Signature)
	if e != nil || hash != d.ReceiptDigest {
		return errJoinSourceRuntime
	}
	return nil
}

func sourceJoinDecisionMatchesPhysical(d nodeclient.JoinDecision, cfg loadedPhysical) bool {
	p := cfg.policy
	return d.Workspace == p.Source.Workspace && d.SourceNode == p.Source.NodeID && d.GraphID == p.Source.GraphID &&
		d.Dataset == p.Source.Capture.Scope.Dataset && d.Generation == 1 && d.KeyEpoch == p.Remote.BaselineKeyEpoch &&
		d.ManifestDigest == p.Remote.BaselineManifestSHA256 && d.ReceiptDigest == p.Remote.Chain.RootReceiptSHA256 && d.Strategy == "logical-merge"
}

// Active rebaseline source authority is never inferred from a challenge.
// The independently verified durable selector, exact child owner/custody
// bundle and retained physical root are required, even if the historical
// baseline upload window has expired. No fallback to original root.
func sourceJoinProvision(o nodeOptions, dir *os.File, a baselineRootAnchor) (verifiedBaselineProvisioning, bool, error) {
	var bad verifiedBaselineProvisioning
	if pending, e := rebaselineSourcePending(o.state); e != nil || pending {
		return bad, false, errJoinSourceRuntime
	}
	raw, e := nodeRead(filepath.Join(o.state, rebaselineActiveFile), rebaselineActiveLimit)
	if os.IsNotExist(e) {
		v, e := (&baselineProvisionedSource{o: o, anchor: a}).read()
		return v, false, e
	}
	if e != nil {
		return bad, false, e
	}
	defer clear(raw)
	var selection nodeclient.RebaselineSourceActivation
	if !decodeCanonicalBaseline(raw, &selection) {
		return bad, false, errJoinSourceRuntime
	}
	cfg, e := loadPhysicalProvision(o, dir, nodePinned{a.MachineOrigin, a.Workspace, "linux"}, a.NodeID)
	if e != nil || cfg.root != a || cfg.state == o.state {
		return bad, false, errJoinSourceRuntime
	}
	activation, e := verifyRebaselineActiveReceipt(selection.Activation, cfg.receipt, time.Now().Unix())
	if e != nil {
		return bad, false, e
	}
	child, e := openNodeStateDirectory(cfg.state)
	if e != nil {
		return bad, false, e
	}
	defer child.Close()
	bundleRaw, e := nodeRead(filepath.Join(child.Name(), productionBundleFile), productionBundleLimit)
	if e != nil {
		return bad, false, e
	}
	defer clear(bundleRaw)
	if verifyActivatedCustody(a, child, cfg.policy.Source, activation.Body.DecidedAt) != nil {
		return bad, false, errJoinSourceRuntime
	}
	again, e := nodeRead(filepath.Join(child.Name(), productionBundleFile), productionBundleLimit)
	if e != nil || !bytes.Equal(bundleRaw, again) {
		return bad, false, errJoinSourceRuntime
	}
	defer clear(again)
	var b baselineProvisioningBundle
	var t signedBaselineProductionTrust
	var tr baselineProductionTrust
	var c signedBaselineRecoveryCustody
	var cu baselineRecoveryCustody
	if !decodeCanonicalBaseline(bundleRaw, &b) || !decodeCanonicalBaseline(b.Trust, &t) || !decodeCanonicalBaseline(t.Trust, &tr) || !decodeCanonicalBaseline(b.Custody, &c) || !decodeCanonicalBaseline(c.Custody, &cu) {
		return bad, false, errJoinSourceRuntime
	}
	return verifiedBaselineProvisioning{bundle: b, trust: tr, policy: cfg.policy.Source, custody: cu, owner: cfg.owner}, true, nil
}

// The chunk receipt signer returns btoa(DER): RFC 4648 standard padded
// Base64, not the URL-safe encoding used by the join decision signature.
// Preserve the exact provider wire shape when binding a verified receipt.
func sourceJoinReceiptDigest(claims []json.RawMessage, signature []byte) (string, error) {
	wire, err := json.Marshal(struct {
		Claims    []json.RawMessage `json:"claims"`
		Signature []byte            `json:"signature"`
	}{claims, signature})
	if err != nil {
		return "", err
	}
	h := sha256.Sum256(wire)
	return hex.EncodeToString(h[:]), nil
}

const sourceJoinTrustDomain = "wick/control-plane/source-join-trust/v1\x00"
const sourceJoinResumeTrustDomain = "wick/control-plane/source-join-resume-trust/v1\x00"

// Join policy mirror of sync/join-policy.ts: one signed Join step lives at
// most joinStepTTLMillis (24h no-progress limit); ceremony slack 5 min.
const (
	joinStepTTLMillis     = int64(24 * time.Hour / time.Millisecond)
	joinCeremonyTTLMillis = int64(5 * time.Minute / time.Millisecond)
)

// Verify a public, narrowly scoped delegation using the existing root-pinned
// baseline owner key. The network cannot choose a new root or recovery key.
func verifySourceJoinTrust(s *nodeclient.SignedSourceJoinTrust, d nodeclient.JoinDecision, a baselineRootAnchor, v verifiedBaselineProvisioning, now time.Time, scope ...nodeclient.JoinChallengeScope) (*ecdsa.PublicKey, error) {
	if s == nil || v.owner == nil {
		return nil, errJoinSourceRuntime
	}
	q := s.Claims
	if !reflect.DeepEqual(q.Decision, d) || d.Strategy != "logical-merge" || d.Workspace != a.Workspace || d.SourceNode != a.NodeID || d.GraphID != a.GraphID || q.Origin != a.MachineOrigin || q.SourceRecoveryFingerprint != v.trust.RecoveryFingerprint || q.SourceRecoveryFingerprint != v.policy.RecoveryFingerprint || q.IssuedAt <= 0 || q.IssuedAt > now.UnixMilli() || q.ExpiresAt <= now.UnixMilli() {
		return nil, errJoinSourceRuntime
	}
	domain := sourceJoinTrustDomain
	if q.Resume == nil {
		if q.ExpiresAt != d.ExpiresAt+joinCeremonyTTLMillis || q.IssuedAt >= d.ExpiresAt || d.ExpiresAt-q.IssuedAt > joinStepTTLMillis {
			return nil, errJoinSourceRuntime
		}
	} else {
		domain = sourceJoinResumeTrustDomain
		if len(scope) != 1 || scope[0].TicketHash != d.TicketHash || scope[0].SourceNode != d.SourceNode || scope[0].RecipientNode != q.Resume.RecipientNode || scope[0].RecoveryFingerprint != q.Resume.RecoveryFingerprint || scope[0].ReceiptDigest != d.ReceiptDigest || !syncReference.MatchString(q.Resume.RecipientNode) || !validReceiverFingerprint(q.Resume.RecipientFingerprint) || !recoveryFingerprint.MatchString(q.Resume.RecoveryFingerprint) || q.ExpiresAt-q.IssuedAt > joinStepTTLMillis {
			return nil, errJoinSourceRuntime
		}
	}
	body, e := json.Marshal(q)
	if e != nil || !verifyProvisioningSignature(v.owner, domain, body, s.Signature) {
		return nil, errJoinSourceRuntime
	}
	ownerDER, e := x509.MarshalPKIXPublicKey(v.owner)
	if e != nil {
		return nil, e
	}
	seen := map[string]bool{base64.RawURLEncoding.EncodeToString(ownerDER): true}
	var pin *ecdsa.PublicKey
	for i, raw := range []string{q.Pins.JoinPublicDER, q.Pins.OwnerPublicDER, q.Pins.ReceiptPublicDER, q.Pins.RemotePublicDER} {
		if seen[raw] {
			return nil, errJoinSourceRuntime
		}
		seen[raw] = true
		p, _, e := parseJoinPin(raw)
		if e != nil {
			return nil, e
		}
		fp, e := nodeclient.Fingerprint(p)
		if e != nil || fp == a.OwnerFingerprint || fp == a.CustodySignerFingerprint || fp == v.trust.ReceiptFingerprint {
			return nil, errJoinSourceRuntime
		}
		if i == 0 {
			pin = p
		}
	}
	return pin, nil
}
func (c *pairingController) sourceJoinAvailable() bool {
	state, credential, _ := c.pairPaths()
	if state == "" || credential == "" {
		return false
	}
	_, e := readBaselineRootAnchor(nodeOptions{state: state, credential: credential})
	return e == nil
}
func installSourceJoinTrust(a baselineRootAnchor, v verifiedBaselineProvisioning, q nodeclient.SourceJoinTrustClaims) error {
	if v.custody.Mode == baselineLocalMode && (!localCustodyDirValid(a.LocalCustodyDir) || verifyLocalCorePins(a) != nil) {
		return errJoinSourceRuntime
	}
	if !canonicalNodePath(v.trust.RecoveryPrivatePath) || !nodePathsDisjoint(v.trust.RecoveryPrivatePath, a.State) || !nodePathsDisjoint(v.trust.RecoveryPrivatePath, a.Credential) {
		return errJoinSourceRuntime
	}
	raw, e := nodeRead(v.trust.RecoveryPrivatePath, 4096)
	if e != nil {
		return e
	}
	defer clear(raw)
	recovery, e := hpke.MLKEM768X25519().NewPrivateKey(raw)
	if e != nil || replica.Fingerprint(recovery.PublicKey().Bytes()) != q.SourceRecoveryFingerprint {
		return errJoinSourceRuntime
	}
	home, e := os.UserHomeDir()
	if e != nil || !canonicalNodePath(home) {
		return errJoinSourceRuntime
	}
	custody := filepath.Join(home, ".config", "wick-control-plane", "source-join-"+q.Decision.TicketHash)
	if !nodePathsDisjoint(custody, a.State) || !nodePathsDisjoint(custody, a.Credential) || !nodePathsDisjoint(custody, v.trust.RecoveryPrivatePath) {
		return errJoinSourceRuntime
	}
	dir, e := privatePairParent(home, custody)
	if e != nil {
		return e
	}
	dir.Close()
	b := localJoinBootstrap{Origin: q.Origin, Workspace: q.Decision.Workspace, Token: joinBootstrapToken{Decision: q.Decision, Pins: q.Pins}, RecoveryPrivatePath: v.trust.RecoveryPrivatePath}
	return installJoinTrustSkeletonAt(b, a.NodeID, recovery, home, custody)
}

func (c *pairingController) sourceJoinTick(ctx context.Context, s pairingStatus, pinPath string) (string, error) {
	if !s.Enrolled || (pinPath != "" && !canonicalNodePath(pinPath)) {
		return "Source join pin unavailable", errJoinSourceRuntime
	}
	var pin *ecdsa.PublicKey
	if pinPath != "" {
		raw, e := nodeRead(pinPath, 4096)
		if e != nil {
			return "Source join pin unavailable", e
		}
		pin, _, e = parseJoinPin(base64.RawURLEncoding.EncodeToString(raw))
		if e != nil {
			return "Source join pin invalid", e
		}
	}
	dir, lock, e := nodeState(s.State)
	if e != nil {
		return "Waiting for protected device", e
	}
	defer dir.Close()
	defer lock.Close()
	keys, e := nodeKeys(s.Credential, s.State)
	if e != nil {
		return "Source custody unavailable", e
	}
	defer keys.clear()
	meta, device, e := loadNode(s.State, keys)
	if e != nil {
		return "Device enrollment unavailable", e
	}
	client, e := nodeclient.New(meta.Origin, meta.Workspace, c.roots, device)
	if e != nil {
		return "Gate connection unavailable", e
	}
	var enrolled protectedEnrollment
	if nodeReadJSON(filepath.Join(s.State, sessionFile), &enrolled) != nil {
		return "Enrollment unavailable", errJoinSourceRuntime
	}
	db, seq, e := nodeSequences(ctx, s.State, false)
	if e != nil {
		return "Device sequence unavailable", e
	}
	defer db.Close()
	session, e := client.ResumeSession(keys.session, enrolled.Envelope, nodeclient.SessionIdentity{NodeID: enrolled.NodeID, Platform: meta.Platform, Device: &device.PublicKey}, seq)
	if e != nil {
		return "Enrollment unavailable", e
	}
	challenge, e := session.PollJoinSourceChallenge(ctx)
	if e != nil {
		return "Waiting for source challenge", e
	}
	if challenge == nil {
		return "No pending source challenge", nil
	}
	var anchor baselineRootAnchor
	var provision verifiedBaselineProvisioning
	var activeRebaseline bool
	if challenge.SourceTrust != nil {
		o := nodeOptions{state: s.State, credential: s.Credential}
		anchor, e = readBaselineRootAnchor(o)
		if e != nil {
			return "Source baseline trust unavailable", e
		}
		provision, activeRebaseline, e = sourceJoinProvision(o, dir, anchor)
		if e != nil {
			return "Source baseline trust unavailable", e
		}
		if meta.Origin != anchor.MachineOrigin || meta.Workspace != anchor.Workspace || enrolled.NodeID != anchor.NodeID {
			return "Source identity mismatch", errJoinSourceRuntime
		}
		p, e := verifySourceJoinTrust(challenge.SourceTrust, challenge.Decision, anchor, provision, time.Now(), challenge.Scope)
		if e != nil {
			return "Source authority delegation denied", e
		}
		if pin != nil && !pin.Equal(p) {
			return "Source authority pin mismatch", errJoinSourceRuntime
		}
		pin = p
	}
	if pin == nil {
		return "Waiting for baseline-owner source authorization", errJoinSourceRuntime
	}
	policy := func(ctx context.Context, d nodeclient.JoinDecision, scope nodeclient.JoinChallengeScope) error {
		if ctx.Err() != nil || scope.SourceNode != enrolled.NodeID || !reflect.DeepEqual(d, challenge.Decision) {
			return errJoinSourceRuntime
		}
		if _, e := os.Lstat(filepath.Join(s.State, rebaselineActiveFile)); e == nil && (challenge.SourceTrust == nil || challenge.SourceTrust.Claims.Resume == nil) {
			return errJoinSourceRuntime
		}
		return sourceJoinEvidence(nodeOptions{state: s.State, credential: s.Credential}, dir, d)
	}
	// Retain exact opaque offer to retry ambiguous transport acknowledgements.
	// The file contains neither the challenge secret nor expected response.
	name := "join-offer-" + challenge.Scope.ChallengeID + ".json"
	var offer nodeclient.JoinChallengeOffer
	if filepath.Base(name) != name {
		return "Invalid challenge", errJoinSourceRuntime
	}
	saved, e := nodeRead(filepath.Join(s.State, name), 8192)
	if e == nil {
		if json.Unmarshal(saved, &offer) != nil || !reflect.DeepEqual(offer.Scope, challenge.Scope) || policy(ctx, challenge.Decision, challenge.Scope) != nil {
			return "Source challenge state invalid", errJoinSourceRuntime
		}
		// Revalidate exact signed invitation/challenge through the native helper
		// before retrying stored opaque ciphertext; it is never replaced.
		if _, e = nodeclient.CreateJoinChallengeOffer(ctx, *challenge, pin, time.Now(), policy); e != nil {
			return "Source proof denied", e
		}
	} else if errors.Is(e, os.ErrNotExist) {
		offer, e = nodeclient.CreateJoinChallengeOffer(ctx, *challenge, pin, time.Now(), policy)
		if e != nil {
			return "Source receipt or owner decision not verified", e
		}
		serialized, e := json.Marshal(offer)
		if e != nil || nodePublish(dir, name, serialized) != nil {
			return "Cannot retain source challenge", errJoinSourceRuntime
		}
	} else {
		return "Source challenge journal unavailable", e
	}
	if challenge.SourceTrust != nil {
		if e = sourceJoinEvidence(nodeOptions{state: s.State, credential: s.Credential}, dir, challenge.Decision); e != nil {
			return "Source receipt unavailable", e
		}
		current, activeNow, e := sourceJoinProvision(nodeOptions{state: s.State, credential: s.Credential}, dir, anchor)
		if e != nil || activeNow != activeRebaseline || !reflect.DeepEqual(current.bundle, provision.bundle) {
			return "Source trust changed during join", errJoinSourceRuntime
		}
		if activeRebaseline {
			// New successor possession needs no global old mapping trust change.
			if challenge.SourceTrust.Claims.Resume == nil {
				return "Successor owner delegation required", errJoinSourceRuntime
			}
			existing, _, err := readSourceSuccessor(s, dir)
			if err != nil {
				return "Successor source trust unavailable", err
			}
			if existing != nil {
				if !reflect.DeepEqual(existing.Trust, *challenge.SourceTrust) || existing.Scope.RecipientNode != challenge.Scope.RecipientNode || existing.Scope.RecoveryFingerprint != challenge.Scope.RecoveryFingerprint || existing.Scope.ReceiptDigest != challenge.Scope.ReceiptDigest {
					return "Successor source trust changed", errJoinSourceRuntime
				}
			} else {
				if err = retainSourceSuccessor(dir, retainedSourceSuccessor{*challenge.SourceTrust, challenge.Scope, time.Now().UnixMilli()}); err != nil {
					return "Successor source trust retention failed", err
				}
			}
		} else if e = installSourceJoinTrust(anchor, current, challenge.SourceTrust.Claims); e != nil {
			return "Source trust setup unavailable", e
		}

	}
	if e = session.SubmitJoinChallengeOffer(ctx, offer); e != nil {
		return "Source challenge awaiting acknowledgement", e
	}
	return "Source recovery challenge sent", nil
}
