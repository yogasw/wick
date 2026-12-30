//go:build linux && !android

package main

import (
	"context"
	"crypto/hpke"
	"crypto/rand"
	"crypto/subtle"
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

// readPhysicalKeyMetadata validates opaque ciphertext and exact scope only.
// It does not unwrap or authenticate key possession; normal use must call readPhysicalKey.
func readPhysicalKeyMetadata(state, workspace, node string) (nativePhysicalKey, error) {
	var k nativePhysicalKey
	raw, err := nodeRead(filepath.Join(state, physicalPreparedFile), 64<<10)
	if err != nil {
		return k, errPhysicalProvision
	}
	defer clear(raw)
	if !decodeCanonicalBaseline(raw, &k) || k.Format != physicalPreparedFormat || k.Envelope.Format != preparedBaselineEnvelopeFormat ||
		len(k.LocalWrapped) == 0 || len(k.LocalWrapped) > 16<<10 || !pqwrap.Wrapped(k.LocalWrapped) {
		return nativePhysicalKey{}, errPhysicalProvision
	}
	i := k.Envelope.Intent
	if !i.Valid() || i.Action != chunkwire.StoreKeyEnvelope || i.Purpose != "delta" || i.Dataset != "sqlite-db" || i.Workspace != workspace || i.ActorNode != node || i.Sender != node || i.Receiver != node ||
		len(k.Envelope.Ciphertext) < 1024 || len(k.Envelope.Ciphertext) > 16<<10 || provisioningHash(k.Envelope.Ciphertext) != i.EnvelopeSHA256 {
		return nativePhysicalKey{}, errPhysicalProvision
	}
	return k, nil
}
func readPhysicalKey(state, workspace, node string, protector pqwrap.Protector, recovery hpke.PrivateKey) (nativePhysicalKey, error) {
	k, err := readPhysicalKeyMetadata(state, workspace, node)
	if err != nil {
		return nativePhysicalKey{}, err
	}
	if authenticatePhysicalKey(k, protector, recovery) != nil {
		clear(k.Envelope.Ciphertext)
		clear(k.LocalWrapped)
		return nativePhysicalKey{}, errPhysicalProvision
	}
	return k, nil
}

// Local PQ wrapping is a versioned authenticated symmetric envelope around
// a 32-byte key, not the larger HPKE recipient envelope. Authenticate both
// independently and compare exact keys before exposing approval metadata.
func authenticatePhysicalKey(k nativePhysicalKey, protector pqwrap.Protector, recovery hpke.PrivateKey) error {
	scope := k.Envelope.scope()
	local, err := snapshotstream.OpenDeltaKeyLocally(scope.KeyScope, k.LocalWrapped, protector)
	if err != nil {
		return errPhysicalProvision
	}
	defer clear(local)
	remote, err := snapshotstream.OpenDeltaRecoveryEnvelope(scope, k.Envelope.Ciphertext, recovery)
	if err != nil {
		return errPhysicalProvision
	}
	defer clear(remote)
	if subtle.ConstantTimeCompare(local, remote) != 1 {
		return errPhysicalProvision
	}
	return nil
}

func readPinnedPhysicalKey(state, workspace, node string, a baselineRootAnchor) (nativePhysicalKey, error) {
	if a.State != state || a.Workspace != workspace || a.NodeID != node || !localCustodyDirValid(a.LocalCustodyDir) {
		return nativePhysicalKey{}, errPhysicalProvision
	}
	original, err := readPreparedBaselineEnvelope(state, workspace, node)
	if err != nil {
		return nativePhysicalKey{}, errPhysicalProvision
	}
	defer clear(original.Ciphertext)
	protector, err := physicalProtector(a)
	if err != nil {
		return nativePhysicalKey{}, err
	}
	recovery, err := readPinnedRecoveryKey(filepath.Join(a.LocalCustodyDir, localRecoveryPrivate), original.Intent.RecoveryFingerprint)
	if err != nil {
		return nativePhysicalKey{}, errPhysicalProvision
	}
	key, err := readPhysicalKey(state, workspace, node, protector, recovery)
	if err != nil || key.Envelope.Intent.KeyID == original.Intent.KeyID || key.Envelope.Intent.RecoveryFingerprint != original.Intent.RecoveryFingerprint {
		return nativePhysicalKey{}, errPhysicalProvision
	}
	return key, nil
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
	protector, err := physicalProtector(a)
	if err != nil {
		return err
	}
	recovery, err := readPinnedRecoveryKey(filepath.Join(a.LocalCustodyDir, localRecoveryPrivate), original.Intent.RecoveryFingerprint)
	if err != nil {
		return errPhysicalProvision
	}
	p, err := preparePhysicalKeyInState(o, dir, workspace, node, original, protector, recovery)
	if err != nil {
		return err
	}
	defer clear(p.LocalWrapped)
	defer clear(p.Envelope.Ciphertext)
	return json.NewEncoder(out).Encode(struct {
		Envelope           chunkwire.KeyEnvelopeIntent `json:"envelope"`
		LocalWrappedSHA256 string                      `json:"local_wrapped_sha256"`
	}{p.Envelope.Intent, provisioningHash(p.LocalWrapped)})
}

// Reusable protected local preparation: existing native anchor path verifies
// the parent state/core recipient; a reviewed rebaseline may pass its exact
// deterministic protected child and independently verified same protector.
// No raw key leaves this helper; existing ciphertext is never overwritten.
func preparePhysicalKeyInState(o nodeOptions, dir *os.File, workspace, node string, original nativePreparedEnvelope, protector pqwrap.Protector, recovery hpke.PrivateKey) (nativePhysicalKey, error) {
	bad := func() (nativePhysicalKey, error) { return nativePhysicalKey{}, errPhysicalProvision }
	if dir == nil || dir.Name() != o.state || !canonicalNodePath(o.state) || o.envelopeEpoch < 1 ||
		uint64(o.envelopeEpoch) > uint64(^uint32(0)) || !syncReference.MatchString(o.envelopeKeyID) ||
		!original.validMode(workspace, node, false) || original.Intent.KeyID == o.envelopeKeyID || !protector.Enabled() ||
		provisioningHash(recovery.PublicKey().Bytes()) != original.Intent.RecoveryFingerprint {
		return bad()
	}
	stat, e := dir.Stat()
	pathStat, e2 := os.Stat(o.state)
	if e != nil || e2 != nil || !os.SameFile(stat, pathStat) || stat.Mode().Perm() != 0700 {
		return bad()
	}
	if _, err := os.Lstat(filepath.Join(o.state, physicalPreparedFile)); err == nil {
		p, e := readPhysicalKey(o.state, workspace, node, protector, recovery)
		if e != nil || p.Envelope.Intent.KeyID != o.envelopeKeyID || p.Envelope.Intent.KeyEpoch != uint32(o.envelopeEpoch) || p.Envelope.Intent.RecoveryFingerprint != original.Intent.RecoveryFingerprint {
			return bad()
		}
		return p, nil
	} else if !os.IsNotExist(err) {
		return bad()
	}
	scope := snapshotstream.ChunkKeyScope{Workspace: workspace, Dataset: "sqlite-db", Sender: node, Receiver: node, KeyID: o.envelopeKeyID, KeyEpoch: uint32(o.envelopeEpoch), RecoveryFingerprint: original.Intent.RecoveryFingerprint}
	key := make([]byte, 32)
	defer clear(key)
	if _, err := rand.Read(key); err != nil {
		return bad()
	}
	envelope, wire, err := snapshotstream.PrepareDeltaRecoveryEnvelope(scope, key, recovery.PublicKey().Bytes())
	if err != nil {
		return bad()
	}
	wrapped, err := snapshotstream.WrapDeltaKeyLocally(scope, key, protector)
	if err != nil {
		clear(wire)
		return bad()
	}
	p := nativePhysicalKey{Format: physicalPreparedFormat, Envelope: nativePreparedEnvelope{Format: preparedBaselineEnvelopeFormat, Intent: chunkwire.KeyEnvelopeIntent{Action: chunkwire.StoreKeyEnvelope, Workspace: workspace, ActorNode: node, Purpose: "delta", Dataset: scope.Dataset, Sender: node, Receiver: node, KeyID: scope.KeyID, KeyEpoch: scope.KeyEpoch, RecoveryFingerprint: scope.RecoveryFingerprint, EnvelopeSHA256: envelope.EnvelopeSHA256}, Ciphertext: wire}, LocalWrapped: wrapped}
	if authenticatePhysicalKey(p, protector, recovery) != nil {
		clear(wire)
		clear(wrapped)
		return bad()
	}
	raw, err := json.Marshal(p)
	if err != nil {
		clear(wire)
		clear(wrapped)
		return bad()
	}
	defer clear(raw)
	if err = nodePublish(dir, physicalPreparedFile, raw); err != nil {
		clear(wire)
		clear(wrapped)
		return bad()
	}
	return p, nil
}
func publishPhysicalKey(ctx context.Context, o nodeOptions, workspace, node string, session *nodeclient.Session, out io.Writer) error {
	a, err := readBaselineRootAnchor(o)
	if err != nil {
		return errPhysicalProvision
	}
	p, err := readPinnedPhysicalKey(o.state, workspace, node, a)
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
