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
	"fmt"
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

// errProvisioningExpired marks a failure caused only by a signed
// issued/expires window versus the current time.
var errProvisioningExpired = errors.New("baseline provisioning expired")

// provisioningError keeps errors.Is(err, errProductionProvisioning) true for
// every caller while carrying the specific reason.
type provisioningError struct {
	reason  string
	expired bool
}

func (e *provisioningError) Error() string {
	return errProductionProvisioning.Error() + ": " + e.reason
}
func (e *provisioningError) Is(t error) bool {
	return t == errProductionProvisioning || (e.expired && t == errProvisioningExpired)
}
func provisioningFail(format string, args ...any) error {
	return &provisioningError{reason: fmt.Sprintf(format, args...)}
}

// provisioningReason: the specific reason without the generic prefix.
func provisioningReason(e error) string {
	var p *provisioningError
	if errors.As(e, &p) {
		return p.reason
	}
	return e.Error()
}

// provisioningCheck selects how signed issued/expires windows are checked.
// Strict (the default for every runtime caller) compares them with now.
// facts skips only that comparison: format, anchor match, key pins, every
// signature and the window shape are still verified. It is for callers that
// read identity facts only and authorize no backup, restore or release.
type provisioningCheck struct {
	now   int64
	facts bool
}

func strictProvisioning() provisioningCheck { return provisioningCheck{now: time.Now().Unix()} }

