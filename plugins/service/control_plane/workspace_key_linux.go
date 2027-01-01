//go:build linux && !android

package main

import (
	"bytes"
	"crypto/hpke"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
)

// Shared workspace key (Stage 2), mirror of kms/workspace-key-release.ts.
// Every approved device holds the same workspace recovery key, so it opens
// every workspace-recovery envelope itself instead of a per-recipient rewrap.
const workspaceKeyDomain = "wick/control-plane/workspace-key-release/v1\x00"

// Earlier builds stored the key here; now it is only removed (migration).
const legacyWorkspaceKeyFile = "workspace-key.json"

// Receiver of workspace-recovery envelopes (sync/key-envelope-registry.ts WORKSPACE_RECOVERY_RECIPIENT).
const workspaceRecoveryReceiver = "workspace-recovery"

var errWorkspaceKey = errors.New("shared workspace key unavailable")

type workspaceKeyBinding struct {
	Workspace, RecipientNode, RecipientRecoveryFingerprint, WorkspaceRecoveryFingerprint string
	Epoch                                                                                uint32
}

func (b workspaceKeyBinding) info() ([]byte, error) {
	if !syncReference.MatchString(b.Workspace) || !syncReference.MatchString(b.RecipientNode) || b.Epoch == 0 ||
		!recoveryFingerprint.MatchString(b.RecipientRecoveryFingerprint) || !recoveryFingerprint.MatchString(b.WorkspaceRecoveryFingerprint) ||
		b.RecipientRecoveryFingerprint == b.WorkspaceRecoveryFingerprint {
		return nil, errWorkspaceKey
	}
	raw, e := json.Marshal([]any{b.Workspace, b.RecipientNode, b.RecipientRecoveryFingerprint, b.WorkspaceRecoveryFingerprint, b.Epoch})
	if e != nil {
		return nil, errWorkspaceKey
	}
	return append([]byte(workspaceKeyDomain), raw...), nil
}

// openReleasedWorkspaceKey opens the sealed seed with the device's Join
// recovery key and proves it derives the pinned workspace recovery public key.
func openReleasedWorkspaceKey(sealed []byte, recipient hpke.PrivateKey, b workspaceKeyBinding) (hpke.PrivateKey, []byte, error) {
	info, e := b.info()
	if e != nil || recipient == nil {
		return nil, nil, errWorkspaceKey
	}
	seed, e := hpke.Open(recipient, hpke.HKDFSHA256(), hpke.AES256GCM(), info, sealed)
	if e != nil || len(seed) != 32 {
		clear(seed)
		return nil, nil, errWorkspaceKey
	}
	key, e := hpke.MLKEM768X25519().NewPrivateKey(seed)
	if e != nil {
		clear(seed)
		return nil, nil, errWorkspaceKey
	}
	if h := sha256.Sum256(key.PublicKey().Bytes()); hex.EncodeToString(h[:]) != b.WorkspaceRecoveryFingerprint {
		clear(seed)
		return nil, nil, errWorkspaceKey
	}
	return key, seed, nil
}

// In-memory only (owner rule: no data/recovery key material at rest once
// the node uses KMS via Gate). Fetched after start through Gate and wiped on
// replacement; a restart needs a fresh fetch, so a revoked device (KMS
// refuses) can no longer open R2 data.
var workspaceKeyCache struct {
	sync.Mutex
	seed        []byte
	epoch       uint32
	fingerprint string
}

// cacheWorkspaceKey keeps the opened key in memory. A newer epoch replaces an
// older one; an equal epoch must carry the same fingerprint.
func cacheWorkspaceKey(epoch uint32, fingerprint string, seed []byte) error {
	if epoch == 0 || len(seed) != 32 || !recoveryFingerprint.MatchString(fingerprint) {
		return errWorkspaceKey
	}
	c := &workspaceKeyCache
	c.Lock()
	defer c.Unlock()
	if c.seed != nil && (c.epoch > epoch || c.epoch == epoch && c.fingerprint != fingerprint) {
		return errWorkspaceKey
	}
	clear(c.seed)
	c.seed, c.epoch, c.fingerprint = bytes.Clone(seed), epoch, fingerprint
	return nil
}

// forgetWorkspaceKey wipes the cached key (revoke observed, shutdown).
func forgetWorkspaceKey() {
	c := &workspaceKeyCache
	c.Lock()
	defer c.Unlock()
	clear(c.seed)
	c.seed, c.epoch, c.fingerprint = nil, 0, ""
}

// workspaceRecoveryPrivate returns the in-memory shared workspace key for
// opening workspace-recovery envelopes of any later baseline or delta.
func workspaceRecoveryPrivate() (hpke.PrivateKey, uint32, error) {
	c := &workspaceKeyCache
	c.Lock()
	defer c.Unlock()
	if c.seed == nil {
		return nil, 0, errWorkspaceKey
	}
	key, e := hpke.MLKEM768X25519().NewPrivateKey(c.seed)
	if e != nil {
		return nil, 0, errWorkspaceKey
	}
	if h := sha256.Sum256(key.PublicKey().Bytes()); hex.EncodeToString(h[:]) != c.fingerprint {
		return nil, 0, errWorkspaceKey
	}
	return key, c.epoch, nil
}

// removeLegacyWorkspaceKeyFile deletes the at-rest copy written by earlier
// builds. Called only after a successful fetch from KMS (migration).
func removeLegacyWorkspaceKeyFile(dir string) {
	if dir != "" && canonicalNodePath(dir) {
		_ = os.Remove(filepath.Join(dir, legacyWorkspaceKeyFile))
	}
}
