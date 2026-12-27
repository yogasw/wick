//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
)

const joinSuccessorFile = "join-successor-selector.json"

type retainedJoinSuccessor struct {
	Successor  nodeclient.SignedJoinSuccessor `json:"successor"`
	AcceptedAt int64                          `json:"acceptedAt"`
}

func readOriginalJoinBootstrap(s pairingStatus) (localJoinBootstrap, error) {
	var b localJoinBootstrap
	raw, e := nodeRead(filepath.Join(s.State, joinBootstrapFile), 8192)
	if e != nil {
		return b, e
	}
	if json.Unmarshal(raw, &b) != nil || b.Origin != s.Origin || b.Workspace != s.Workspace || !canonicalNodePath(b.RecoveryPrivatePath) {
		return b, errJoinR2Native
	}
	return b, nil
}

// The existing historical bootstrap and global replica trust remain untouched.
// The successor marker is a write-once independently signed exact decision,
// not permission for live storage or applying an old mapping.
func readRetainedJoinSuccessor(s pairingStatus, t r2JoinTrust, pin *ecdsa.PublicKey) (*retainedJoinSuccessor, error) {
	raw, e := nodeRead(filepath.Join(s.State, joinSuccessorFile), 16384)
	if errors.Is(e, os.ErrNotExist) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	var x retainedJoinSuccessor
	if !decodeCanonicalBaseline(raw, &x) || x.AcceptedAt <= 0 || x.AcceptedAt > time.Now().UnixMilli() {
		return nil, errJoinR2Native
	}
	old, e := readOriginalJoinBootstrap(s)
	if e != nil || old.RecoveryPrivatePath != t.RecoveryPrivatePath || old.Workspace != t.Workspace || t.Node != s.NodeID || old.Token.Decision.GraphID != t.Graph {
		return nil, errJoinR2Native
	}
	oldPin, _, e := parseJoinPin(old.Token.Pins.JoinPublicDER)
	if e != nil || pin == nil || !pin.Equal(oldPin) {
		return nil, errJoinR2Native
	}
	h := nodeclient.JoinSuccessorHint{OldTicketHash: x.Successor.Body.OldTicketHash, NewTicketHash: x.Successor.Body.Decision.TicketHash}
	if nodeclient.VerifyJoinSuccessor(x.Successor, pin, old.Token.Decision, h, s.NodeID, s.Fingerprint, t.RecoveryFingerprint, time.UnixMilli(x.AcceptedAt)) != nil {
		return nil, errJoinR2Native
	}
	if _, e = r2JoinRecovery(t); e != nil {
		return nil, e
	}
	return &x, nil
}
func successorJoinTrust(s pairingStatus, t r2JoinTrust, x *retainedJoinSuccessor) (r2JoinTrust, error) {
	if x == nil {
		return t, nil
	}
	home, e := os.UserHomeDir()
	if e != nil {
		return t, e
	}
	oldDir := filepath.Dir(t.RecoveryPrivatePath)
	child := filepath.Join(filepath.Dir(oldDir), "join-successor-"+x.Successor.Body.Decision.TicketHash)
	if t.PermitDirectory != oldDir && t.PermitDirectory != child {
		return t, errJoinR2Native
	}
	if t.PermitDirectory != child && !nodePathsDisjoint(child, t.PermitDirectory) || !nodePathsDisjoint(child, s.State) || !nodePathsDisjoint(child, s.Credential) || !nodePathsDisjoint(child, t.RecoveryPrivatePath) {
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

func retainJoinSuccessor(ctx context.Context, s pairingStatus, dir *os.File, t r2JoinTrust, pin *ecdsa.PublicKey, h nodeclient.JoinSuccessorHint, p nodeclient.SignedJoinSuccessor, now time.Time) (*retainedJoinSuccessor, error) {
	if ctx.Err() != nil || dir == nil || dir.Name() != s.State || !s.Enrolled {
		return nil, errJoinR2Native
	}
	prior, e := readRetainedJoinSuccessor(s, t, pin)
	if e != nil {
		return nil, e
	}
	if prior != nil {
		if prior.Successor != p {
			return nil, errJoinR2Native
		}
		return prior, nil
	}
	old, e := readOriginalJoinBootstrap(s)
	if e != nil || old.RecoveryPrivatePath != t.RecoveryPrivatePath || t.Node != s.NodeID || t.Workspace != s.Workspace || old.Token.Decision.GraphID != t.Graph {
		return nil, errJoinR2Native
	}
	oldPin, _, e := parseJoinPin(old.Token.Pins.JoinPublicDER)
	if e != nil || pin == nil || !pin.Equal(oldPin) || nodeclient.VerifyJoinSuccessor(p, pin, old.Token.Decision, h, s.NodeID, s.Fingerprint, t.RecoveryFingerprint, now) != nil {
		return nil, errJoinR2Native
	}
	if _, e = r2JoinRecovery(t); e != nil {
		return nil, e
	}
	x := retainedJoinSuccessor{p, now.UnixMilli()}
	if _, e = successorJoinTrust(s, t, &x); e != nil {
		return nil, e
	}
	raw, e := json.Marshal(x)
	if e != nil || nodePublish(dir, joinSuccessorFile, raw) != nil {
		return nil, errJoinR2Native
	}
	return &x, nil
}

func (c *pairingController) successorJoinFence() bool {
	state, _, _ := c.pairPaths()
	if state == "" {
		return false
	}
	for _, name := range []string{joinSuccessorFile, rebaselineActiveFile, sourceSuccessorFile} {
		_, e := os.Lstat(filepath.Join(state, name))
		if e == nil || !os.IsNotExist(e) {
			return true
		}
	}
	return false
}
func successorPreviewReady(s pairingStatus, t r2JoinTrust, pin *ecdsa.PublicKey, x *retainedJoinSuccessor) bool {
	if x == nil {
		return false
	}
	raw, e := nodeRead(filepath.Join(t.PermitDirectory, "r2-import-ready.json"), 16384)
	if e != nil {
		return false
	}
	var p nodeclient.SignedJoinRestorePermit
	return json.Unmarshal(raw, &p) == nil && x.Successor.MatchesRestoreIntent(p.Intent) && nodeclient.VerifyHistoricalJoinRestorePreview(p, pin, x.Successor.Body.Decision, s.NodeID, t.RecoveryFingerprint, time.Now()) == nil
}
func retainSuccessorPreview(t r2JoinTrust, pin *ecdsa.PublicKey, s pairingStatus, x *retainedJoinSuccessor, p nodeclient.SignedJoinRestorePermit) error {
	if x == nil || !x.Successor.MatchesRestoreIntent(p.Intent) || nodeclient.VerifyHistoricalJoinRestorePreview(p, pin, x.Successor.Body.Decision, s.NodeID, t.RecoveryFingerprint, time.Now()) != nil {
		return errJoinR2Native
	}
	dir, e := openNodeStateDirectory(t.PermitDirectory)
	if e != nil {
		return e
	}
	defer dir.Close()
	raw, e := json.Marshal(p)
	if e != nil {
		return e
	}
	if old, e := nodeRead(filepath.Join(dir.Name(), "r2-import-ready.json"), 16384); e == nil {
		if !bytes.Equal(old, raw) {
			return errJoinR2Native
		}
		return nil
	} else if !os.IsNotExist(e) {
		return e
	}
	return nodePublish(dir, "r2-import-ready.json", raw)
}
