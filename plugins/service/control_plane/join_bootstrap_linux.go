//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"crypto/hpke"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"time"

	"github.com/yogasw/wick/pkg/replica"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
)

const joinBootstrapFile = "logical-join-bootstrap.json"

type localJoinBootstrap struct {
	Origin              string             `json:"origin"`
	Workspace           string             `json:"workspace"`
	Token               joinBootstrapToken `json:"token"`
	RecoveryPrivatePath string             `json:"recoveryPrivatePath"`
}

func (c *pairingController) joinBootstrapAvailable() bool {
	state, _, _ := c.pairPaths()
	return state != "" && !absent(filepath.Join(state, joinBootstrapFile))
}

// Prepare recipient custody before ticket consumption. The persisted bootstrap
// contains public signed decision/pins only, never ticket or bearer. A distinct
// protected recovery key is created once outside enrolled device state.
func (c *pairingController) prepareJoinBootstrap(ctx context.Context, s pairingStatus, t gatePairingToken) error {
	if ctx.Err() != nil || t.Join == nil || s.Enrolled || s.State == "" || s.Origin != t.Origin || s.Workspace != t.Workspace {
		return errJoinBootstrapSetup
	}
	home, e := os.UserHomeDir()
	if e != nil || !canonicalNodePath(home) {
		return errJoinBootstrapSetup
	}
	recoveryDir := filepath.Join(home, ".config", "wick-control-plane", "join-"+t.Join.Decision.TicketHash)
	if !nodePathsDisjoint(recoveryDir, s.State) || !nodePathsDisjoint(recoveryDir, s.Credential) {
		return errJoinBootstrapSetup
	}
	parent, e := privatePairParent(home, recoveryDir)
	if e != nil {
		return e
	}
	defer parent.Close()
	path := filepath.Join(recoveryDir, "recovery-private.bin")
	record := localJoinBootstrap{Origin: t.Origin, Workspace: t.Workspace, Token: *t.Join, RecoveryPrivatePath: path}
	raw, e := json.Marshal(record)
	if e != nil {
		return e
	}
	dir, lock, e := nodeState(s.State)
	if e != nil {
		return e
	}
	defer dir.Close()
	defer lock.Close()
	if existing, e := nodeRead(filepath.Join(s.State, joinBootstrapFile), 8192); e == nil {
		if !bytes.Equal(existing, raw) {
			return errJoinBootstrapSetup
		}
		key, e := nodeRead(path, 4096)
		defer clear(key)
		if e != nil {
			return errJoinBootstrapSetup
		}
		_, e = hpke.MLKEM768X25519().NewPrivateKey(key)
		return e
	} else if !errors.Is(e, os.ErrNotExist) {
		return errJoinBootstrapSetup
	}
	if !absent(path) {
		key, e := nodeRead(path, 4096)
		defer clear(key)
		if e != nil {
			return errJoinBootstrapSetup
		}
		if _, e = hpke.MLKEM768X25519().NewPrivateKey(key); e != nil {
			return errJoinBootstrapSetup
		}
		return nodePublish(dir, joinBootstrapFile, raw)
	}
	key, e := hpke.MLKEM768X25519().GenerateKey()
	if e != nil {
		return e
	}
	private, e := key.Bytes()
	if e != nil {
		return e
	}
	defer clear(private)
	if e = nodePublish(parent, "recovery-private.bin", private); e != nil {
		return e
	}
	return nodePublish(dir, joinBootstrapFile, raw)
}

