//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"golang.org/x/sys/unix"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

// Production default; a var only so tests can point it at a temp dir.
var productionAnchorPath = "/etc/wick/control-plane/baseline-anchor.json"

const productionBundleFile = "baseline-provisioning.json"
const productionBundleFormat = "wick-control-plane-baseline-provisioning-v1"
const productionAnchorFormat = "wick-control-plane-baseline-anchor-v1"
const productionCustodyFormat = "wick-control-plane-baseline-recovery-custody-v1"
const productionCustodyDomain = "wick/control-plane/baseline-recovery-custody/v1\x00"
const productionBundleLimit = 256 << 10

var errProductionProvisioning = errors.New("native baseline Setup required: independently provisioned owner/graph/custody anchor and signed exact bundle missing or invalid")

type baselineRootAnchor struct {
	Format                   string `json:"format"`
	Workspace                string `json:"workspace"`
	NodeID                   string `json:"node_id"`
	MachineOrigin            string `json:"machine_origin"`
	State                    string `json:"state"`
	Credential               string `json:"credential"`
	OwnerFingerprint         string `json:"owner_fingerprint"`
	GraphID                  string `json:"graph_id"`
	CustodySignerFingerprint string `json:"custody_signer_fingerprint"`
	CustodyMode              string `json:"custody_mode,omitempty"`
	LocalLossAccepted        bool   `json:"local_loss_accepted,omitempty"`
	LocalCustodyDir          string `json:"local_custody_dir,omitempty"`
	CorePQPrivatePath        string `json:"core_pq_private_path,omitempty"`
	CorePQBundlePath         string `json:"core_pq_bundle_path,omitempty"`
	CorePQPublicFingerprint  string `json:"core_pq_public_fingerprint,omitempty"`
	CorePQBundleSHA256       string `json:"core_pq_bundle_sha256,omitempty"`
}
type baselineProvisioningBundle struct {
	Format           string          `json:"format"`
	OwnerPublicDER   []byte          `json:"owner_public_der"`
	CustodyPublicDER []byte          `json:"custody_public_der"`
	Trust            json.RawMessage `json:"trust"`
	Policy           json.RawMessage `json:"policy"`
	Custody          json.RawMessage `json:"custody"`
}
type baselineRecoveryCustody struct {
	Format                       string `json:"format"`
	Workspace                    string `json:"workspace"`
	NodeID                       string `json:"node_id"`
	GraphID                      string `json:"graph_id"`
	RecoveryFingerprint          string `json:"recovery_fingerprint"`
	RecoveryPrivatePath          string `json:"recovery_private_path"`
	Mode                         string `json:"mode"`
	OfflineCustodyRef            string `json:"offline_custody_ref"`
	SyntheticRecoveryProofSHA256 string `json:"synthetic_recovery_proof_sha256"`
	CoreCustodyRef               string `json:"core_custody_ref"`
	CoreRecoveryProofSHA256      string `json:"core_recovery_proof_sha256"`
	TrustSHA256                  string `json:"trust_sha256"`
	PolicySHA256                 string `json:"policy_sha256"`
	IssuedAt                     int64  `json:"issued_at"`
	ExpiresAt                    int64  `json:"expires_at"`
	LocalLossAccepted            bool   `json:"local_loss_accepted,omitempty"`
	LocalCustodyRef              string `json:"local_custody_ref,omitempty"`
	CorePQPublicFingerprint      string `json:"core_pq_public_fingerprint,omitempty"`
	CorePQBundleSHA256           string `json:"core_pq_bundle_sha256,omitempty"`
}
type signedBaselineRecoveryCustody struct {
	Custody   json.RawMessage `json:"custody"`
	Signature []byte          `json:"signature"`
}
type verifiedBaselineProvisioning struct {
	bundle  baselineProvisioningBundle
	trust   baselineProductionTrust
	policy  nodeBaselinePolicy
	custody baselineRecoveryCustody
	owner   *ecdsa.PublicKey
}

