//go:build linux && !android

package main

import (
	"context"
	"crypto/hpke"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/chunkwire"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
)

// The source delta key wrapped to the shared workspace key. Ciphertext only:
// it opens with the workspace key, which stays in KMS and mirror memory.
const workspaceDeltaEnvelopeFile = "physical-delta-workspace-envelope.json"

var errWorkspaceDelta = errors.New("workspace_delta_envelope_unavailable")

// publishedWorkspaceDelta avoids one registry call per sync cycle once the
// current key epoch is acknowledged.
var publishedWorkspaceDelta string

func workspaceDeltaScope(d chunkwire.KeyEnvelopeIntent, workspaceFingerprint string) snapshotstream.ChunkKeyScope {
	return snapshotstream.ChunkKeyScope{Workspace: d.Workspace, Dataset: d.Dataset, Sender: d.Sender, Receiver: chunkwire.KeyEnvelopeWorkspace, KeyID: d.KeyID, KeyEpoch: d.KeyEpoch, RecoveryFingerprint: workspaceFingerprint}
}

type publishKeyEnvelope func(context.Context, snapshotstream.KeyEnvelopeScope, []byte) (bool, error)

// publishWorkspaceDeltaKey wraps the current delta key to the pinned workspace
// key (root-owned rebaseline anchor) so approved read-only mirrors can follow
// the chain. The ciphertext is kept before upload so a retry sends the same
// bytes; the registry adopts the first copy per key epoch.
func publishWorkspaceDeltaKey(ctx context.Context, dir *os.File, delta chunkwire.KeyEnvelopeIntent, a rebaselineSourceAnchor, unwrap func(context.Context) ([]byte, error), publish publishKeyEnvelope) error {
	k := workspaceDeltaScope(delta, a.WorkspaceRecoveryFingerprint)
	env, err := preparedWorkspaceDelta(dir, k)
	if err != nil {
		if env, err = prepareWorkspaceDelta(ctx, dir, k, a, unwrap); err != nil {
			return err
		}
	}
	defer clear(env.Ciphertext)
	if publishedWorkspaceDelta == env.Intent.EnvelopeSHA256 {
		return nil
	}
	if _, err = publish(ctx, env.scope(), env.Ciphertext); err != nil {
		return err
	}
	publishedWorkspaceDelta = env.Intent.EnvelopeSHA256
	return nil
}

func prepareWorkspaceDelta(ctx context.Context, dir *os.File, k snapshotstream.ChunkKeyScope, a rebaselineSourceAnchor, unwrap func(context.Context) ([]byte, error)) (nativePreparedEnvelope, error) {
	pub, err := nodeRead(a.WorkspaceRecoveryPublicPath, 4096)
	defer clear(pub)
	if err != nil || provisioningHash(pub) != a.WorkspaceRecoveryFingerprint {
		return nativePreparedEnvelope{}, errWorkspaceDelta
	}
	key, err := unwrap(ctx)
	if err != nil {
		return nativePreparedEnvelope{}, errWorkspaceDelta
	}
	s, wrapped, err := snapshotstream.PrepareWorkspaceDeltaEnvelope(k, key, pub)
	clear(key)
	if err != nil {
		return nativePreparedEnvelope{}, errWorkspaceDelta
	}
	env := nativePreparedEnvelope{Format: preparedBaselineEnvelopeFormat, Ciphertext: wrapped, Intent: chunkwire.KeyEnvelopeIntent{
		Action: chunkwire.StoreKeyEnvelope, Workspace: k.Workspace, ActorNode: k.Sender, Purpose: s.Purpose, Dataset: k.Dataset, Sender: k.Sender,
		Receiver: k.Receiver, KeyID: k.KeyID, KeyEpoch: k.KeyEpoch, RecoveryFingerprint: k.RecoveryFingerprint, EnvelopeSHA256: s.EnvelopeSHA256}}
	raw, err := json.Marshal(env)
	if err != nil {
		clear(wrapped)
		return nativePreparedEnvelope{}, errWorkspaceDelta
	}
	// A stored copy for an older key epoch is replaced (ciphertext only).
	_ = os.Remove(filepath.Join(dir.Name(), workspaceDeltaEnvelopeFile))
	if err = nodePublish(dir, workspaceDeltaEnvelopeFile, raw); err != nil {
		clear(wrapped)
		return nativePreparedEnvelope{}, errWorkspaceDelta
	}
	return env, nil
}

func preparedWorkspaceDelta(dir *os.File, k snapshotstream.ChunkKeyScope) (nativePreparedEnvelope, error) {
	var env nativePreparedEnvelope
	raw, err := nodeRead(filepath.Join(dir.Name(), workspaceDeltaEnvelopeFile), 64<<10)
	if err != nil {
		return env, err
	}
	defer clear(raw)
	if json.Unmarshal(raw, &env) != nil || env.Format != preparedBaselineEnvelopeFormat || !env.Intent.Valid() ||
		env.Intent.Purpose != chunkwire.KeyEnvelopeWorkspaceDelta || env.scope().KeyScope != k || provisioningHash(env.Ciphertext) != env.Intent.EnvelopeSHA256 {
		clear(env.Ciphertext)
		return nativePreparedEnvelope{}, errWorkspaceDelta
	}
	return env, nil
}

// openMirrorDeltaKey reads the workspace copy of the source delta key as an
// approved mirror and opens it with the in-memory workspace key.
func openMirrorDeltaKey(ctx context.Context, read func(context.Context, snapshotstream.KeyEnvelopeScope) ([]byte, error), s snapshotstream.KeyEnvelopeScope, workspace hpke.PrivateKey) ([]byte, error) {
	raw, err := read(ctx, s)
	if err != nil {
		return nil, err
	}
	defer clear(raw)
	return snapshotstream.OpenWorkspaceDeltaEnvelope(s, raw, workspace)
}
