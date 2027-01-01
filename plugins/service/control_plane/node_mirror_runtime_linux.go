//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/chunkwire"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/sqlitepages"
)

const cfgMirrorRuntime = "physical_mirror_runtime"

// Node-side provisioning (root-owned 0600, like the rebaseline anchor).
// Production default; a var only so tests can point it at a temp dir.
var mirrorFollowerConfigPath = "/etc/wick/control-plane/mirror-follower.json"

const mirrorFollowerFormat = "wick-control-plane-mirror-follower-v1"

// Metadata only (lineage, generation, receipt digest): no key material.
const mirrorHeadFile = "mirror-head.json"

const mirrorMaxImage, mirrorReplayBudget = 4 << 30, 64 << 20

var errMirrorConfig = errors.New("mirror_follower_setup_required")

type mirrorFollowerConfig struct {
	Format             string `json:"format"`
	Workspace          string `json:"workspace"`
	SourceNode         string `json:"source_node"`
	Dataset            string `json:"dataset"`
	KeyID              string `json:"key_id"`
	GraphID            string `json:"graph_id"`
	PolicyEpoch        uint64 `json:"policy_epoch"`
	RootReceiptSHA256  string `json:"root_receipt_sha256"`
	ReceiptPublicPath  string `json:"receipt_public_path"`
	ReceiptFingerprint string `json:"receipt_fingerprint"`
	Database           string `json:"database"`
	Scratch            string `json:"scratch"`
}

type mirrorHeadRecord struct {
	Lineage       string `json:"lineage"`
	Generation    uint64 `json:"generation"`
	ReceiptSHA256 string `json:"receipt_sha256"`
}

func parseMirrorFollowerConfig(raw []byte) (mirrorFollowerConfig, error) {
	var c mirrorFollowerConfig
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&c) != nil || c.Format != mirrorFollowerFormat || !recoveryFingerprint.MatchString(c.GraphID) || c.PolicyEpoch < 1 ||
		!recoveryFingerprint.MatchString(c.RootReceiptSHA256) || !canonicalNodePath(c.ReceiptPublicPath) || !canonicalNodePath(c.Database) ||
		!canonicalNodePath(c.Scratch) || c.Workspace == "" || c.SourceNode == "" || c.Dataset == "" || c.KeyID == "" {
		return mirrorFollowerConfig{}, errMirrorConfig
	}
	return c, nil
}

// mirrorStartHead resumes the recorded head of the configured lineage, or
// starts it from the verified restored baseline (generation 1).
func mirrorStartHead(ctx context.Context, state string, c mirrorFollowerConfig) (mirrorHead, error) {
	var r mirrorHeadRecord
	if nodeReadJSON(filepath.Join(state, mirrorHeadFile), &r) == nil && r.Lineage == c.RootReceiptSHA256 && r.Generation > 1 && recoveryFingerprint.MatchString(r.ReceiptSHA256) {
		img, e := mirrorImage(ctx, c.Database, r.Generation, mirrorMaxImage)
		if e != nil {
			return mirrorHead{}, e
		}
		return mirrorHead{Lineage: r.Lineage, Generation: r.Generation, ReceiptSHA256: r.ReceiptSHA256, Image: img}, nil
	}
	return mirrorBaselineHead(ctx, c.Database, c.RootReceiptSHA256, mirrorMaxImage)
}

func recordMirrorHead(dir *os.File, h mirrorHead) error {
	raw, e := json.Marshal(mirrorHeadRecord{Lineage: h.Lineage, Generation: h.Generation, ReceiptSHA256: h.ReceiptSHA256})
	if e != nil {
		return e
	}
	_ = os.Remove(filepath.Join(dir.Name(), mirrorHeadFile))
	return nodePublish(dir, mirrorHeadFile, raw)
}

