//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hpke"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/yogasw/wick/internal/pqwrap"
	"github.com/yogasw/wick/pkg/sqlitelifecycle"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
	"golang.org/x/sys/unix"
	"io"
	"os"
	"path/filepath"
	"time"
)

const localRecoveryPrivate = "recovery-private.bin"
const localRecoveryPublic = "recovery-public.bin"
const localCustodyPrivate = "custody-private.der"
const localCustodyPublic = "custody-public.der"

var errLocalCustody = errors.New("local baseline custody unavailable; explicit same-node loss consent and protected exact local keys/proof required")

func localCustodyDirValid(path string) bool {
	if os.Geteuid() != 0 || !canonicalNodePath(path) {
		return false
	}
	var st unix.Stat_t
	var fs unix.Statfs_t
	return unix.Lstat(path, &st) == nil && st.Uid == 0 && st.Mode&unix.S_IFMT == unix.S_IFDIR && st.Mode&0777 == 0700 && unix.Statfs(path, &fs) == nil && fs.Type != unix.TMPFS_MAGIC && fs.Type != unix.RAMFS_MAGIC
}

// Root-only, explicitly new directory; no network, DB, enrollment changes or overwrite.
func prepareLocalBaselineCustody(o nodeOptions, workspace, node, dest string, out io.Writer) error {
	if os.Geteuid() != 0 || !syncReference.MatchString(workspace) || !syncReference.MatchString(node) || !nodeBaselinePath(dest) || !localCustodyDirValid(filepath.Dir(dest)) || !nodePathsDisjoint(dest, o.state) || !nodePathsDisjoint(dest, o.credential) {
		return errLocalCustody
	}
	if _, err := os.Lstat(dest); !os.IsNotExist(err) {
		return errLocalCustody
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dest), ".wick-local-custody-")
	if err != nil {
		return errLocalCustody
	}
	defer os.RemoveAll(tmp)
	dir, err := os.Open(tmp)
	if err != nil {
		return errLocalCustody
	}
	defer dir.Close()
	recovery, err := hpke.MLKEM768X25519().GenerateKey()
	if err != nil {
		return errLocalCustody
	}
	private, err := recovery.Bytes()
	if err != nil {
		return errLocalCustody
	}
	defer clear(private)
	signer, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return errLocalCustody
	}
	sd, err := x509.MarshalPKCS8PrivateKey(signer)
	if err != nil {
		return errLocalCustody
	}
	defer clear(sd)
	pub, err := x509.MarshalPKIXPublicKey(&signer.PublicKey)
	if err != nil {
		return errLocalCustody
	}
	fp, err := nodeclient.Fingerprint(&signer.PublicKey)
	if err != nil {
		return errLocalCustody
	}
	for _, item := range []struct {
		name string
		data []byte
	}{{localRecoveryPrivate, private}, {localRecoveryPublic, recovery.PublicKey().Bytes()}, {localCustodyPrivate, sd}, {localCustodyPublic, pub}} {
		if err := nodePublish(dir, item.name, item.data); err != nil {
			return errLocalCustody
		}
	}
	if err := dir.Sync(); err != nil {
		return errLocalCustody
	}
	if err := unix.Renameat2(unix.AT_FDCWD, tmp, unix.AT_FDCWD, dest, unix.RENAME_NOREPLACE); err != nil {
		return errLocalCustody
	}
	parent, err := os.Open(filepath.Dir(dest))
	if err != nil {
		return errLocalCustody
	}
	defer parent.Close()
	if err := parent.Sync(); err != nil {
		return errLocalCustody
	}
	return json.NewEncoder(out).Encode(map[string]any{"workspace": workspace, "node_id": node, "custody_mode": baselineLocalMode, "recovery_public_path": filepath.Join(dest, localRecoveryPublic), "recovery_fingerprint": provisioningHash(recovery.PublicKey().Bytes()), "custody_public_path": filepath.Join(dest, localCustodyPublic), "custody_signer_fingerprint": fp, "warning": "Same-node local custody only. Losing this VPS and these keys makes R2 ciphertext unrecoverable."})
}
func verifyLocalCorePins(a baselineRootAnchor) error {
	if !validAnchorCustodyMode(a) || a.CustodyMode != baselineLocalMode || !canonicalNodePath(a.CorePQPrivatePath) || !canonicalNodePath(a.CorePQBundlePath) {
		return errLocalCustody
	}
	raw, err := nodeRead(a.CorePQPrivatePath, 4096)
	if err != nil {
		return errLocalCustody
	}
	defer clear(raw)
	key, err := hpke.MLKEM768X25519().NewPrivateKey(raw)
	if err != nil || provisioningHash(key.PublicKey().Bytes()) != a.CorePQPublicFingerprint {
		return errLocalCustody
	}
	bundle, err := nodeRead(a.CorePQBundlePath, 4096)
	if err != nil {
		return errLocalCustody
	}
	defer clear(bundle)
	if provisioningHash(bundle) != a.CorePQBundleSHA256 {
		return errLocalCustody
	}
	return nil
}
func localCoreSyntheticProof(a baselineRootAnchor) (string, error) {
	if err := verifyLocalCorePins(a); err != nil {
		return "", err
	}
	// Existing key files ONLY. Never pqwrap.Load/Ensure (can provision).
	first, err := pqwrap.FromFiles(a.CorePQPrivatePath, a.CorePQBundlePath)
	if err != nil || !first.Enabled() {
		return "", errLocalCustody
	}
	challenge := make([]byte, 32)
	defer clear(challenge)
	if _, err := rand.Read(challenge); err != nil {
		return "", errLocalCustody
	}
	const domain = "wick/control-plane/local-custody-synthetic-core/v1"
	cipher := first.Seal(domain, challenge)
	defer clear(cipher)
	second, err := pqwrap.FromFiles(a.CorePQPrivatePath, a.CorePQBundlePath)
	if err != nil || !second.Enabled() {
		return "", errLocalCustody
	}
	plain, err := second.Open(domain, cipher, false)
	defer clear(plain)
	if err != nil || !bytes.Equal(challenge, plain) || !pqwrap.Wrapped(cipher) || verifyLocalCorePins(a) != nil {
		return "", errLocalCustody
	}
	raw, _ := json.Marshal([]string{domain, a.CorePQPublicFingerprint, a.CorePQBundleSHA256, provisioningHash(challenge), provisioningHash(cipher)})
	return provisioningHash(raw), nil
}
func localSnapshotSyntheticProof(ctx context.Context, o nodeOptions, a baselineRootAnchor, tr baselineProductionTrust, p nodeBaselinePolicy) (string, error) {
	if !localCustodyApproved(p, tr) || !localCustodyDirValid(a.LocalCustodyDir) || tr.RecoveryPrivatePath != filepath.Join(a.LocalCustodyDir, localRecoveryPrivate) {
		return "", errLocalCustody
	}
	e, err := readPreparedBaselineEnvelope(o.state, a.Workspace, a.NodeID)
	if err != nil {
		return "", errLocalCustody
	}
	defer clear(e.Ciphertext)
	if e.Intent.KeyID != p.Capture.Scope.KeyID || e.Intent.KeyEpoch != p.Capture.KeyEpoch || e.Intent.RecoveryFingerprint != p.RecoveryFingerprint || e.Intent.EnvelopeSHA256 != p.EnvelopeSHA256 {
		return "", errLocalCustody
	}
	raw, err := nodeRead(tr.RecoveryPrivatePath, 4096)
	if err != nil {
		return "", errLocalCustody
	}
	defer clear(raw)
	key, err := hpke.MLKEM768X25519().NewPrivateKey(raw)
	if err != nil || provisioningHash(key.PublicKey().Bytes()) != p.RecoveryFingerprint {
		return "", errLocalCustody
	}
	open := func() (*snapshotstream.Codec, error) {
		h, err := snapshotstream.OpenSnapshotRecoveryEnvelope(e.scope(), e.Ciphertext, key)
		if err != nil {
			return nil, err
		}
		return snapshotstream.New(h, 1024)
	}
	first, err := open()
	if err != nil {
		return "", errLocalCustody
	}
	challenge := make([]byte, 32)
	defer clear(challenge)
	if _, err := rand.Read(challenge); err != nil {
		return "", errLocalCustody
	}
	scope := p.Capture.Scope
	scope.PlainBytes = int64(len(challenge))
	scope.SnapshotID = "local-custody-proof-" + provisioningHash(challenge)[:16]
	var cipher bytes.Buffer
	if err := first.Seal(ctx, &cipher, bytes.NewReader(challenge), scope); err != nil {
		return "", errLocalCustody
	}
	second, err := open()
	if err != nil {
		return "", errLocalCustody
	}
	scratch, err := os.MkdirTemp(a.LocalCustodyDir, ".synthetic-proof-")
	if err != nil {
		return "", errLocalCustody
	}
	defer os.RemoveAll(scratch)
	file, err := second.DecodeToStaging(ctx, scratch, bytes.NewReader(cipher.Bytes()), scope)
	if err != nil {
		return "", errLocalCustody
	}
	plain, err := nodeRead(file, 1024)
	defer clear(plain)
	if err != nil || !bytes.Equal(plain, challenge) {
		return "", errLocalCustody
	}
	transcript, _ := json.Marshal([]string{"wick/control-plane/local-snapshot-proof/v1", p.RecoveryFingerprint, p.EnvelopeSHA256, provisioningHash(challenge), provisioningHash(cipher.Bytes())})
	return provisioningHash(transcript), nil
}