func (c provisioningCheck) window(part string, issued, expires int64) error {
	if c.facts {
		return nil
	}
	if issued > c.now {
		return provisioningFail("%s issued in the future (%s)", part, time.Unix(issued, 0).UTC().Format(time.RFC3339))
	}
	if expires <= c.now {
		return &provisioningError{reason: fmt.Sprintf("%s expired at %s", part, time.Unix(expires, 0).UTC().Format(time.RFC3339)), expired: true}
	}
	return nil
}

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
	if os.Geteuid() != 0 {
		return bad, provisioningFail("root anchor requires root (euid %d)", os.Geteuid())
	}
	if !canonicalNodePath(productionAnchorPath) {
		return bad, provisioningFail("root anchor path %s is not canonical", productionAnchorPath)
	}
	for p := filepath.Dir(productionAnchorPath); ; p = filepath.Dir(p) {
		var st unix.Stat_t
		if unix.Lstat(p, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFDIR || st.Uid != 0 || st.Mode&0022 != 0 {
			return bad, provisioningFail("root anchor parent %s must be a root-owned directory without group/world write", p)
		}
		if p == "/" {
			break
		}
	}
	var st unix.Stat_t
	var fs unix.Statfs_t
	if e := unix.Lstat(productionAnchorPath, &st); e != nil {
		return bad, provisioningFail("root anchor %s unavailable: %v", productionAnchorPath, e)
	}
	if !nodePrivateFile(st) || st.Mode&0777 != 0600 {
		return bad, provisioningFail("root anchor %s must be a single-link root-owned 0600 regular file", productionAnchorPath)
	}
	if unix.Statfs(productionAnchorPath, &fs) != nil || fs.Type == unix.TMPFS_MAGIC || fs.Type == unix.RAMFS_MAGIC {
		return bad, provisioningFail("root anchor %s must be on persistent storage (not tmpfs/ramfs)", productionAnchorPath)
	}
	raw, err := nodeRead(productionAnchorPath, nodeBaselineJournalLimit)
	if err != nil {
		return bad, provisioningFail("root anchor %s unreadable: %v", productionAnchorPath, err)
	}
	defer clear(raw)
	var a baselineRootAnchor
	if !decodeCanonicalBaseline(raw, &a) {
		return bad, provisioningFail("root anchor %s is not canonical strict JSON", productionAnchorPath)
	}
	if !validBaselineAnchor(a, o) {
		return bad, errAnchorMismatch()
	}
	return a, nil
}
func errAnchorMismatch() error {
	return provisioningFail("anchor mismatch: root anchor fields are invalid or its state/credential differ from this node's")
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
	return verifyBaselineOwnerPairWith(strictProvisioning(), o, a, ownerDER, trustRaw, policyRaw)
}
func verifyBaselineOwnerPairWith(chk provisioningCheck, o nodeOptions, a baselineRootAnchor, ownerDER, trustRaw, policyRaw []byte) (tr baselineProductionTrust, q nodeBaselinePolicy, owner *ecdsa.PublicKey, trustPayload, policyPayload []byte, err error) {
	fail := func(e error) (baselineProductionTrust, nodeBaselinePolicy, *ecdsa.PublicKey, []byte, []byte, error) {
		return tr, q, nil, nil, nil, e
	}
	if !validBaselineAnchor(a, o) {
		return fail(errAnchorMismatch())
	}
	owner, err = pinnedProvisioningPublic(ownerDER, a.OwnerFingerprint)
	if err != nil {
		return fail(provisioningFail("owner public key does not match the anchor pin"))
	}
	var t signedBaselineProductionTrust
	var p signedNodeBaselinePolicy
	if !decodeCanonicalBaseline(trustRaw, &t) || !decodeCanonicalBaseline(t.Trust, &tr) {
		return fail(provisioningFail("trust is not canonical strict JSON"))
	}
	if !verifyProvisioningSignature(owner, baselineTrustDomain, t.Trust, t.Signature) {
		return fail(provisioningFail("trust signature mismatch (owner key)"))
	}
	if !decodeCanonicalBaseline(policyRaw, &p) || !decodeCanonicalBaseline(p.Policy, &q) {
		return fail(provisioningFail("policy is not canonical strict JSON"))
	}
	if !verifyProvisioningSignature(owner, nodeBaselinePolicyDomain, p.Policy, p.Signature) {
		return fail(provisioningFail("policy signature mismatch (owner key)"))
	}
	if tr.Format != baselineTrustFormat || tr.Workspace != a.Workspace || tr.NodeID != a.NodeID || tr.OwnerFingerprint != a.OwnerFingerprint || tr.GraphID != a.GraphID || !validReceiverFingerprint(tr.ReceiptFingerprint) || tr.ReceiptFingerprint == a.OwnerFingerprint || tr.ReceiptFingerprint == a.CustodySignerFingerprint || !recoveryFingerprint.MatchString(tr.RecoveryFingerprint) || !nodeBaselinePath(tr.RecoveryPrivatePath) || !nodeBaselinePath(tr.ReceiptPublicPath) || tr.RecoveryPrivatePath == tr.ReceiptPublicPath || tr.RequestIntervalMillis < 4000 || tr.RequestIntervalMillis > 60000 {
		return fail(provisioningFail("anchor mismatch: trust format/workspace/node/owner/graph/receipt/recovery fields do not match the anchor"))
	}
	if tr.IssuedAt <= 0 || tr.ExpiresAt <= tr.IssuedAt || tr.ExpiresAt-tr.IssuedAt > 30*24*60*60 {
		return fail(provisioningFail("trust issued/expires window malformed"))
	}
	if validateLocalBaselinePolicyShape(o, a.Workspace, a.NodeID, q) != nil || q.TransportEndpoint != a.MachineOrigin+"/v1/chunks" || q.GraphID != a.GraphID {
		return fail(provisioningFail("anchor mismatch: policy fields, paths, endpoint or graph do not match the anchor and node"))
	}
	if q.ExpiresAt > tr.ExpiresAt {
		return fail(provisioningFail("policy expires after the trust"))
	}
	mode := "restore"
	if q.AllowBackup {
		mode = "backup"
	}
	if !productionPolicyTrustShape(o, tr, q, mode) {
		return fail(provisioningFail("policy does not match the trust (custody mode, fingerprints, epochs, scope or recovery path)"))
	}
	// Time windows last, so tampering or a mismatch is never reported as expiry.
	if e := chk.window("trust", tr.IssuedAt, tr.ExpiresAt); e != nil {
		return fail(e)
	}
	if e := chk.window("policy", q.IssuedAt, q.ExpiresAt); e != nil {
		return fail(e)
	}
	return tr, q, owner, t.Trust, p.Policy, nil
}
func verifyBaselineProvisioning(o nodeOptions, a baselineRootAnchor, raw []byte) (verifiedBaselineProvisioning, error) {
	return verifyBaselineProvisioningWith(strictProvisioning(), o, a, raw)
}

