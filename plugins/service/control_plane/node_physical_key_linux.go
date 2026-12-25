//go:build linux && !android

package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/yogasw/wick/internal/pqwrap"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/chunkwire"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
)

const physicalPreparedFile = "physical-delta-key-prepared.json"
const physicalPreparedFormat = "wick-control-plane-physical-key-v1"

var errPhysicalProvision = errors.New("physical delta Setup required: signed exact root, source, wrapped key or private transport not verified")

type nativePhysicalKey struct {
	Format       string                 `json:"format"`
	Envelope     nativePreparedEnvelope `json:"envelope"`
	LocalWrapped []byte                 `json:"local_wrapped"`
}

func readPhysicalKey(state, workspace, node string) (nativePhysicalKey, error) {
	var k nativePhysicalKey
	raw, err := nodeRead(filepath.Join(state, physicalPreparedFile), 64<<10)
	if err != nil {
		return k, errPhysicalProvision
	}
	defer clear(raw)
	if !decodeCanonicalBaseline(raw, &k) || k.Format != physicalPreparedFormat || k.Envelope.Format != preparedBaselineEnvelopeFormat ||
		len(k.LocalWrapped) < 1024 || len(k.LocalWrapped) > 16<<10 || !pqwrap.Wrapped(k.LocalWrapped) {
		return nativePhysicalKey{}, errPhysicalProvision
	}
	i := k.Envelope.Intent
	if !i.Valid() || i.Action != chunkwire.StoreKeyEnvelope || i.Purpose != "delta" || i.Dataset != "sqlite-db" || i.Workspace != workspace || i.ActorNode != node || i.Sender != node || i.Receiver != node ||
		len(k.Envelope.Ciphertext) < 1024 || len(k.Envelope.Ciphertext) > 16<<10 || provisioningHash(k.Envelope.Ciphertext) != i.EnvelopeSHA256 {
		return nativePhysicalKey{}, errPhysicalProvision
	}
	return k, nil
}
func physicalProtector(a baselineRootAnchor) (pqwrap.Protector, error) {
	if a.CustodyMode != baselineLocalMode || verifyLocalCorePins(a) != nil {
		return pqwrap.Protector{}, errPhysicalProvision
	}
	p, err := pqwrap.FromFiles(a.CorePQPrivatePath, a.CorePQBundlePath)
	if err != nil || !p.Enabled() {
		return pqwrap.Protector{}, errPhysicalProvision
	}
	return p, nil
}

// preparePhysicalKey retains a dedicated random key only in purpose-bound
// opaque HPKE and existing local PQ wrappers. No raw key is persisted.
func preparePhysicalKey(o nodeOptions, dir *os.File, workspace, node string, out io.Writer) error {
	a, err := readBaselineRootAnchor(o)
	if err != nil || a.Workspace != workspace || a.NodeID != node || a.CustodyMode != baselineLocalMode || !localCustodyDirValid(a.LocalCustodyDir) || o.envelopeEpoch < 1 || uint64(o.envelopeEpoch) > uint64(^uint32(0)) || !syncReference.MatchString(o.envelopeKeyID) {
		return errPhysicalProvision
	}
	original, err := readPreparedBaselineEnvelope(o.state, workspace, node)
	if err != nil || original.Intent.KeyID == o.envelopeKeyID {
		return errPhysicalProvision
	}
	defer clear(original.Ciphertext)
	if _, err = os.Lstat(filepath.Join(o.state, physicalPreparedFile)); err == nil {
		p, e := readPhysicalKey(o.state, workspace, node)
		if e != nil || p.Envelope.Intent.KeyID != o.envelopeKeyID || p.Envelope.Intent.KeyEpoch != uint32(o.envelopeEpoch) || p.Envelope.Intent.RecoveryFingerprint != original.Intent.RecoveryFingerprint {
			return errPhysicalProvision
		}
		return json.NewEncoder(out).Encode(struct {
			Envelope           chunkwire.KeyEnvelopeIntent `json:"envelope"`
			LocalWrappedSHA256 string                      `json:"local_wrapped_sha256"`
		}{p.Envelope.Intent, provisioningHash(p.LocalWrapped)})
	} else if !os.IsNotExist(err) {
		return errPhysicalProvision
	}
	protector, err := physicalProtector(a)
	if err != nil {
		return err
	}
	recovery, err := readPinnedRecoveryKey(filepath.Join(a.LocalCustodyDir, localRecoveryPrivate), original.Intent.RecoveryFingerprint)
	if err != nil {
		return errPhysicalProvision
	}
	scope := snapshotstream.ChunkKeyScope{Workspace: workspace, Dataset: "sqlite-db", Sender: node, Receiver: node, KeyID: o.envelopeKeyID, KeyEpoch: uint32(o.envelopeEpoch), RecoveryFingerprint: original.Intent.RecoveryFingerprint}
	key := make([]byte, 32)
	defer clear(key)
	if _, err = rand.Read(key); err != nil {
		return errPhysicalProvision
	}
	envelope, wire, err := snapshotstream.PrepareDeltaRecoveryEnvelope(scope, key, recovery.PublicKey().Bytes())
	if err != nil {
		return errPhysicalProvision
	}
	wrapped, err := snapshotstream.WrapDeltaKeyLocally(scope, key, protector)
	if err != nil {
		return errPhysicalProvision
	}
	p := nativePhysicalKey{Format: physicalPreparedFormat, Envelope: nativePreparedEnvelope{Format: preparedBaselineEnvelopeFormat, Intent: chunkwire.KeyEnvelopeIntent{Action: chunkwire.StoreKeyEnvelope, Workspace: workspace, ActorNode: node, Purpose: "delta", Dataset: scope.Dataset, Sender: node, Receiver: node, KeyID: scope.KeyID, KeyEpoch: scope.KeyEpoch, RecoveryFingerprint: scope.RecoveryFingerprint, EnvelopeSHA256: envelope.EnvelopeSHA256}, Ciphertext: wire}, LocalWrapped: wrapped}
	raw, err := json.Marshal(p)
	if err != nil {
		return errPhysicalProvision
	}
	defer clear(raw)
	if err = nodePublish(dir, physicalPreparedFile, raw); err != nil {
		return errPhysicalProvision
	}
	return json.NewEncoder(out).Encode(struct {
		Envelope           chunkwire.KeyEnvelopeIntent `json:"envelope"`
		LocalWrappedSHA256 string                      `json:"local_wrapped_sha256"`
	}{p.Envelope.Intent, provisioningHash(p.LocalWrapped)})
}
func publishPhysicalKey(ctx context.Context, o nodeOptions, workspace, node string, session *nodeclient.Session, out io.Writer) error {
	p, err := readPhysicalKey(o.state, workspace, node)
	if err != nil || p.Envelope.Intent.EnvelopeSHA256 != o.approvedEnvelopeSHA {
		return errPhysicalProvision
	}
	transport, err := nodeclient.NewSessionKeyEnvelopeTransport(session)
	if err != nil {
		return errPhysicalProvision
	}
	if _, err = transport.Publish(ctx, p.Envelope.scope(), p.Envelope.Ciphertext); err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(struct {
		Envelope           chunkwire.KeyEnvelopeIntent `json:"envelope"`
		LocalWrappedSHA256 string                      `json:"local_wrapped_sha256"`
	}{p.Envelope.Intent, provisioningHash(p.LocalWrapped)})
}