type localOwnerProposal struct {
	Trust          string `json:"trust"`
	Policy         string `json:"policy"`
	OwnerPublicDER []byte `json:"owner_public_der"`
}

// Called only after real existing enrolled state resumes and root anchor
// matches meta/node. Owner proposal is untrusted until both signatures verify.
func attestLocalBaselineCustody(ctx context.Context, o nodeOptions, meta nodePinned, nodeID, proposalPath, dest string, out io.Writer) error {
	a, err := readBaselineRootAnchor(o)
	if err != nil || a.CustodyMode != baselineLocalMode || !a.LocalLossAccepted || a.Workspace != meta.Workspace || a.NodeID != nodeID || a.MachineOrigin != meta.Origin || !localCustodyDirValid(a.LocalCustodyDir) || !canonicalNodePath(proposalPath) || !nodeBaselinePath(dest) || !nodePathsDisjoint(dest, o.state) || !nodePathsDisjoint(dest, o.credential) || !localCustodyDirValid(filepath.Dir(dest)) {
		return errLocalCustody
	}
	raw, err := nodeRead(proposalPath, productionBundleLimit)
	if err != nil {
		return errLocalCustody
	}
	defer clear(raw)
	var proposal localOwnerProposal
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&proposal) != nil || d.Decode(new(any)) != io.EOF {
		return errLocalCustody
	}
	bundle, err := makeLocalBaselineCustodyBundle(ctx, o, o, a, proposal)
	if err != nil {
		return err
	}
	defer clear(bundle)
	dir, err := os.Open(filepath.Dir(dest))
	if err != nil {
		return errLocalCustody
	}
	defer dir.Close()
	if err := nodePublish(dir, filepath.Base(dest), bundle); err != nil {
		return errLocalCustody
	}
	_, err = fmt.Fprintln(out, "Same-node local custody synthetic snapshot and existing Wick PQ roundtrips verified; signed package prepared. Total VPS/key loss remains unrecoverable.")
	return err
}