// No automatic anchor creation. Only a protected root-owned independent pin
// is accepted, not a path or fingerprint from the provisioning package.
func readBaselineRootAnchor(o nodeOptions) (baselineRootAnchor, error) {
	var bad baselineRootAnchor
	if os.Geteuid() != 0 || !canonicalNodePath(productionAnchorPath) {
		return bad, errProductionProvisioning
	}
	for p := filepath.Dir(productionAnchorPath); ; p = filepath.Dir(p) {
		var st unix.Stat_t
		if unix.Lstat(p, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFDIR || st.Uid != 0 || st.Mode&0022 != 0 {
			return bad, errProductionProvisioning
		}
		if p == "/" {
			break
		}
	}
	var st unix.Stat_t
	var fs unix.Statfs_t
	if unix.Lstat(productionAnchorPath, &st) != nil || !nodePrivateFile(st) || st.Mode&0777 != 0600 || unix.Statfs(productionAnchorPath, &fs) != nil || fs.Type == unix.TMPFS_MAGIC || fs.Type == unix.RAMFS_MAGIC {
		return bad, errProductionProvisioning
	}
	raw, err := nodeRead(productionAnchorPath, nodeBaselineJournalLimit)
	if err != nil {
		return bad, errProductionProvisioning
	}
	defer clear(raw)
	var a baselineRootAnchor
	if !decodeCanonicalBaseline(raw, &a) || !validBaselineAnchor(a, o) {
		return bad, errProductionProvisioning
	}
	return a, nil
}
func validBaselineAnchor(a baselineRootAnchor, o nodeOptions) bool {
	u, err := url.Parse(a.MachineOrigin)
	return validAnchorCustodyMode(a) && a.Format == productionAnchorFormat && syncReference.MatchString(a.Workspace) && syncReference.MatchString(a.NodeID) && a.State == o.state && a.Credential == o.credential && nodeBaselinePath(a.State) && nodeBaselinePath(a.Credential) && nodePathsDisjoint(a.State, a.Credential) && validReceiverFingerprint(a.OwnerFingerprint) && validReceiverFingerprint(a.CustodySignerFingerprint) && a.CustodySignerFingerprint != a.OwnerFingerprint && recoveryFingerprint.MatchString(a.GraphID) && err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.Path == "" && u.RawPath == "" && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" && u.Opaque == ""
}
func validAnchorCustodyMode(a baselineRootAnchor) bool {
	if a.CustodyMode == baselineLocalMode {
		return a.LocalLossAccepted && nodeBaselinePath(a.LocalCustodyDir) && nodeBaselinePath(a.CorePQPrivatePath) && nodeBaselinePath(a.CorePQBundlePath) && a.CorePQPrivatePath != a.CorePQBundlePath && nodePathsDisjoint(a.LocalCustodyDir, a.State) && nodePathsDisjoint(a.LocalCustodyDir, a.Credential) && recoveryFingerprint.MatchString(a.CorePQPublicFingerprint) && recoveryFingerprint.MatchString(a.CorePQBundleSHA256)
	}
	return offlineCustodyMode(a.CustodyMode, a.LocalLossAccepted) && a.LocalCustodyDir == "" && a.CorePQPrivatePath == "" && a.CorePQBundlePath == "" && a.CorePQPublicFingerprint == "" && a.CorePQBundleSHA256 == ""
}
func custodyEvidenceMatches(a baselineRootAnchor, tr baselineProductionTrust, p nodeBaselinePolicy, cu baselineRecoveryCustody) bool {
	if a.CustodyMode == baselineLocalMode {
		return localCustodyApproved(p, tr) && a.LocalLossAccepted && cu.Mode == baselineLocalMode && cu.LocalLossAccepted && cu.OfflineCustodyRef == "" && cu.LocalCustodyRef == provisioningHash([]byte(a.LocalCustodyDir)) && tr.RecoveryPrivatePath == filepath.Join(a.LocalCustodyDir, "recovery-private.bin") && cu.CorePQPublicFingerprint == a.CorePQPublicFingerprint && cu.CorePQBundleSHA256 == a.CorePQBundleSHA256 && cu.CoreCustodyRef == "same-node-local-core"
	}
	return offlineCustodyMode(a.CustodyMode, a.LocalLossAccepted) && offlineCustodyMode(p.CustodyMode, p.LocalLossAccepted) && offlineCustodyMode(tr.CustodyMode, tr.LocalLossAccepted) && cu.Mode == baselineOfflineMode && syncReference.MatchString(cu.OfflineCustodyRef) && !cu.LocalLossAccepted && cu.LocalCustodyRef == "" && cu.CorePQPublicFingerprint == "" && cu.CorePQBundleSHA256 == ""
}
func pinnedProvisioningPublic(raw []byte, pin string) (*ecdsa.PublicKey, error) {
	if len(raw) == 0 || len(raw) > 4096 || !validReceiverFingerprint(pin) {
		return nil, errProductionProvisioning
	}
	value, err := x509.ParsePKIXPublicKey(raw)
	k, ok := value.(*ecdsa.PublicKey)
	if err != nil || !ok || k.Curve != elliptic.P256() {
		return nil, errProductionProvisioning
	}
	fp, err := nodeclient.Fingerprint(k)
	if err != nil || fp != pin {
		return nil, errProductionProvisioning
	}
	return k, nil
}
func verifyProvisioningSignature(key *ecdsa.PublicKey, domain string, body, sig []byte) bool {
	if key == nil || len(sig) == 0 || len(sig) > 80 {
		return false
	}
	sum := sha256.Sum256(append([]byte(domain), body...))
	return ecdsa.VerifyASN1(key, sum[:], sig)
}
func provisioningHash(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
func verifyBaselineOwnerPair(o nodeOptions, a baselineRootAnchor, ownerDER, trustRaw, policyRaw []byte) (tr baselineProductionTrust, q nodeBaselinePolicy, owner *ecdsa.PublicKey, trustPayload, policyPayload []byte, err error) {
	if !validBaselineAnchor(a, o) {
		return tr, q, nil, nil, nil, errProductionProvisioning
	}
	owner, err = pinnedProvisioningPublic(ownerDER, a.OwnerFingerprint)
	if err != nil {
		return tr, q, nil, nil, nil, err
	}
	var t signedBaselineProductionTrust
	var p signedNodeBaselinePolicy
	if !decodeCanonicalBaseline(trustRaw, &t) || !decodeCanonicalBaseline(t.Trust, &tr) || !verifyProvisioningSignature(owner, baselineTrustDomain, t.Trust, t.Signature) || !decodeCanonicalBaseline(policyRaw, &p) || !decodeCanonicalBaseline(p.Policy, &q) || !verifyProvisioningSignature(owner, nodeBaselinePolicyDomain, p.Policy, p.Signature) {
		return tr, q, nil, nil, nil, errProductionProvisioning
	}
	now := time.Now().Unix()
	if tr.Format != baselineTrustFormat || tr.Workspace != a.Workspace || tr.NodeID != a.NodeID || tr.OwnerFingerprint != a.OwnerFingerprint || tr.GraphID != a.GraphID || !validReceiverFingerprint(tr.ReceiptFingerprint) || tr.ReceiptFingerprint == a.OwnerFingerprint || tr.ReceiptFingerprint == a.CustodySignerFingerprint || !recoveryFingerprint.MatchString(tr.RecoveryFingerprint) || !nodeBaselinePath(tr.RecoveryPrivatePath) || !nodeBaselinePath(tr.ReceiptPublicPath) || tr.RecoveryPrivatePath == tr.ReceiptPublicPath || tr.IssuedAt <= 0 || tr.IssuedAt > now || tr.ExpiresAt <= now || tr.ExpiresAt-tr.IssuedAt > 30*24*60*60 || tr.RequestIntervalMillis < 4000 || tr.RequestIntervalMillis > 60000 {
		return tr, q, nil, nil, nil, errProductionProvisioning
	}
	if validateLocalBaselinePolicy(o, a.Workspace, a.NodeID, q) != nil || q.TransportEndpoint != a.MachineOrigin+"/v1/chunks" || q.GraphID != a.GraphID || q.ExpiresAt > tr.ExpiresAt {
		return tr, q, nil, nil, nil, errProductionProvisioning
	}
	mode := "restore"
	if q.AllowBackup {
		mode = "backup"
	}
	if !productionPolicyTrustMatches(o, tr, q, mode) {
		return tr, q, nil, nil, nil, errProductionProvisioning
	}
	return tr, q, owner, t.Trust, p.Policy, nil
}
func verifyBaselineProvisioning(o nodeOptions, a baselineRootAnchor, raw []byte) (verifiedBaselineProvisioning, error) {
	bad := verifiedBaselineProvisioning{}
	if !validBaselineAnchor(a, o) || len(raw) == 0 || len(raw) > productionBundleLimit {
		return bad, errProductionProvisioning
	}
	var cfg verifiedBaselineProvisioning
	b := &cfg.bundle
	if !decodeCanonicalBaseline(raw, b) || b.Format != productionBundleFormat {
		return bad, errProductionProvisioning
	}
	tr, q, owner, trustPayload, policyPayload, err := verifyBaselineOwnerPair(o, a, b.OwnerPublicDER, b.Trust, b.Policy)
	if err != nil {
		return bad, err
	}
	custodySigner, err := pinnedProvisioningPublic(b.CustodyPublicDER, a.CustodySignerFingerprint)
	if err != nil {
		return bad, err
	}
	var c signedBaselineRecoveryCustody
	if !decodeCanonicalBaseline(b.Custody, &c) || !decodeCanonicalBaseline(c.Custody, &cfg.custody) || !verifyProvisioningSignature(custodySigner, productionCustodyDomain, c.Custody, c.Signature) {
		return bad, errProductionProvisioning
	}
	cu := cfg.custody
	now := time.Now().Unix()
	if cu.Format != productionCustodyFormat || cu.Workspace != a.Workspace || cu.NodeID != a.NodeID || cu.GraphID != a.GraphID || cu.RecoveryFingerprint != q.RecoveryFingerprint || cu.RecoveryPrivatePath != tr.RecoveryPrivatePath || !custodyEvidenceMatches(a, tr, q, cu) || !syncReference.MatchString(cu.CoreCustodyRef) || !recoveryFingerprint.MatchString(cu.SyntheticRecoveryProofSHA256) || !recoveryFingerprint.MatchString(cu.CoreRecoveryProofSHA256) || cu.TrustSHA256 != provisioningHash(trustPayload) || cu.PolicySHA256 != provisioningHash(policyPayload) || cu.IssuedAt <= 0 || cu.IssuedAt > now || cu.ExpiresAt <= now || cu.ExpiresAt > q.ExpiresAt {
		return bad, errProductionProvisioning
	}
	cfg.owner = owner
	cfg.trust = tr
	cfg.policy = q
	return cfg, nil
}

type baselineProvisionedSource struct {
	o      nodeOptions
	anchor baselineRootAnchor
}

func (s *baselineProvisionedSource) read() (verifiedBaselineProvisioning, error) {
	a, err := readBaselineRootAnchor(s.o)
	if err != nil || a != s.anchor {
		return verifiedBaselineProvisioning{}, errProductionProvisioning
	}
	raw, err := nodeRead(filepath.Join(s.o.state, productionBundleFile), productionBundleLimit)
	if err != nil {
		return verifiedBaselineProvisioning{}, errProductionProvisioning
	}
	defer clear(raw)
	return verifyBaselineProvisioning(s.o, a, raw)
}
func nodeCLIProductionBindings(o nodeOptions, op string) (*nodeBaselineBindings, error) {
	a, err := readBaselineRootAnchor(o)
	if err != nil {
		return nil, err
	}
	src := &baselineProvisionedSource{o: o, anchor: a}
	if _, err := src.read(); err != nil {
		return nil, err
	}
	return newProductionBaselineBindings(o, op, baselineProductionDependencies{OwnerFingerprint: a.OwnerFingerprint, GraphID: a.GraphID, Provisioned: src, VerifyRecoveryStorage: func(ctx context.Context, p nodeBaselinePolicy, file string) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		cfg, err := src.read()
		if err != nil || cfg.policy != p || cfg.custody.RecoveryPrivatePath != file {
			return errProductionProvisioning
		}
		if cfg.custody.Mode == baselineLocalMode && (!localCustodyDirValid(a.LocalCustodyDir) || verifyLocalCorePins(a) != nil) {
			return errProductionProvisioning
		}
		return nil
	}})
}

// Caller holds real existing protected device lock and resumed enrollment.
func importBaselineProvisioning(o nodeOptions, dir *os.File, meta nodePinned, nodeID, packagePath string) error {
	a, err := readBaselineRootAnchor(o)
	if err != nil || meta.Origin != a.MachineOrigin || meta.Workspace != a.Workspace || nodeID != a.NodeID || !canonicalNodePath(packagePath) || !nodePathsDisjoint(packagePath, o.state) || !nodePathsDisjoint(packagePath, o.credential) {
		return errProductionProvisioning
	}
	raw, err := nodeRead(packagePath, productionBundleLimit)
	if err != nil {
		return errProductionProvisioning
	}
	defer clear(raw)
	cfg, err := verifyBaselineProvisioning(o, a, raw)
	if err != nil {
		return err
	}
	if cfg.policy.AllowBackup && exactProductionSource(cfg.policy) != nil {
		return errProductionProvisioning
	}
	if _, err := readPinnedBaselinePublic(cfg.trust.ReceiptPublicPath, cfg.trust.ReceiptFingerprint); err != nil {
		return errProductionProvisioning
	}
	if dir == nil || dir.Name() != o.state {
		return errProductionProvisioning
	}
	return nodePublish(dir, productionBundleFile, bytes.Clone(raw))
}
