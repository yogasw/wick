//go:build linux && !android

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/chunkwire"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
)

const preparedBaselineEnvelopeFile = "baseline-envelope-prepared.json"
const preparedWorkspaceEnvelopeFile = "baseline-workspace-envelope-prepared.json"
const preparedBaselineEnvelopeFormat = "wick-control-plane-native-baseline-envelope-v1"

var errPreparedEnvelope = errors.New("baseline envelope unavailable: independently verified recovery public key, exact retained ciphertext and owner-approved scope required")

type nativePreparedEnvelope struct {
	Format     string                      `json:"format"`
	Intent     chunkwire.KeyEnvelopeIntent `json:"intent"`
	Ciphertext []byte                      `json:"ciphertext"`
}

func (e nativePreparedEnvelope) validMode(workspace, node string, workspaceRecovery bool) bool {
	i := e.Intent
	receiver, purpose := node, chunkwire.KeyEnvelopeSnapshot
	if workspaceRecovery {
		receiver, purpose = chunkwire.KeyEnvelopeWorkspace, chunkwire.KeyEnvelopeWorkspace
	}
	h := sha256.Sum256(e.Ciphertext)
	return e.Format == preparedBaselineEnvelopeFormat && i.Valid() && i.Action == chunkwire.StoreKeyEnvelope &&
		i.Workspace == workspace && i.ActorNode == node && i.Sender == node && i.Receiver == receiver && i.Dataset == "all" &&
		i.Purpose == purpose && len(e.Ciphertext) >= 1 && len(e.Ciphertext) <= 16<<10 &&
		hex.EncodeToString(h[:]) == i.EnvelopeSHA256
}
func (e nativePreparedEnvelope) scope() snapshotstream.KeyEnvelopeScope {
	i := e.Intent
	return snapshotstream.KeyEnvelopeScope{Purpose: i.Purpose, EnvelopeSHA256: i.EnvelopeSHA256, KeyScope: snapshotstream.ChunkKeyScope{
		Workspace: i.Workspace, Dataset: i.Dataset, Sender: i.Sender, Receiver: i.Receiver, KeyID: i.KeyID, KeyEpoch: i.KeyEpoch, RecoveryFingerprint: i.RecoveryFingerprint}}
}
func preparedEnvelopeFile(workspaceRecovery bool) string {
	if workspaceRecovery {
		return preparedWorkspaceEnvelopeFile
	}
	return preparedBaselineEnvelopeFile
}
func readPreparedBaselineEnvelope(state, workspace, node string) (nativePreparedEnvelope, error) {
	return readPreparedEnvelopeMode(state, workspace, node, false)
}
func readPreparedEnvelopeMode(state, workspace, node string, workspaceRecovery bool) (nativePreparedEnvelope, error) {
	var e nativePreparedEnvelope
	raw, err := nodeRead(filepath.Join(state, preparedEnvelopeFile(workspaceRecovery)), 32<<10)
	if err != nil {
		return e, errPreparedEnvelope
	}
	defer clear(raw)
	if !decodeCanonicalBaseline(raw, &e) || !e.validMode(workspace, node, workspaceRecovery) {
		clear(e.Ciphertext)
		return nativePreparedEnvelope{}, errPreparedEnvelope
	}
	return e, nil
}