// Use the independently pinned parent anchor for both owner signature and
// custody verification. A staged operation may supply its verified private
// envelope directory, without altering the anchored active state.
func makeLocalBaselineCustodyBundle(ctx context.Context, parent, envelopeState nodeOptions, a baselineRootAnchor, proposal localOwnerProposal) ([]byte, error) {
	trustRaw, policyRaw := json.RawMessage(proposal.Trust), json.RawMessage(proposal.Policy)
	tr, p, _, trustPayload, policyPayload, err := verifyBaselineOwnerPair(parent, a, proposal.OwnerPublicDER, trustRaw, policyRaw)
	if err != nil || !localCustodyApproved(p, tr) || tr.RecoveryPrivatePath != filepath.Join(a.LocalCustodyDir, localRecoveryPrivate) {
		return nil, errLocalCustody
	}
	if p.AllowBackup && exactProductionSource(p) != nil {
		return nil, errLocalCustody
	}
	signerRaw, err := nodeRead(filepath.Join(a.LocalCustodyDir, localCustodyPrivate), 4096)
	if err != nil {
		return nil, errLocalCustody
	}
	defer clear(signerRaw)
	signerValue, err := x509.ParsePKCS8PrivateKey(signerRaw)
	signer, ok := signerValue.(*ecdsa.PrivateKey)
	if err != nil || !ok || signer.Curve != elliptic.P256() {
		return nil, errLocalCustody
	}
	fp, err := nodeclient.Fingerprint(&signer.PublicKey)
	if err != nil || fp != a.CustodySignerFingerprint || fp == a.OwnerFingerprint || fp == p.ReceiptFingerprint {
		return nil, errLocalCustody
	}
	signerDER, err := x509.MarshalPKIXPublicKey(&signer.PublicKey)
	if err != nil {
		return nil, errLocalCustody
	}
	snapshotProof, err := localSnapshotSyntheticProof(ctx, envelopeState, a, tr, p)
	if err != nil {
		return nil, err
	}
	coreProof, err := localCoreSyntheticProof(a)
	if err != nil {
		return nil, err
	}
	now := time.Now().Unix()
	if !p.validTime() || p.ExpiresAt <= now {
		return nil, errLocalCustody
	}
	c := baselineRecoveryCustody{Format: productionCustodyFormat, Workspace: a.Workspace, NodeID: a.NodeID, GraphID: a.GraphID, RecoveryFingerprint: p.RecoveryFingerprint, RecoveryPrivatePath: tr.RecoveryPrivatePath, Mode: baselineLocalMode, OfflineCustodyRef: "", SyntheticRecoveryProofSHA256: snapshotProof, CoreCustodyRef: "same-node-local-core", CoreRecoveryProofSHA256: coreProof, TrustSHA256: provisioningHash(trustPayload), PolicySHA256: provisioningHash(policyPayload), IssuedAt: now, ExpiresAt: p.ExpiresAt, LocalLossAccepted: true, LocalCustodyRef: provisioningHash([]byte(a.LocalCustodyDir)), CorePQPublicFingerprint: a.CorePQPublicFingerprint, CorePQBundleSHA256: a.CorePQBundleSHA256}
	cb, err := json.Marshal(c)
	if err != nil {
		return nil, errLocalCustody
	}
	sum := sha256.Sum256(append([]byte(productionCustodyDomain), cb...))
	sig, err := ecdsa.SignASN1(rand.Reader, signer, sum[:])
	if err != nil {
		return nil, errLocalCustody
	}
	signed, err := json.Marshal(signedBaselineRecoveryCustody{Custody: cb, Signature: sig})
	if err != nil {
		return nil, errLocalCustody
	}
	bundle, err := json.Marshal(baselineProvisioningBundle{Format: productionBundleFormat, OwnerPublicDER: proposal.OwnerPublicDER, CustodyPublicDER: signerDER, Trust: trustRaw, Policy: policyRaw, Custody: signed})
	if err != nil {
		return nil, errLocalCustody
	}
	if _, err := verifyBaselineProvisioning(parent, a, bundle); err != nil {
		return nil, err
	}
	return bundle, nil
}

