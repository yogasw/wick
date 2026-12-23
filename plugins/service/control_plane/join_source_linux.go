//go:build linux && !android

package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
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
	v, e := (&baselineProvisionedSource{o: o, anchor: a}).read()
	if e != nil {
		return e
	}
	if d.Workspace != v.policy.Workspace || d.SourceNode != v.policy.NodeID || d.GraphID != v.policy.GraphID || d.Dataset != v.policy.Capture.Scope.Dataset || d.Generation != v.policy.Capture.Generation || d.KeyEpoch != v.policy.Capture.KeyEpoch || d.Strategy != "logical-merge" {
		return errLogicalRuntime
	}
	j, e := baselineJournal(dir, v.policy)
	if e != nil {
		return e
	}
	var intent snapshotstream.BaselineIntent
	have, e := j.read("intent", &intent)
	if e != nil || !have || !baselineIntentAllowed(v.policy, intent) {
		return errLogicalRuntime
	}
	var prepared snapshot.PreparedFullBaseline
	have, e = j.read("prepared", &prepared)
	if e != nil || !have || !preparedBaselineAllowed(v.policy, intent, prepared) || prepared.ManifestSHA256 != d.ManifestDigest {
		return errLogicalRuntime
	}
	var ack nodeBaselineAck
	have, e = j.read("receipt", &ack)
	if e != nil || !have {
		return errLogicalRuntime
	}
	pin, e := readPinnedBaselinePublic(v.trust.ReceiptPublicPath, v.policy.ReceiptFingerprint)
	if e != nil || !validBaselineAck(prepared, pin, ack) {
		return errLogicalRuntime
	}
	// Canonical provider wire receipt has raw URL-safe signature, unlike
	// the local Go []byte journal representation.
	wire, e := json.Marshal(struct {
		Claims    []json.RawMessage `json:"claims"`
		Signature string            `json:"signature"`
	}{ack.Receipt.Claims, base64.RawURLEncoding.EncodeToString(ack.Receipt.Signature)})
	if e != nil {
		return errLogicalRuntime
	}
	h := sha256.Sum256(wire)
	if hex.EncodeToString(h[:]) != d.ReceiptDigest {
		return errLogicalRuntime
	}
	return nil
}
func (c *pairingController) sourceJoinTick(ctx context.Context, s pairingStatus, pinPath string) (string, error) {
	if !s.Enrolled || !canonicalNodePath(pinPath) {
		return "Source join pin unavailable", errLogicalRuntime
	}
	raw, e := nodeRead(pinPath, 4096)
	if e != nil {
		return "Source join pin unavailable", e
	}
	pin, _, e := parseJoinPin(base64.RawURLEncoding.EncodeToString(raw))
	if e != nil {
		return "Source join pin invalid", e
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
		return "Enrollment unavailable", errLogicalRuntime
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
	policy := func(ctx context.Context, d nodeclient.JoinDecision, scope nodeclient.JoinChallengeScope) error {
		if ctx.Err() != nil || scope.SourceNode != enrolled.NodeID || !reflect.DeepEqual(d, challenge.Decision) {
			return errLogicalRuntime
		}
		return sourceJoinEvidence(nodeOptions{state: s.State, credential: s.Credential}, dir, d)
	}
	// Retain exact opaque offer to retry ambiguous transport acknowledgements.
	// The file contains neither the challenge secret nor expected response.
	name := "join-offer-" + challenge.Scope.ChallengeID + ".json"
	var offer nodeclient.JoinChallengeOffer
	if filepath.Base(name) != name {
		return "Invalid challenge", errLogicalRuntime
	}
	saved, e := nodeRead(filepath.Join(s.State, name), 8192)
	if e == nil {
		if json.Unmarshal(saved, &offer) != nil || !reflect.DeepEqual(offer.Scope, challenge.Scope) || policy(ctx, challenge.Decision, challenge.Scope) != nil {
			return "Source challenge state invalid", errLogicalRuntime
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
			return "Cannot retain source challenge", errLogicalRuntime
		}
	} else {
		return "Source challenge journal unavailable", e
	}
	if e = session.SubmitJoinChallengeOffer(ctx, offer); e != nil {
		return "Source challenge awaiting acknowledgement", e
	}
	return "Source recovery challenge sent", nil
}
