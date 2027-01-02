//go:build linux && !android

package main

import (
	"bytes"
	"crypto/hkdf"
	"crypto/hpke"
	"crypto/sha256"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// Backup v2 key path. Two recipients per object (backupV2Keyring):
//
//  1. local: a dedicated subkey HKDF-SHA256(node recovery key, "wick-backup-v2")
//     of the node's baseline recovery key, read through the same same-node-local
//     custody path physical sync uses (root anchor → local custody dir →
//     recovery-private.bin pinned by baseline-envelope-prepared.json). It opens
//     in any fresh process and after a restart, and is independent of the
//     page-delta keys (which rotate on every rebaseline).
//  2. workspace: the shared workspace recovery key. Sealing needs only the
//     pinned public key (root-owned rebaseline source anchor); opening needs
//     the KMS-released private key (join on a new server, in memory only).
const (
	backupV2SubkeyInfo = "wick-backup-v2"
	backupV2LocalEpoch = 1
	// The workspace slot is matched by public-key fingerprint; the epoch is
	// informational (the seal-only path does not know the KMS epoch).
	backupV2WorkspaceSealEpoch = 1
)

// backupV2KeySources are the key paths tried, in order (fakes in tests).
type backupV2KeySources struct {
	local           func() (hpke.PrivateKey, error)         // node recovery key (local custody)
	workspace       func() (hpke.PrivateKey, uint32, error) // KMS-released workspace key in memory
	workspacePublic func() (hpke.PublicKey, error)          // pinned workspace public key (seal only)
}

// deriveBackupV2Subkey is the dedicated backup key of one node: never the
// recovery key itself, so a backup object never opens a baseline envelope.
func deriveBackupV2Subkey(recovery hpke.PrivateKey, workspace string) (hpke.PrivateKey, error) {
	if recovery == nil || !syncReference.MatchString(workspace) {
		return nil, errors.New("backup subkey input invalid")
	}
	raw, e := recovery.Bytes() // may alias the key's own storage: never clear it
	if e != nil || len(raw) == 0 {
		return nil, errors.New("recovery key not serializable")
	}
	seed, e := hkdf.Key(sha256.New, raw, []byte(workspace), backupV2SubkeyInfo+"\x00"+workspace, 32)
	defer clear(seed)
	if e != nil {
		return nil, e
	}
	return hpke.MLKEM768X25519().NewPrivateKey(bytes.Clone(seed))
}

// buildBackupV2Keyring collects every available slot. It fails with
// backup_v2_key_unavailable (and each path's reason) when no slot can open.
func buildBackupV2Keyring(workspace string, src backupV2KeySources) (backupV2Keyring, error) {
	var k backupV2Keyring
	var why, used []string
	if src.local != nil {
		if rec, e := src.local(); e != nil {
			why = append(why, "local custody: "+e.Error())
		} else if sub, e := deriveBackupV2Subkey(rec, workspace); e != nil {
			why = append(why, "local custody: "+e.Error())
		} else if s, e := newBackupV2Slot(sub, nil, backupV2LocalEpoch); e == nil {
			k.slots, used = append(k.slots, s), append(used, "local_custody_subkey")
		}
	}
	wsDone := false
	if src.workspace != nil {
		if priv, epoch, e := src.workspace(); e != nil {
			why = append(why, "workspace key: not in memory (KMS release happens at join)")
		} else if s, e := newBackupV2Slot(priv, nil, epoch); e == nil {
			k.slots, used, wsDone = append(k.slots, s), append(used, "workspace_memory"), true
		}
	}
	if !wsDone && src.workspacePublic != nil {
		if pub, e := src.workspacePublic(); e != nil {
			why = append(why, "workspace public pin: "+e.Error())
		} else if s, e := newBackupV2Slot(nil, pub, backupV2WorkspaceSealEpoch); e == nil {
			k.slots, used = append(k.slots, s), append(used, "workspace_public")
		}
	}
	k.source = strings.Join(used, "+")
	if !k.canOpen() {
		return backupV2Keyring{}, fmt.Errorf("backup_v2_key_unavailable: no openable backup key (%s)", strings.Join(why, "; "))
	}
	return k, nil
}

// nodeBackupV2Keyring is the production key path for "node backup-v2",
// "backup-v2-restore" and "changes-sync".
func nodeBackupV2Keyring(o nodeOptions, workspace, node string) (backupV2Keyring, error) {
	return buildBackupV2Keyring(workspace, backupV2KeySources{
		local:           func() (hpke.PrivateKey, error) { return localBackupV2Recovery(o, workspace, node) },
		workspace:       workspaceRecoveryPrivate,
		workspacePublic: func() (hpke.PublicKey, error) { return pinnedWorkspaceRecoveryPublic(o.state, workspace, node) },
	})
}

// localBackupV2Recovery reads the node recovery key exactly like physical
// sync (readPinnedPhysicalKey): root anchor, same-node-local custody,
// fingerprint pinned by the prepared baseline envelope.
func localBackupV2Recovery(o nodeOptions, workspace, node string) (hpke.PrivateKey, error) {
	a, e := readBaselineRootAnchor(o)
	if e != nil {
		return nil, fmt.Errorf("root anchor unavailable: %v", e)
	}
	if a.Workspace != workspace || a.NodeID != node {
		return nil, errors.New("root anchor is for another workspace/node")
	}
	if a.CustodyMode != baselineLocalMode || !localCustodyDirValid(a.LocalCustodyDir) {
		return nil, errors.New("node is not in same-node-local custody")
	}
	original, e := readPreparedBaselineEnvelope(o.state, workspace, node)
	if e != nil {
		return nil, errors.New("baseline envelope not prepared in device state")
	}
	defer clear(original.Ciphertext)
	k, e := readPinnedRecoveryKey(filepath.Join(a.LocalCustodyDir, localRecoveryPrivate), original.Intent.RecoveryFingerprint)
	if e != nil {
		return nil, errors.New("recovery key missing or does not match the pinned fingerprint")
	}
	return k, nil
}

// pinnedWorkspaceRecoveryPublic reads the workspace public key from the
// root-owned rebaseline source anchor, pinned by the prepared workspace
// envelope fingerprint (same checks as readRebaselineSourceAnchor).
func pinnedWorkspaceRecoveryPublic(state, workspace, node string) (hpke.PublicKey, error) {
	path := rebaselineSourceAnchorPath
	if !canonicalNodePath(path) || !rootOwnedRebaselinePath(path) {
		return nil, errors.New(path + " missing or not a root-owned 0600 file")
	}
	raw, e := nodeRead(path, 8192)
	if e != nil {
		return nil, errors.New("read " + path + " failed")
	}
	defer clear(raw)
	var a rebaselineSourceAnchor
	if !decodeCanonicalBaseline(raw, &a) || a.Format != rebaselineSourceAnchorFormat || a.Workspace != workspace || a.SourceNode != node ||
		!canonicalNodePath(a.WorkspaceRecoveryPublicPath) || !recoveryFingerprint.MatchString(a.WorkspaceRecoveryFingerprint) {
		return nil, errors.New("rebaseline source anchor invalid for this node")
	}
	old, e := readPreparedEnvelopeMode(state, workspace, node, true)
	if e != nil {
		return nil, errors.New("prepared workspace envelope unreadable")
	}
	clear(old.Ciphertext)
	if old.Intent.RecoveryFingerprint != a.WorkspaceRecoveryFingerprint || !rootOwnedRebaselinePath(a.WorkspaceRecoveryPublicPath) {
		return nil, errors.New("workspace public pin does not match the prepared workspace envelope")
	}
	pub, e := nodeRead(a.WorkspaceRecoveryPublicPath, 4096)
	defer clear(pub)
	if e != nil || provisioningHash(pub) != a.WorkspaceRecoveryFingerprint {
		return nil, errors.New("workspace public key does not reproduce its fingerprint")
	}
	return hpke.MLKEM768X25519().NewPublicKey(pub)
}