// Provision only under a maintenance window with the Wick core and all
// unintegrated source clients stopped. The signed exact proposal and core
// key pins are checked; marker creation cannot overwrite an existing marker.
func provisionLocalBaselineSource(o nodeOptions, meta nodePinned, nodeID, proposalPath string, out io.Writer) error {
	a, err := readBaselineRootAnchor(o)
	if err != nil || a.CustodyMode != baselineLocalMode || a.Workspace != meta.Workspace || a.NodeID != nodeID || a.MachineOrigin != meta.Origin || !canonicalNodePath(proposalPath) {
		return errLocalCustody
	}
	raw, err := nodeRead(proposalPath, productionBundleLimit)
	if err != nil {
		return errLocalCustody
	}
	defer clear(raw)
	var proposal localOwnerProposal
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&proposal) != nil || d.Decode(new(any)) != io.EOF {
		return errLocalCustody
	}
	tr, p, _, _, _, err := verifyBaselineOwnerPair(o, a, proposal.OwnerPublicDER, json.RawMessage(proposal.Trust), json.RawMessage(proposal.Policy))
	if err != nil || !p.AllowBackup || !localCustodyApproved(p, tr) || exactProductionSource(p) != nil || verifyLocalCorePins(a) != nil {
		return errLocalCustody
	}
	if err := sqlitelifecycle.Provision(p.Capture.Source); err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, "Exact source lifecycle marker provisioned. Start the integrated Wick core using the canonical database path before backup.")
	return err
}