// Join token already binds the exact signed decision. On each native tick,
// bind the local public recovery key to the enrolled heartbeat and answer
// only this retained invitation's exact challenge using local custody.
func (c *pairingController) joinBootstrapTick(ctx context.Context, s pairingStatus) (string, error) {
	if !s.Enrolled || !s.HeartbeatReady {
		return "Waiting for enrolled device", errJoinBootstrapSetup
	}
	dir, lock, e := nodeState(s.State)
	if e != nil {
		return "Waiting for protected device", e
	}
	defer dir.Close()
	defer lock.Close()
	raw, e := nodeRead(filepath.Join(s.State, joinBootstrapFile), 8192)
	if e != nil {
		return "Join setup unavailable", e
	}
	var b localJoinBootstrap
	if json.Unmarshal(raw, &b) != nil || b.Origin != s.Origin || b.Workspace != s.Workspace || !canonicalNodePath(b.RecoveryPrivatePath) || !nodePathsDisjoint(b.RecoveryPrivatePath, s.State) || !nodePathsDisjoint(b.RecoveryPrivatePath, s.Credential) {
		return "Join setup invalid", errJoinBootstrapSetup
	}
	pin, _, e := parseJoinPin(b.Token.Pins.JoinPublicDER)
	if e != nil {
		return "Join signer unavailable", e
	}
	private, e := nodeRead(b.RecoveryPrivatePath, 4096)
	if e != nil {
		return "Recovery custody unavailable", e
	}
	defer clear(private)
	recovery, e := hpke.MLKEM768X25519().NewPrivateKey(private)
	if e != nil {
		return "Recovery custody invalid", e
	}
	keys, e := nodeKeys(s.Credential, s.State)
	if e != nil {
		return "Device custody unavailable", e
	}
	defer keys.clear()
	meta, device, e := loadNode(s.State, keys)
	if e != nil {
		return "Device enrollment unavailable", e
	}
	client, e := nodeclient.New(meta.Origin, meta.Workspace, c.roots, device)
	if e != nil {
		return "Gate unavailable", e
	}
	var enrolled protectedEnrollment
	if nodeReadJSON(filepath.Join(s.State, sessionFile), &enrolled) != nil {
		return "Enrollment unavailable", errJoinBootstrapSetup
	}
	db, seq, e := nodeSequences(ctx, s.State, false)
	if e != nil {
		return "Device proof unavailable", e
	}
	defer db.Close()
	session, e := client.ResumeSession(keys.session, enrolled.Envelope, nodeclient.SessionIdentity{NodeID: enrolled.NodeID, Platform: meta.Platform, Device: &device.PublicKey}, seq)
	if e != nil {
		return "Enrollment unavailable", e
	}
	if !c.successorJoinFence() {
		if e = installJoinTrustSkeleton(b, enrolled.NodeID, recovery); e != nil {
			return "Pinned join trust setup unavailable", e
		}
	}
	// A status-only heartbeat already carries the signed-enrollment successor
	// hint. Re-supplying a historic recovery key to an expired or completed
	// Join re-enters the private queue/authority graph on every poll.
	status, e := session.ReadDatabaseJoinStatus(ctx, s.Version)
	reconcile := func() (nodeclient.DatabaseJoinProgress, error) {
		return session.HeartbeatDatabaseJoin(ctx, s.Version, recovery.PublicKey().Bytes())
	}
	// An already registered challenge is read first, not recreated via
	// the full authority graph on every one-minute possession poll.
	if e == nil && status.Successor == nil && joinRecoveryRegistrationNeeded(status.State) {
		status, e = c.reconcileJoinRecovery(s, b.Token.Decision.TicketHash, status, time.Now(), reconcile)
	}
	if e != nil {
		return "Waiting for Gate join authorization", e
	}
	// Existing enrolled heartbeat carries the singular successor hint.
	var successor *retainedJoinSuccessor
	t, trustPin, te := readR2JoinTrust()
	if te == nil && t.SameNodeValidationOnly {
		te = errJoinR2Native // validation-only trust never bootstraps a Join
	}
	if te == nil {
		successor, te = readRetainedJoinSuccessor(s, t, trustPin)
		if te != nil {
			return "Successor trust unavailable; old Join fenced", te
		}
		if status.Successor != nil && c.cfg(cfgJoinR2Runtime) == "true" {
			if successor == nil {
				signed, se := session.ReadJoinSuccessor(ctx, *status.Successor)
				if se != nil || signed == nil {
					return "Waiting for exact approved successor", errJoinBootstrapSetup
				}
				successor, se = retainJoinSuccessor(ctx, s, dir, t, trustPin, *status.Successor, *signed, time.Now())
				if se != nil {
					return "Successor signed approval rejected", se
				}
			} else if successor.Successor.Body.OldTicketHash != status.Successor.OldTicketHash || successor.Successor.Body.Decision.TicketHash != status.Successor.NewTicketHash {
				return "Successor changed; old Join fenced", errJoinBootstrapSetup
			}
		}
	} else if c.successorJoinFence() || status.Successor != nil {
		return "Successor pinned trust unavailable", te
	}
	if status.Successor != nil && c.cfg(cfgJoinR2Runtime) != "true" {
		return "Successor restore disabled", nil
	}
	decision := b.Token.Decision
	var challenge *nodeclient.JoinRecipientChallenge
	if successor != nil {
		if c.cfg(cfgJoinR2Runtime) != "true" {
			return "Successor restore disabled", nil
		}
		decision = successor.Successor.Body.Decision
		if time.Now().UnixMilli() >= successor.Successor.Body.ExpiresAt {
			return "Successor possession window ended; current restore permit required", nil
		}
		challenge, e = session.PollJoinRecipientChallengeForTicket(ctx, decision.TicketHash)
	} else {
		if status.State == "expired" || status.State == "awaiting-artifact" {
			return "Join " + status.State, nil
		}
		challenge, e = session.PollJoinRecipientChallenge(ctx)
	}
	if e != nil {
		return "Waiting for recovery proof", e
	}
	if challenge == nil {
		// A nil exact challenge can reflect completion or expiry. Reconcile
		// the same key through the independent authority, but bound absent
		// challenge retries to three minutes (or a verified wake).
		if successor == nil && status.State == "awaiting-recovery-proof" {
			status, e = c.reconcileJoinRecovery(s, decision.TicketHash, status, time.Now(), reconcile)
			if e != nil {
				return "Waiting for Gate join authorization", e
			}
		}
		return "Join " + status.State, nil
	}
	policy := func(ctx context.Context, d nodeclient.JoinDecision, scope nodeclient.JoinChallengeScope) error {
		if ctx.Err() != nil || !reflect.DeepEqual(d, decision) || scope.RecipientNode != enrolled.NodeID || scope.Workspace != meta.Workspace {
			return errJoinBootstrapSetup
		}
		return nil
	}
	answer, e := nodeclient.AnswerJoinChallenge(ctx, *challenge, pin, time.Now(), recovery, policy)
	if e != nil {
		return "Recovery proof rejected", e
	}
	if e = session.SubmitJoinChallengeAnswer(ctx, answer); e != nil {
		return "Recovery proof pending retry", e
	}
	return "Recovery possession confirmed", nil
}

