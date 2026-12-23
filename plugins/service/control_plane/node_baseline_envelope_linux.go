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
const preparedBaselineEnvelopeFormat = "wick-control-plane-native-baseline-envelope-v1"

var errPreparedEnvelope = errors.New("baseline envelope unavailable: independently verified recovery public key, exact retained ciphertext and owner-approved scope required")

type nativePreparedEnvelope struct {
	Format     string                      `json:"format"`
	Intent     chunkwire.KeyEnvelopeIntent `json:"intent"`
	Ciphertext []byte                      `json:"ciphertext"`
}

func (e nativePreparedEnvelope) valid(workspace, node string) bool {
	i := e.Intent
	h := sha256.Sum256(e.Ciphertext)
	return e.Format == preparedBaselineEnvelopeFormat && i.Valid() && i.Action == chunkwire.StoreKeyEnvelope &&
		i.Workspace == workspace && i.ActorNode == node && i.Sender == node && i.Receiver == node && i.Dataset == "all" &&
		i.Purpose == chunkwire.KeyEnvelopeSnapshot && len(e.Ciphertext) >= 1 && len(e.Ciphertext) <= 16<<10 &&
		hex.EncodeToString(h[:]) == i.EnvelopeSHA256
}
func (e nativePreparedEnvelope) scope() snapshotstream.KeyEnvelopeScope {
	i := e.Intent
	return snapshotstream.KeyEnvelopeScope{Purpose: i.Purpose, EnvelopeSHA256: i.EnvelopeSHA256, KeyScope: snapshotstream.ChunkKeyScope{
		Workspace: i.Workspace, Dataset: i.Dataset, Sender: i.Sender, Receiver: i.Receiver, KeyID: i.KeyID, KeyEpoch: i.KeyEpoch, RecoveryFingerprint: i.RecoveryFingerprint}}
}
func readPreparedBaselineEnvelope(state, workspace, node string) (nativePreparedEnvelope, error) {
	var e nativePreparedEnvelope
	raw, err := nodeRead(filepath.Join(state, preparedBaselineEnvelopeFile), 32<<10)
	if err != nil {
		return e, errPreparedEnvelope
	}
	defer clear(raw)
	if !decodeCanonicalBaseline(raw, &e) || !e.valid(workspace, node) {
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
	file := filepath.Join(o.state, preparedBaselineEnvelopeFile)
	if _, err = os.Lstat(file); err == nil {
		e, err := readPreparedBaselineEnvelope(o.state, workspace, node)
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
	h, err := snapshotstream.NewKeyset()
	if err != nil {
		return errPreparedEnvelope
	}
	scope, wrapped, err := snapshotstream.PrepareSnapshotRecoveryEnvelope(k, pub, h)
	if err != nil {
		return errPreparedEnvelope
	}
	defer clear(wrapped)
	e := nativePreparedEnvelope{Format: preparedBaselineEnvelopeFormat, Intent: chunkwire.KeyEnvelopeIntent{Action: chunkwire.StoreKeyEnvelope, Workspace: workspace, ActorNode: node, Purpose: chunkwire.KeyEnvelopeSnapshot, Dataset: "all", Sender: node, Receiver: node, KeyID: k.KeyID, KeyEpoch: k.KeyEpoch, RecoveryFingerprint: k.RecoveryFingerprint, EnvelopeSHA256: scope.EnvelopeSHA256}, Ciphertext: wrapped}
	if !e.valid(workspace, node) {
		return errPreparedEnvelope
	}
	raw, err := json.Marshal(e)
	if err != nil {
		return errPreparedEnvelope
	}
	defer clear(raw)
	if err = nodePublish(dir, preparedBaselineEnvelopeFile, raw); err != nil {
		return errPreparedEnvelope
	}
	return json.NewEncoder(out).Encode(e.Intent)
}
func publishNativeBaselineEnvelope(ctx context.Context, o nodeOptions, workspace, node string, session *nodeclient.Session, out io.Writer) error {
	e, err := readPreparedBaselineEnvelope(o.state, workspace, node)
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
	_, err = fmt.Fprintln(out, "Exact encrypted recovery envelope acknowledged. Backup policy and recovery custody still required.")
	return err
}