// mirrorServiceTick follows the source chain until caught up (bounded by ctx).
// Status strings map onto the existing physical runtime codes for Gate.
func (c *pairingController) mirrorServiceTick(ctx context.Context) (string, error) {
	if !rootOwnedRebaselinePath(mirrorFollowerConfigPath) {
		return "Setup required", errMirrorConfig
	}
	raw, e := nodeRead(mirrorFollowerConfigPath, 8192)
	if e != nil {
		return "Setup required", errMirrorConfig
	}
	cfg, e := parseMirrorFollowerConfig(raw)
	clear(raw)
	if e != nil {
		return "Setup required", e
	}
	workspace, _, e := workspaceRecoveryPrivate()
	if e != nil {
		return "Waiting for owner", errMirrorKey
	}
	receiptKey, e := readPinnedBaselinePublic(cfg.ReceiptPublicPath, cfg.ReceiptFingerprint)
	if e != nil {
		return "Setup required", errMirrorConfig
	}
	state, credential, _ := c.pairPaths()
	dir, lock, e := nodeState(state)
	if e != nil {
		return "Unavailable", e
	}
	defer dir.Close()
	defer lock.Close()
	session, nodeID, closeSession, e := c.openNodeSession(ctx, state, credential)
	if e != nil {
		return "Unavailable", e
	}
	defer closeSession()
	policy := sqlitepages.PhysicalWirePolicy{GraphID: cfg.GraphID, Epoch: cfg.PolicyEpoch}
	source, e := nodeclient.NewPhysicalDeltaMirror(session, policy, receiptKey, cfg.SourceNode)
	if e != nil {
		return "Unavailable", errMirrorSource
	}
	envelopes, e := nodeclient.NewSessionKeyEnvelopeTransport(session)
	if e != nil {
		return "Unavailable", errMirrorSource
	}
	fingerprint := provisioningHash(workspace.PublicKey().Bytes())
	f := mirrorFollower{Path: cfg.Database, Scratch: cfg.Scratch, Source: source, Max: mirrorMaxImage, Budget: mirrorReplayBudget, Fence: coreReplacementFence,
		Chain: sqlitepages.DeltaScope{Workspace: cfg.Workspace, Sender: cfg.SourceNode, Receiver: cfg.SourceNode, Dataset: cfg.Dataset, KeyID: cfg.KeyID},
		Decode: func(m []byte) (sqlitepages.DeltaScope, sqlitepages.CipherIdentity, error) {
			return sqlitepages.DecodePhysicalWireManifest(m, policy)
		},
		Key: func(ctx context.Context, s sqlitepages.DeltaScope) ([]byte, error) {
			ks := snapshotstream.KeyEnvelopeScope{Purpose: chunkwire.KeyEnvelopeWorkspaceDelta, EnvelopeSHA256: snapshotstream.AdoptedCopy, KeyScope: snapshotstream.ChunkKeyScope{
				Workspace: s.Workspace, Dataset: s.Dataset, Sender: s.Sender, Receiver: chunkwire.KeyEnvelopeWorkspace, KeyID: s.KeyID, KeyEpoch: s.KeyEpoch, RecoveryFingerprint: fingerprint}}
			return openMirrorDeltaKey(ctx, func(ctx context.Context, ks snapshotstream.KeyEnvelopeScope) ([]byte, error) {
				return envelopes.ReadMirror(ctx, ks, nodeID)
			}, ks, workspace)
		},
		Authorize: func(context.Context, sqlitepages.DeltaScope, sqlitepages.CipherIdentity) error { return nil },
	}
	head, e := mirrorStartHead(ctx, state, cfg)
	if e != nil {
		return "Sync paused", e
	}
	applied := 0
	for ctx.Err() == nil {
		next, ok, e := f.Step(ctx, head)
		if e != nil {
			return "Sync paused", e
		}
		if !ok {
			break
		}
		head, applied = next, applied+1
		if e = recordMirrorHead(dir, head); e != nil {
			return "Sync paused", e
		}
	}
	if applied > 0 {
		return "Syncing changes", nil
	}
	return "Ready", nil
}

// openNodeSession resumes the enrolled device session for a background tick.
func (c *pairingController) openNodeSession(ctx context.Context, state, credential string) (*nodeclient.Session, string, func(), error) {
	keys, e := nodeKeys(credential, state)
	if e != nil {
		return nil, "", nil, e
	}
	meta, device, e := loadNode(state, keys)
	if e != nil {
		keys.clear()
		return nil, "", nil, e
	}
	client, e := nodeclient.New(meta.Origin, meta.Workspace, c.roots, device)
	if e != nil {
		keys.clear()
		return nil, "", nil, e
	}
	var enrolled protectedEnrollment
	if nodeReadJSON(filepath.Join(state, sessionFile), &enrolled) != nil {
		keys.clear()
		return nil, "", nil, errMirrorConfig
	}
	db, seq, e := nodeSequences(ctx, state, false)
	if e != nil {
		keys.clear()
		return nil, "", nil, e
	}
	session, e := client.ResumeSession(keys.session, enrolled.Envelope, nodeclient.SessionIdentity{NodeID: enrolled.NodeID, Platform: meta.Platform, Device: &device.PublicKey}, seq)
	done := func() { db.Close(); keys.clear() }
	if e != nil {
		done()
		return nil, "", nil, e
	}
	return session, enrolled.NodeID, done, nil
}

// mirrorRuntimeEnabled: the follower runs by default once `control_plane join`
// has written the root-owned follower config (that CLI step is the opt-in);
// physical_mirror_runtime=false turns it off, =true keeps the old explicit
// switch.
func (c *pairingController) mirrorRuntimeEnabled() bool {
	return configSwitch(c.cfg(cfgMirrorRuntime), rootOwnedRebaselinePath(mirrorFollowerConfigPath))
}