// Only write a new opaque envelope. An identical retry returns metadata for the
// already durable ciphertext, without generating a replacement key or nonce.
func prepareNativeBaselineEnvelope(o nodeOptions, dir *os.File, workspace, node string, out io.Writer) error {
	if !canonicalNodePath(o.recoveryPublic) || !nodePathsDisjoint(o.recoveryPublic, o.state) || !nodePathsDisjoint(o.recoveryPublic, o.credential) ||
		o.envelopeEpoch == 0 || uint64(o.envelopeEpoch) > uint64(^uint32(0)) || !recoveryFingerprint.MatchString(o.recoveryFingerprint) || !syncReference.MatchString(o.envelopeKeyID) {
		return errPreparedEnvelope
	}
	pub, err := nodeRead(o.recoveryPublic, 4096)
	if err != nil {
		return errPreparedEnvelope
	}
	defer clear(pub)
	fp := sha256.Sum256(pub)
	if hex.EncodeToString(fp[:]) != o.recoveryFingerprint {
		return errPreparedEnvelope
	}
	file := filepath.Join(o.state, preparedEnvelopeFile(o.workspaceRecovery))
	if _, err = os.Lstat(file); err == nil {
		e, err := readPreparedEnvelopeMode(o.state, workspace, node, o.workspaceRecovery)
		if err != nil {
			return err
		}
		defer clear(e.Ciphertext)
		if e.Intent.KeyID != o.envelopeKeyID || e.Intent.KeyEpoch != uint32(o.envelopeEpoch) || e.Intent.RecoveryFingerprint != o.recoveryFingerprint {
			return errPreparedEnvelope
		}
		return json.NewEncoder(out).Encode(e.Intent)
	} else if !os.IsNotExist(err) {
		return errPreparedEnvelope
	}
	k := snapshotstream.ChunkKeyScope{Workspace: workspace, Dataset: "all", Sender: node, Receiver: node, KeyID: o.envelopeKeyID, KeyEpoch: uint32(o.envelopeEpoch), RecoveryFingerprint: o.recoveryFingerprint}
	var scope snapshotstream.KeyEnvelopeScope
	var wrapped []byte
	purpose := chunkwire.KeyEnvelopeSnapshot
	if o.workspaceRecovery {
		// Rewrap the existing, exact retained source keyset; do not create or
		// export a replacement key, decrypt the DB, or overwrite its envelope.
		original, e := readPreparedBaselineEnvelope(o.state, workspace, node)
		if e != nil {
			return errPreparedEnvelope
		}
		defer clear(original.Ciphertext)
		if original.Intent.KeyID != k.KeyID || original.Intent.KeyEpoch != k.KeyEpoch ||
			original.Intent.RecoveryFingerprint == k.RecoveryFingerprint ||
			!canonicalNodePath(o.sourceRecoveryPrivate) || !nodePathsDisjoint(o.sourceRecoveryPrivate, o.state) || !nodePathsDisjoint(o.sourceRecoveryPrivate, o.credential) ||
			!nodePathsDisjoint(o.sourceRecoveryPrivate, o.recoveryPublic) {
			return errPreparedEnvelope
		}
		private, e := readPinnedRecoveryKey(o.sourceRecoveryPrivate, original.Intent.RecoveryFingerprint)
		if e != nil {
			return errPreparedEnvelope
		}
		h, e := snapshotstream.OpenSnapshotRecoveryEnvelope(original.scope(), original.Ciphertext, private)
		if e != nil {
			return errPreparedEnvelope
		}
		k.Receiver = chunkwire.KeyEnvelopeWorkspace
		purpose = chunkwire.KeyEnvelopeWorkspace
		scope, wrapped, err = snapshotstream.PrepareWorkspaceRecoveryEnvelope(k, pub, h)
	} else {
		if o.sourceRecoveryPrivate != "" {
			return errPreparedEnvelope
		}
		h, e := snapshotstream.NewKeyset()
		if e != nil {
			return errPreparedEnvelope
		}
		scope, wrapped, err = snapshotstream.PrepareSnapshotRecoveryEnvelope(k, pub, h)
	}
	if err != nil {
		return errPreparedEnvelope
	}
	defer clear(wrapped)
	e := nativePreparedEnvelope{Format: preparedBaselineEnvelopeFormat, Intent: chunkwire.KeyEnvelopeIntent{Action: chunkwire.StoreKeyEnvelope, Workspace: workspace, ActorNode: node, Purpose: purpose, Dataset: "all", Sender: node, Receiver: k.Receiver, KeyID: k.KeyID, KeyEpoch: k.KeyEpoch, RecoveryFingerprint: k.RecoveryFingerprint, EnvelopeSHA256: scope.EnvelopeSHA256}, Ciphertext: wrapped}
	if !e.validMode(workspace, node, o.workspaceRecovery) {
		return errPreparedEnvelope
	}
	raw, err := json.Marshal(e)
	if err != nil {
		return errPreparedEnvelope
	}
	defer clear(raw)
	if err = nodePublish(dir, preparedEnvelopeFile(o.workspaceRecovery), raw); err != nil {
		return errPreparedEnvelope
	}
	return json.NewEncoder(out).Encode(e.Intent)
}
func publishNativeBaselineEnvelope(ctx context.Context, o nodeOptions, workspace, node string, session *nodeclient.Session, out io.Writer) error {
	e, err := readPreparedEnvelopeMode(o.state, workspace, node, o.workspaceRecovery)
	if err != nil {
		return err
	}
	defer clear(e.Ciphertext)
	if e.Intent.EnvelopeSHA256 != o.approvedEnvelopeSHA {
		return errPreparedEnvelope
	}
	transport, err := nodeclient.NewSessionKeyEnvelopeTransport(session)
	if err != nil {
		return errPreparedEnvelope
	}
	// The private authority independently enforces the exact owner-approved digest,
	// live device identity and epoch. An argument never grants permission.
	if _, err = transport.Publish(ctx, e.scope(), e.Ciphertext); err != nil {
		return err
	}
	if o.workspaceRecovery {
		_, err = fmt.Fprintln(out, "Workspace recovery ciphertext acknowledged in private storage. Recipient release and remote unlock are not enabled by deposit.")
	} else {
		_, err = fmt.Fprintln(out, "Exact encrypted recovery envelope acknowledged. Backup policy and recovery custody still required.")
	}
	return err
}