// verifyBaselineProvisioningFacts accepts an authentic bundle whose signed
// windows have lapsed. Only for identity facts (workspace, node, graph,
// fingerprints, pinned paths); never for backup/restore/release authority.
func verifyBaselineProvisioningFacts(o nodeOptions, a baselineRootAnchor, raw []byte) (verifiedBaselineProvisioning, error) {
	return verifyBaselineProvisioningWith(provisioningCheck{facts: true}, o, a, raw)
}
func verifyBaselineProvisioningWith(chk provisioningCheck, o nodeOptions, a baselineRootAnchor, raw []byte) (verifiedBaselineProvisioning, error) {
	bad := verifiedBaselineProvisioning{}
	if !validBaselineAnchor(a, o) {
		return bad, errAnchorMismatch()
	}
	if len(raw) == 0 || len(raw) > productionBundleLimit {
		return bad, provisioningFail("bundle size %d outside 1..%d bytes", len(raw), productionBundleLimit)
	}
	var cfg verifiedBaselineProvisioning
	b := &cfg.bundle
	if !decodeCanonicalBaseline(raw, b) || b.Format != productionBundleFormat {
		return bad, provisioningFail("bundle is not canonical strict JSON of format %s", productionBundleFormat)
	}
	// Windows are checked once everything else verified (below).
	tr, q, owner, trustPayload, policyPayload, err := verifyBaselineOwnerPairWith(provisioningCheck{facts: true}, o, a, b.OwnerPublicDER, b.Trust, b.Policy)
	if err != nil {
		return bad, err
	}
	custodySigner, err := pinnedProvisioningPublic(b.CustodyPublicDER, a.CustodySignerFingerprint)
	if err != nil {
		return bad, provisioningFail("custody signer public key does not match the anchor pin")
	}
	var c signedBaselineRecoveryCustody
	if !decodeCanonicalBaseline(b.Custody, &c) || !decodeCanonicalBaseline(c.Custody, &cfg.custody) {
		return bad, provisioningFail("custody is not canonical strict JSON")
	}
	if !verifyProvisioningSignature(custodySigner, productionCustodyDomain, c.Custody, c.Signature) {
		return bad, provisioningFail("custody signature mismatch (custody signer key)")
	}
	cu := cfg.custody
	if cu.Format != productionCustodyFormat || cu.Workspace != a.Workspace || cu.NodeID != a.NodeID || cu.GraphID != a.GraphID || cu.RecoveryFingerprint != q.RecoveryFingerprint || cu.RecoveryPrivatePath != tr.RecoveryPrivatePath || !custodyEvidenceMatches(a, tr, q, cu) || !syncReference.MatchString(cu.CoreCustodyRef) || !recoveryFingerprint.MatchString(cu.SyntheticRecoveryProofSHA256) || !recoveryFingerprint.MatchString(cu.CoreRecoveryProofSHA256) {
		return bad, provisioningFail("anchor mismatch: custody fields do not match the anchor, trust or policy")
	}
	if cu.TrustSHA256 != provisioningHash(trustPayload) || cu.PolicySHA256 != provisioningHash(policyPayload) {
		return bad, provisioningFail("custody is not bound to this trust/policy (digest mismatch)")
	}
	if cu.IssuedAt <= 0 || cu.ExpiresAt <= cu.IssuedAt || cu.ExpiresAt > q.ExpiresAt {
		return bad, provisioningFail("custody issued/expires window malformed or outlives the policy")
	}
	for _, w := range []struct {
		part            string
		issued, expires int64
	}{{"trust", tr.IssuedAt, tr.ExpiresAt}, {"policy", q.IssuedAt, q.ExpiresAt}, {"custody", cu.IssuedAt, cu.ExpiresAt}} {
		if e := chk.window(w.part, w.issued, w.expires); e != nil {
			return bad, e
		}
	}
	cfg.owner = owner
	cfg.trust = tr
	cfg.policy = q
	return cfg, nil
}

// expiresAt: the earliest signed expiry of trust, policy and custody.
func (v verifiedBaselineProvisioning) expiresAt() int64 {
	return min(v.trust.ExpiresAt, v.policy.ExpiresAt, v.custody.ExpiresAt)
}

type baselineProvisionedSource struct {
	o      nodeOptions
	anchor baselineRootAnchor
}

func (s *baselineProvisionedSource) read() (verifiedBaselineProvisioning, error) {
	return s.readWith(strictProvisioning())
}

// readFacts: see verifyBaselineProvisioningFacts. Identity facts only.
func (s *baselineProvisionedSource) readFacts() (verifiedBaselineProvisioning, error) {
	return s.readWith(provisioningCheck{facts: true})
}
func (s *baselineProvisionedSource) readWith(chk provisioningCheck) (verifiedBaselineProvisioning, error) {
	a, err := readBaselineRootAnchor(s.o)
	if err != nil {
		return verifiedBaselineProvisioning{}, err
	}
	if a != s.anchor {
		return verifiedBaselineProvisioning{}, provisioningFail("anchor mismatch: root anchor changed since it was loaded")
	}
	path := filepath.Join(s.o.state, productionBundleFile)
	raw, err := nodeRead(path, productionBundleLimit)
	if err != nil {
		return verifiedBaselineProvisioning{}, provisioningFail("bundle %s unreadable: %v", path, err)
	}
	defer clear(raw)
	return verifyBaselineProvisioningWith(chk, s.o, a, raw)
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