// The one-token recipient derives its protected trust paths without asking
// the user for a server path. Only public authority pins are written here;
// the catalog-approved private mapping draft and signed approval must still
// exist before core can load the connected authority.
func installJoinTrustSkeleton(b localJoinBootstrap, node string, recovery hpke.PrivateKey) error {
	if recovery == nil || node == "" {
		return errJoinBootstrapSetup
	}
	home, e := os.UserHomeDir()
	if e != nil {
		return errJoinBootstrapSetup
	}
	return installJoinTrustSkeletonAt(b, node, recovery, home, filepath.Dir(b.RecoveryPrivatePath))
}
func installJoinTrustSkeletonAt(b localJoinBootstrap, node string, recovery hpke.PrivateKey, home, custody string) error {
	trustPath := replica.ConfiguredTrustFile(home)
	if trustPath == "" || recovery == nil || node == "" || !canonicalNodePath(b.RecoveryPrivatePath) || !canonicalNodePath(custody) {
		return errJoinBootstrapSetup
	}
	root, e := privatePairParent(home, filepath.Dir(trustPath))
	if e != nil {
		return e
	}
	defer root.Close()
	dir, e := openNodeStateDirectory(custody)
	if e != nil {
		return e
	}
	defer dir.Close()
	exactWrite := func(dir *os.File, name string, raw []byte) error {
		path := filepath.Join(dir.Name(), name)
		if old, e := nodeRead(path, int64(len(raw))); e == nil {
			if !bytes.Equal(old, raw) {
				return errJoinBootstrapSetup
			}
			return nil
		} else if !errors.Is(e, os.ErrNotExist) {
			return errJoinBootstrapSetup
		}
		return nodePublish(dir, name, raw)
	}
	for _, pin := range []struct{ name, value string }{{"join.der", b.Token.Pins.JoinPublicDER}, {"owner.der", b.Token.Pins.OwnerPublicDER}, {"receipt.der", b.Token.Pins.ReceiptPublicDER}, {"remote.der", b.Token.Pins.RemotePublicDER}} {
		_, raw, e := parseJoinPin(pin.value)
		if e != nil {
			return e
		}
		if e = exactWrite(dir, pin.name, raw); e != nil {
			return e
		}
	}
	type trustSkeleton struct {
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
	f := trustSkeleton{Workspace: b.Workspace, Graph: b.Token.Decision.GraphID, Node: node, RecoveryFingerprint: replica.Fingerprint(recovery.PublicKey().Bytes()), Epoch: 1, GrantPublicPath: filepath.Join(custody, "grant.der"), ReceiptPublicPath: filepath.Join(custody, "receipt.der"), RemoteApplyPublicPath: filepath.Join(custody, "remote.der"), RecoveryPrivatePath: b.RecoveryPrivatePath, PermitDirectory: custody, LocalPolicyPath: filepath.Join(custody, "policy.json"), OwnerPolicyPublicPath: filepath.Join(custody, "owner.der"), LocalGrantPrivatePath: filepath.Join(custody, "grant.key"), AuthorityStatePath: filepath.Join(custody, "authority-state.json")}
	raw, e := json.Marshal(f)
	if e != nil {
		return e
	}
	// A different existing source/target trust must never be replaced.
	return exactWrite(root, filepath.Base(trustPath), raw)
}
