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
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshot"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
	"golang.org/x/sys/unix"
)

// This file is test-only. It is not linked into the plugin binary and does
// not supply default production bindings. No remote operation is possible
// unless a human explicitly signs and runs the isolated synthetic fixture.
const providerFixtureVersion = "wick-kilo-isolated-provider-fixture-v1"
const providerFixtureDomain = "wick/control-plane/isolated-provider-fixture/v1\x00"
const providerFixtureDDL = "CREATE TABLE fixture(id INTEGER PRIMARY KEY, marker TEXT NOT NULL, payload BLOB NOT NULL)"
const providerFixtureMarker = "synthetic-provider-baseline-only"
const providerFixturePayload = 2 << 20
const providerFixturePlainLimit = 8 << 20
const providerFixtureSpoolQuota = 10 << 20

var providerFixtureIDPattern = regexp.MustCompile(`^wick-provider-e2e-[a-z0-9][a-z0-9-]{2,40}$`)

type providerFixtureApproval struct {
	Format              string `json:"format"`
	FixtureID           string `json:"fixture_id"`
	Root                string `json:"root"`
	Workspace           string `json:"workspace"`
	NodeID              string `json:"node_id"`
	MachineOrigin       string `json:"machine_origin"`
	AuthorityName       string `json:"isolated_authority"`
	EnvelopeRegistry    string `json:"isolated_envelope_registry"`
	StageBucket         string `json:"isolated_stage_bucket"`
	ImmutableBucket     string `json:"isolated_immutable_bucket"`
	OwnerFingerprint    string `json:"fixture_owner_fingerprint"`
	ReceiptFingerprint  string `json:"receipt_fingerprint"`
	RecoveryFingerprint string `json:"recovery_fingerprint"`
	EnvelopeSHA256      string `json:"envelope_sha256"`
	State               string `json:"existing_state"`
	Credential          string `json:"existing_credential"`
	Scratch             string `json:"fixture_scratch"`
	ScratchQuotaBytes   int64  `json:"scratch_quota_bytes"`
	IssuedAt            int64  `json:"issued_at"`
	ExpiresAt           int64  `json:"expires_at"`
}
type signedProviderFixture struct {
	Approval  json.RawMessage `json:"approval"`
	Signature []byte          `json:"signature"`
}

func providerEnv(name string) string { return os.Getenv("WICK_KILO_PROVIDER_" + name) }
func providerExpectedRoot() (string, string, error) {
	root, id := providerEnv("FIXTURE_ROOT"), providerEnv("FIXTURE_ID")
	if !providerFixtureIDPattern.MatchString(id) || !filepath.IsAbs(root) || filepath.Clean(root) != root || filepath.Base(root) != id {
		return "", "", errors.New("invalid dedicated fixture root or ID")
	}
	return root, id, nil
}
func providerPrivatePersistentDir(path string) bool {
	if !canonicalNodePath(path) {
		return false
	}
	var st unix.Stat_t
	var fs unix.Statfs_t
	return unix.Lstat(path, &st) == nil && st.Mode&unix.S_IFMT == unix.S_IFDIR && st.Mode&0777 == 0700 && st.Uid == uint32(os.Geteuid()) &&
		unix.Statfs(path, &fs) == nil && fs.Type != unix.TMPFS_MAGIC && fs.Type != unix.RAMFS_MAGIC
}
func providerRead(root, name string, limit int64) ([]byte, error) {
	if !providerPrivatePersistentDir(root) || filepath.Base(name) != name {
		return nil, errors.New("invalid fixture artifact path")
	}
	return nodeRead(filepath.Join(root, name), limit)
}
func providerWrite(root, name string, b []byte) error {
	if !providerPrivatePersistentDir(root) || filepath.Base(name) != name {
		return errors.New("invalid synthetic fixture artifact path")
	}
	dir, err := os.Open(root)
	if err != nil {
		return err
	}
	defer dir.Close()
	return nodePublish(dir, name, b)
}
func providerPublic(root, name, pin string) (*ecdsa.PublicKey, error) {
	if !validReceiverFingerprint(pin) {
		return nil, errors.New("missing independently pinned test public fingerprint")
	}
	raw, err := providerRead(root, name, 4096)
	if err != nil {
		return nil, err
	}
	parsed, err := x509.ParsePKIXPublicKey(raw)
	k, ok := parsed.(*ecdsa.PublicKey)
	if err != nil || !ok || k.Curve != elliptic.P256() {
		return nil, errors.New("invalid synthetic public key")
	}
	fp, err := nodeclient.Fingerprint(k)
	if err != nil || fp != pin {
		return nil, errors.New("synthetic public key pin mismatch")
	}
	return k, nil
}
func providerOpaqueArtifacts(p providerFixtureApproval) (snapshotstream.ChunkKeyScope, []byte, hpke.PrivateKey, error) {
	bad := snapshotstream.ChunkKeyScope{}
	raw, err := providerRead(p.Root, "fixture-recovery-private.bin", 4096)
	if err != nil {
		return bad, nil, nil, err
	}
	defer clear(raw)
	k, err := hpke.MLKEM768X25519().NewPrivateKey(raw)
	if err != nil {
		return bad, nil, nil, errors.New("invalid synthetic recovery key")
	}
	h := sha256.Sum256(k.PublicKey().Bytes())
	if hex.EncodeToString(h[:]) != p.RecoveryFingerprint {
		return bad, nil, nil, errors.New("synthetic recovery pin mismatch")
	}
	wrapped, err := providerRead(p.Root, "fixture-key.envelope", 16<<10)
	if err != nil || len(wrapped) < 1024 {
		return bad, nil, nil, errors.New("missing protected opaque fixture envelope")
	}
	h = sha256.Sum256(wrapped)
	if hex.EncodeToString(h[:]) != p.EnvelopeSHA256 {
		return bad, nil, nil, errors.New("synthetic envelope pin mismatch")
	}
	s := snapshotstream.ChunkKeyScope{Workspace: p.Workspace, Dataset: "all", Sender: p.NodeID, Receiver: p.NodeID, KeyID: p.FixtureID, KeyEpoch: 1, RecoveryFingerprint: p.RecoveryFingerprint}
	if _, err := snapshotstream.OpenChunkKeyForRecipient(s, wrapped, k); err != nil {
		return bad, nil, nil, errors.New("synthetic envelope scope authentication failed")
	}
	return s, wrapped, k, nil
}

// Phase 1: local synthetic keys only. No enrollment/state/credential access,
// no HTTP, no production key generation. Root must not already exist.
func TestPrepareIsolatedKiloProviderFixture(t *testing.T) {
	if providerEnv("PREPARE") != "prepare-new-synthetic-fixture-v1" {
		t.Skip("explicit isolated synthetic fixture preparation required")
	}
	root, id, err := providerExpectedRoot()
	if err != nil || !providerPrivatePersistentDir(filepath.Dir(root)) {
		t.Fatal("approved new fixture directory under owned private persistent parent required")
	}
	workspace, node := providerEnv("WORKSPACE"), providerEnv("NODE_ID")
	if !syncReference.MatchString(workspace) || !syncReference.MatchString(node) {
		t.Fatal("independent expected enrolled identifiers required")
	}
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal("fixture root must be newly created; never overwrite")
	}
	recovery, err := hpke.MLKEM768X25519().GenerateKey()
	if err != nil {
		t.Fatal("synthetic key generation failed")
	}
	private, err := recovery.Bytes()
	if err != nil {
		t.Fatal("cannot encode synthetic recovery key")
	}
	defer clear(private)
	h := sha256.Sum256(recovery.PublicKey().Bytes())
	recoveryFP := hex.EncodeToString(h[:])
	keyset, err := snapshotstream.NewKeyset()
	if err != nil {
		t.Fatal("cannot create synthetic dataset keyset")
	}
	scope := snapshotstream.ChunkKeyScope{Workspace: workspace, Dataset: "all", Sender: node, Receiver: node, KeyID: id, KeyEpoch: 1, RecoveryFingerprint: recoveryFP}
	wrapped, err := snapshotstream.WrapChunkKeyForRecipient(scope, recovery.PublicKey().Bytes(), keyset)
	if err != nil {
		t.Fatal("cannot wrap synthetic dataset keyset")
	}
	h = sha256.Sum256(wrapped)
	envelopeSHA := hex.EncodeToString(h[:])
	owner, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal("cannot generate synthetic fixture owner key")
	}
	ownerPrivate, err := x509.MarshalPKCS8PrivateKey(owner)
	if err != nil {
		t.Fatal("cannot encode synthetic fixture owner")
	}
	defer clear(ownerPrivate)
	ownerPublic, err := x509.MarshalPKIXPublicKey(&owner.PublicKey)
	if err != nil {
		t.Fatal("cannot encode synthetic fixture owner public key")
	}
	ownerFP, err := nodeclient.Fingerprint(&owner.PublicKey)
	if err != nil {
		t.Fatal("cannot fingerprint synthetic fixture owner")
	}
	for name, b := range map[string][]byte{"fixture-recovery-private.bin": private, "fixture-key.envelope": wrapped, "fixture-owner-private.der": ownerPrivate, "fixture-owner-public.der": ownerPublic} {
		if err := providerWrite(root, name, b); err != nil {
			t.Fatal("cannot write protected synthetic artifact")
		}
	}
	p := providerFixtureApproval{Format: providerFixtureVersion, FixtureID: id, Root: root, Workspace: workspace, NodeID: node,
		OwnerFingerprint: ownerFP, RecoveryFingerprint: recoveryFP, EnvelopeSHA256: envelopeSHA}
	raw, _ := json.MarshalIndent(p, "", "  ")
	if err := providerWrite(root, "fixture-approval-request.json", raw); err != nil {
		t.Fatal("cannot write synthetic approval template")
	}
	t.Logf("Public test pins only: owner=%s recovery=%s envelope_sha256=%s", ownerFP, recoveryFP, envelopeSHA)
}

func providerGraphName(s string) bool {
	return syncReference.MatchString(s) && strings.Contains(strings.ToLower(s), "e2e")
}

// Legacy development buckets are allowed only as the exact ordered,
// separately reviewed pair used by the isolated provider graph. Mixing
// either one with other destinations or reversing their roles is denied.
func providerBucketPair(stage, immutable string) bool {
	if stage == "wick-controlplane-staging-20261218" && immutable == "wick-controlplane-immutable-staging" {
		return true
	}
	return stage != immutable && providerGraphName(stage) && providerGraphName(immutable)
}
func verifyProviderFixtureApproval(p providerFixtureApproval) error {
	root, id, err := providerExpectedRoot()
	if err != nil || p.Root != root || p.FixtureID != id || p.Format != providerFixtureVersion || !providerPrivatePersistentDir(root) ||
		p.Workspace != providerEnv("WORKSPACE") || p.NodeID != providerEnv("NODE_ID") || !syncReference.MatchString(p.Workspace) || !syncReference.MatchString(p.NodeID) ||
		p.MachineOrigin != providerEnv("MACHINE_ORIGIN") || p.AuthorityName != providerEnv("AUTHORITY_NAME") ||
		p.EnvelopeRegistry != providerEnv("ENVELOPE_REGISTRY") || p.StageBucket != providerEnv("STAGE_BUCKET") ||
		p.ImmutableBucket != providerEnv("IMMUTABLE_BUCKET") || p.OwnerFingerprint != providerEnv("OWNER_FP") ||
		p.ReceiptFingerprint != providerEnv("RECEIPT_FP") || p.RecoveryFingerprint != providerEnv("RECOVERY_FP") ||
		p.EnvelopeSHA256 != providerEnv("ENVELOPE_SHA256") || !validReceiverFingerprint(p.OwnerFingerprint) || !validReceiverFingerprint(p.ReceiptFingerprint) ||
		!recoveryFingerprint.MatchString(p.RecoveryFingerprint) || !recoveryFingerprint.MatchString(p.EnvelopeSHA256) ||
		!providerGraphName(p.AuthorityName) || !providerGraphName(p.EnvelopeRegistry) || !providerBucketPair(p.StageBucket, p.ImmutableBucket) ||
		p.State != providerEnv("STATE") || p.Credential != providerEnv("CREDENTIAL") || p.Scratch != providerEnv("SCRATCH") {
		return errors.New("fixture approval or independent pins do not match")
	}
	origin, err := url.Parse(p.MachineOrigin)
	if err != nil || origin.Scheme != "https" || origin.Hostname() == "" || origin.User != nil || origin.Path != "" || origin.RawPath != "" ||
		origin.RawQuery != "" || origin.ForceQuery || origin.Fragment != "" || origin.Opaque != "" {
		return errors.New("invalid exact fixture machine origin")
	}
	for _, name := range []string{p.State, p.Credential, p.Scratch} {
		if !nodeBaselinePath(name) || !nodePathsDisjoint(name, p.Root) {
			return errors.New("fixture must stay outside enrolled state and credentials")
		}
	}
	if !nodePathsDisjoint(p.Scratch, p.State) || !nodePathsDisjoint(p.Scratch, p.Credential) || filepath.Base(p.Scratch) != p.FixtureID+"-scratch" ||
		!canonicalNodePath(p.Scratch) {
		return errors.New("dedicated synthetic scratch required")
	}
	var info unix.Stat_t
	var fs unix.Statfs_t
	if unix.Lstat(p.Scratch, &info) != nil || info.Mode&unix.S_IFMT != unix.S_IFDIR || info.Mode&0777 != 0700 ||
		info.Uid != uint32(os.Geteuid()) || unix.Statfs(p.Scratch, &fs) != nil || fs.Type != unix.TMPFS_MAGIC {
		return errors.New("private fixture tmpfs scratch required")
	}
	quota, err := strconv.ParseInt(providerEnv("SCRATCH_QUOTA_BYTES"), 10, 64)
	if err != nil || quota != p.ScratchQuotaBytes || quota <= 0 || quota > 8<<30 ||
		int64(fs.Blocks)*int64(fs.Bsize) > quota || int64(fs.Bavail)*int64(fs.Bsize) < providerFixturePlainLimit {
		return errors.New("fixture hard tmpfs budget not reserved")
	}
	return nil
}

func strictFixtureApprovalRequest(raw []byte, p *providerFixtureApproval) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(p) == nil && d.Decode(new(any)) == io.EOF
}

// Phase 2: explicitly sign the operator-reviewed isolated test graph and
// exact independent pins. This helper creates no cloud policy or route;
// fixture owner key is only a synthetic local authorization.
func TestSignIsolatedKiloProviderFixture(t *testing.T) {
	if providerEnv("SIGN") != "approve-isolated-provider-fixture-v1" {
		t.Skip("explicit reviewed synthetic fixture approval required")
	}
	root, _, err := providerExpectedRoot()
	if err != nil {
		t.Fatal("invalid fixture")
	}
	raw, err := providerRead(root, "fixture-approval-request.json", 16<<10)
	if err != nil {
		t.Fatal("cannot open fixture approval request")
	}
	var p providerFixtureApproval
	if !strictFixtureApprovalRequest(raw, &p) {
		t.Fatal("invalid fixture approval request")
	}
	// Inputs from independently reviewed environment are part of signed
	// config, not inferred from an endpoint response or a production policy.
	p.MachineOrigin = providerEnv("MACHINE_ORIGIN")
	p.AuthorityName = providerEnv("AUTHORITY_NAME")
	p.EnvelopeRegistry = providerEnv("ENVELOPE_REGISTRY")
	p.StageBucket = providerEnv("STAGE_BUCKET")
	p.ImmutableBucket = providerEnv("IMMUTABLE_BUCKET")
	p.ReceiptFingerprint = providerEnv("RECEIPT_FP")
	p.State = providerEnv("STATE")
	p.Credential = providerEnv("CREDENTIAL")
	p.Scratch = providerEnv("SCRATCH")
	p.ScratchQuotaBytes, err = strconv.ParseInt(providerEnv("SCRATCH_QUOTA_BYTES"), 10, 64)
	if err != nil {
		t.Fatal("invalid numeric signed scratch budget")
	}
	if err := verifyProviderFixtureApproval(p); err != nil {
		t.Fatalf("fixture isolation and independent pins must be reviewed first: %v", err)
	}
	if _, err := providerPublic(root, "fixture-receipt-public.der", p.ReceiptFingerprint); err != nil {
		t.Fatal("synthetic isolated authority receipt signer pin required")
	}
	if _, _, _, err := providerOpaqueArtifacts(p); err != nil {
		t.Fatal("synthetic envelope pin or scope invalid")
	}
	owner, err := providerPublic(root, "fixture-owner-public.der", p.OwnerFingerprint)
	if err != nil {
		t.Fatal("synthetic owner key pin required")
	}
	raw, err = providerRead(root, "fixture-owner-private.der", 4096)
	if err != nil {
		t.Fatal("cannot open synthetic fixture owner signer")
	}
	defer clear(raw)
	parsed, err := x509.ParsePKCS8PrivateKey(raw)
	private, ok := parsed.(*ecdsa.PrivateKey)
	if err != nil || !ok || !private.PublicKey.Equal(owner) {
		t.Fatal("synthetic owner signer mismatch")
	}
	p.IssuedAt = time.Now().Unix()
	p.ExpiresAt = p.IssuedAt + 15*60
	body, err := json.Marshal(p)
	if err != nil {
		t.Fatal("cannot encode fixture approval")
	}
	sum := sha256.Sum256(append([]byte(providerFixtureDomain), body...))
	sig, err := ecdsa.SignASN1(rand.Reader, private, sum[:])
	if err != nil {
		t.Fatal("cannot sign isolated fixture")
	}
	envelope, err := json.Marshal(signedProviderFixture{Approval: body, Signature: sig})
	if err != nil || providerWrite(root, "fixture-approval.json", envelope) != nil {
		t.Fatal("cannot publish one-time isolated approval")
	}
}

func readProviderFixtureApprovalFile(name string, requireCurrent bool) (providerFixtureApproval, *ecdsa.PublicKey, *ecdsa.PublicKey, error) {
	var bad providerFixtureApproval
	root, _, err := providerExpectedRoot()
	if err != nil {
		return bad, nil, nil, err
	}
	raw, err := providerRead(root, name, 16<<10)
	if err != nil {
		return bad, nil, nil, err
	}
	var envelope signedProviderFixture
	var p providerFixtureApproval
	if !decodeCanonicalBaseline(raw, &envelope) || !decodeCanonicalBaseline(envelope.Approval, &p) || len(envelope.Signature) == 0 || len(envelope.Signature) > 80 ||
		verifyProviderFixtureApproval(p) != nil {
		return bad, nil, nil, errors.New("invalid isolated fixture approval")
	}
	now := time.Now().Unix()
	if p.IssuedAt <= 0 || p.IssuedAt > now || p.ExpiresAt <= p.IssuedAt || p.ExpiresAt-p.IssuedAt > 15*60 || (requireCurrent && p.ExpiresAt <= now) {
		return bad, nil, nil, errors.New("isolated fixture approval expired")
	}
	owner, err := providerPublic(root, "fixture-owner-public.der", p.OwnerFingerprint)
	if err != nil {
		return bad, nil, nil, err
	}
	sum := sha256.Sum256(append([]byte(providerFixtureDomain), envelope.Approval...))
	if !ecdsa.VerifyASN1(owner, sum[:], envelope.Signature) {
		return bad, nil, nil, errors.New("isolated fixture approval signature mismatch")
	}
	receipt, err := providerPublic(root, "fixture-receipt-public.der", p.ReceiptFingerprint)
	if err != nil {
		return bad, nil, nil, err
	}
	return p, owner, receipt, nil
}

const providerFixtureRenewMode = "renew-exact-prebaseline-fixture-approval-v1"
const providerFixtureUseRenewedMode = "use-exact-renewed-fixture-approval-v1"

func providerSameRenewedScope(prior, next providerFixtureApproval) bool {
	if next.IssuedAt <= prior.IssuedAt || next.ExpiresAt <= prior.ExpiresAt {
		return false
	}
	next.IssuedAt = prior.IssuedAt
	next.ExpiresAt = prior.ExpiresAt
	return next == prior
}

func readProviderFixtureApproval() (providerFixtureApproval, *ecdsa.PublicKey, *ecdsa.PublicKey, error) {
	if providerEnv("USE_RENEWED_APPROVAL") == "" {
		return readProviderFixtureApprovalFile("fixture-approval.json", true)
	}
	var bad providerFixtureApproval
	if providerEnv("USE_RENEWED_APPROVAL") != providerFixtureUseRenewedMode || providerEnv("RESUME") != providerFixtureResumeMode {
		return bad, nil, nil, errors.New("renewed isolated approval requires exact explicit resume")
	}
	prior, owner, receipt, err := readProviderFixtureApprovalFile("fixture-approval.json", false)
	if err != nil {
		return bad, nil, nil, err
	}
	next, owner2, receipt2, err := readProviderFixtureApprovalFile("fixture-resume-approval.json", true)
	if err != nil || !providerSameRenewedScope(prior, next) || !owner.Equal(owner2) || !receipt.Equal(receipt2) {
		return bad, nil, nil, errors.New("renewed approval changed independently pinned fixture scope")
	}
	return next, owner, receipt, nil
}

// Optional reviewed local renewal for an expired pre-baseline fixture.
// Retain the original signed approval; issue a single separately named
// renewed file with exactly the same scope/pins and new validity times.
// This never reconfigures the isolated provider or grants production access.
func TestRenewIsolatedKiloProviderFixtureApproval(t *testing.T) {
	if providerEnv("RENEW_APPROVAL") != providerFixtureRenewMode {
		t.Skip("explicit isolated fixture approval renewal required")
	}
	if providerEnv("RESUME") != providerFixtureResumeMode || providerEnv("USE_RENEWED_APPROVAL") != "" {
		t.Fatal("exact pre-baseline resume required before local approval renewal")
	}
	p, owner, _, err := readProviderFixtureApprovalFile("fixture-approval.json", false)
	if err != nil {
		t.Fatal("prior independently pinned fixture approval signature invalid")
	}
	if _, _, _, err := providerOpaqueArtifacts(p); err != nil {
		t.Fatal("unchanged synthetic opaque envelope required")
	}
	if _, _, err := resumeProviderFixtureDatabase(t.Context(), p); err != nil {
		t.Fatal("fixture not at exact pre-baseline state; no renewal")
	}
	raw, err := providerRead(p.Root, "fixture-owner-private.der", 4096)
	if err != nil {
		t.Fatal("cannot open same synthetic fixture owner signer")
	}
	defer clear(raw)
	parsed, err := x509.ParsePKCS8PrivateKey(raw)
	private, ok := parsed.(*ecdsa.PrivateKey)
	if err != nil || !ok || !private.PublicKey.Equal(owner) {
		t.Fatal("same synthetic fixture owner signer required")
	}
	next := p
	next.IssuedAt = time.Now().Unix()
	next.ExpiresAt = next.IssuedAt + 15*60
	if !providerSameRenewedScope(p, next) {
		t.Fatal("renewal must extend exact previously signed validity only")
	}
	body, err := json.Marshal(next)
	if err != nil {
		t.Fatal("cannot encode exact renewed fixture approval")
	}
	sum := sha256.Sum256(append([]byte(providerFixtureDomain), body...))
	sig, err := ecdsa.SignASN1(rand.Reader, private, sum[:])
	if err != nil {
		t.Fatal("cannot sign exact renewed fixture approval")
	}
	signed, err := json.Marshal(signedProviderFixture{Approval: body, Signature: sig})
	if err != nil || providerWrite(p.Root, "fixture-resume-approval.json", signed) != nil {
		t.Fatal("cannot publish separate one-time renewed approval")
	}
	t.Log("Original signed approval retained; exact synthetic fixture validity renewed only.")
}

// Test-only existing runtime entry. Never create identity or enrollment,
// regenerate credentials, copy/reset sequences, or print key material.
func withProviderFixtureSession(ctx context.Context, p providerFixtureApproval, use func(*nodeclient.Session) error) error {
	if _, err := os.Lstat(filepath.Join(p.State, ".lock")); err != nil {
		return errors.New("existing protected node lock required")
	}
	dir, lock, err := nodeState(p.State)
	if err != nil {
		return err
	}
	defer dir.Close()
	defer lock.Close()
	keys, err := nodeKeys(p.Credential, p.State)
	if err != nil {
		return err
	}
	defer keys.clear()
	meta, device, err := loadNode(p.State, keys)
	if err != nil || meta.Origin != p.MachineOrigin || meta.Workspace != p.Workspace {
		return errors.New("existing enrolled origin/workspace pin mismatch")
	}
	var enrolled protectedEnrollment
	if nodeReadJSON(filepath.Join(p.State, sessionFile), &enrolled) != nil || enrolled.NodeID != p.NodeID {
		return errors.New("existing enrolled node pin mismatch")
	}
	client, err := nodeclient.New(meta.Origin, meta.Workspace, nil, device)
	if err != nil {
		return err
	}
	db, seq, err := nodeSequences(ctx, p.State, false)
	if err != nil {
		return err
	}
	defer db.Close()
	s, err := client.ResumeSession(keys.session, enrolled.Envelope, nodeclient.SessionIdentity{NodeID: enrolled.NodeID, Platform: meta.Platform, Device: &device.PublicKey}, seq)
	if err != nil {
		return errors.New("existing session could not resume; no reenrollment allowed")
	}
	return use(s)
}

func providerFixtureDatabase(ctx context.Context, p providerFixtureApproval) (string, string, error) {
	// No DB path comes from config/flags. Fixed names only, new root
	// directories and O_EXCL source prevent using any existing SQLite DB.
	for _, name := range []string{"source", "spool", "restore-cipher", "recovery", "journal"} {
		if err := os.Mkdir(filepath.Join(p.Root, name), 0700); err != nil {
			return "", "", errors.New("fixture runtime directories already exist; refuse to overwrite")
		}
	}
	entries, err := os.ReadDir(p.Scratch)
	if err != nil || len(entries) != 0 {
		return "", "", errors.New("fixture scratch is not empty")
	}
	source := filepath.Join(p.Root, "source", "synthetic.sqlite")
	schema, err := createProviderSyntheticDatabase(ctx, source)
	if err != nil {
		return "", "", err
	}
	return source, schema, nil
}

func expectedProviderFixtureSchema(ctx context.Context) (string, error) {
	// Independent expected catalog derives only from the fixed trusted DDL.
	trusted, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return "", err
	}
	defer trusted.Close()
	if _, err := trusted.ExecContext(ctx, providerFixtureDDL); err != nil {
		return "", err
	}
	return snapshot.OfflineSchemaDigest(ctx, trusted)
}

// Exclusively create the exact deterministic synthetic file. Used for
// first-run fixture and private temporary resume-reference only.
func createProviderSyntheticDatabase(ctx context.Context, source string) (schema string, retErr error) {
	f, err := os.OpenFile(source, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	u := url.URL{Scheme: "file", Path: source, RawQuery: "mode=rw"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return "", err
	}
	defer func() { retErr = errors.Join(retErr, db.Close()) }()
	if _, err := db.ExecContext(ctx, providerFixtureDDL); err != nil {
		return "", err
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO fixture VALUES(1,?,zeroblob(?))", providerFixtureMarker, providerFixturePayload); err != nil {
		return "", err
	}
	actual, err := snapshot.OfflineSchemaDigest(ctx, db)
	if err != nil {
		return "", err
	}
	schema, err = expectedProviderFixtureSchema(ctx)
	if err != nil || schema != actual {
		return "", errors.New("synthetic schema mismatch")
	}
	var pageSize, pages int64
	if db.QueryRowContext(ctx, "PRAGMA page_size").Scan(&pageSize) != nil || db.QueryRowContext(ctx, "PRAGMA page_count").Scan(&pages) != nil ||
		pageSize <= 0 || pages <= 0 || pages > providerFixturePlainLimit/pageSize {
		return "", errors.New("synthetic source exceeded hard byte bound")
	}
	return schema, nil
}

const providerFixtureResumeMode = "resume-exact-prebaseline-envelope-fixture-v1"

func providerResumeEmpty(dir string) bool {
	entries, err := os.ReadDir(dir)
	return err == nil && len(entries) == 0
}

func providerResumePrivateFile(path string) (os.FileInfo, error) {
	if !canonicalNodePath(path) {
		return nil, errors.New("noncanonical recovered fixture file")
	}
	var st unix.Stat_t
	if unix.Lstat(path, &st) != nil || !nodePrivateFile(st) || st.Mode&0777 != 0600 {
		return nil, errors.New("unprotected recovered fixture file")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("invalid recovered fixture file")
	}
	return info, nil
}

// Reconcile only the precise pre-baseline phase: all local generated
// directories exist, no capture/prepared/receipt/temp/spool/restore state
// whatsoever, and the exact synthetic fixture file is independently known.
// The signed fixture approval and remote pins are checked before invoking
// this helper. The operator must independently confirm the isolated remote
// baseline namespace is still empty; envelope Publish/Read can be retried
// idempotently because its exact opaque digest was independently approved.
func resumeProviderFixtureDatabase(ctx context.Context, p providerFixtureApproval) (source, schema string, retErr error) {
	bad := errors.New("resume refused: fixture is not the exact empty pre-baseline state")
	root, id, err := providerExpectedRoot()
	if err != nil || root != p.Root || id != p.FixtureID || !providerPrivatePersistentDir(root) {
		return "", "", bad
	}
	allowedFiles := map[string]bool{"fixture-recovery-private.bin": true, "fixture-key.envelope": true, "fixture-owner-private.der": true,
		"fixture-owner-public.der": true, "fixture-approval-request.json": true, "fixture-receipt-public.der": true, "fixture-approval.json": true}
	if providerEnv("USE_RENEWED_APPROVAL") == providerFixtureUseRenewedMode {
		allowedFiles["fixture-resume-approval.json"] = true
	}
	dirs := map[string]bool{"source": true, "spool": true, "restore-cipher": true, "recovery": true, "journal": true}
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", "", bad
	}
	found := 0
	for _, entry := range entries {
		name := entry.Name()
		path := filepath.Join(root, name)
		if dirs[name] {
			if !providerPrivatePersistentDir(path) {
				return "", "", bad
			}
			found++
			if name != "source" && !providerResumeEmpty(path) {
				return "", "", bad
			}
		} else if allowedFiles[name] {
			if _, err := providerResumePrivateFile(path); err != nil {
				return "", "", bad
			}
		} else {
			return "", "", bad
		}
	}
	if found != len(dirs) {
		return "", "", bad
	}
	// Critical approval and envelope artifacts must still exist; optional
	// synthetic owner private key and unsigned template need not remain.
	for _, name := range []string{"fixture-recovery-private.bin", "fixture-key.envelope", "fixture-owner-public.der", "fixture-receipt-public.der", "fixture-approval.json"} {
		if _, err := providerResumePrivateFile(filepath.Join(root, name)); err != nil {
			return "", "", bad
		}
	}
	if !canonicalNodePath(p.Scratch) || filepath.Base(p.Scratch) != p.FixtureID+"-scratch" || !nodePathsDisjoint(p.Scratch, root) {
		return "", "", bad
	}
	var scratchInfo unix.Stat_t
	var fs unix.Statfs_t
	if unix.Lstat(p.Scratch, &scratchInfo) != nil || scratchInfo.Mode&unix.S_IFMT != unix.S_IFDIR || scratchInfo.Mode&0777 != 0700 ||
		scratchInfo.Uid != uint32(os.Geteuid()) || unix.Statfs(p.Scratch, &fs) != nil || fs.Type != unix.TMPFS_MAGIC || !providerResumeEmpty(p.Scratch) {
		return "", "", bad
	}
	sourceDir := filepath.Join(root, "source")
	files, err := os.ReadDir(sourceDir)
	if err != nil || len(files) != 1 || files[0].Name() != "synthetic.sqlite" {
		return "", "", bad
	}
	source = filepath.Join(sourceDir, "synthetic.sqlite")
	before, err := providerResumePrivateFile(source)
	if err != nil || before.Size() < 100 || before.Size() > providerFixturePlainLimit {
		return "", "", bad
	}
	schema, err = expectedProviderFixtureSchema(ctx)
	if err != nil {
		return "", "", bad
	}
	if err := checkProviderResumeDatabase(ctx, source, schema, before.Size()); err != nil {
		return "", "", bad
	}
	// Require the complete physical source image to be reproducible from
	// the exact known synthetic fixture SQL, not merely valid rows. This
	// also excludes hidden bytes in unused SQLite pages. Never rewrite the
	// source or use its contents as the reference. The reference is private
	// approved tmpfs only and removed on every outcome.
	refDir, err := os.MkdirTemp(p.Scratch, ".fixture-resume-reference-")
	if err != nil {
		return "", "", bad
	}
	defer func() {
		if err := os.RemoveAll(refDir); err != nil {
			source, schema = "", ""
			retErr = errors.Join(retErr, bad)
		}
		if !providerResumeEmpty(p.Scratch) {
			source, schema = "", ""
			retErr = errors.Join(retErr, bad)
		}
	}()
	ref := filepath.Join(refDir, "synthetic.sqlite")
	if expected, err := createProviderSyntheticDatabase(ctx, ref); err != nil || expected != schema {
		return "", "", bad
	}
	want, err := providerResumeFileDigest(ctx, ref)
	if err != nil {
		return "", "", bad
	}
	got, err := providerResumeFileDigest(ctx, source)
	if err != nil || got != want {
		return "", "", bad
	}
	after, err := providerResumePrivateFile(source)
	if err != nil || !os.SameFile(before, after) || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		return "", "", bad
	}
	return source, schema, nil
}

func checkProviderResumeDatabase(ctx context.Context, source, schema string, physicalSize int64) error {
	bad := errors.New("invalid exact synthetic resume source")
	u := url.URL{Scheme: "file", Path: source, RawQuery: "mode=ro&immutable=1&_pragma=trusted_schema(0)&_pragma=query_only(1)&_pragma=temp_store(2)"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return bad
	}
	defer db.Close()
	actual, err := snapshot.OfflineSchemaDigest(ctx, db)
	if err != nil || actual != schema {
		return bad
	}
	var pageSize, pages int64
	if db.QueryRowContext(ctx, "PRAGMA page_size").Scan(&pageSize) != nil || db.QueryRowContext(ctx, "PRAGMA page_count").Scan(&pages) != nil ||
		pageSize <= 0 || pages <= 0 || pages > providerFixturePlainLimit/pageSize || pageSize*pages != physicalSize {
		return bad
	}
	rows, err := db.QueryContext(ctx, "PRAGMA integrity_check")
	if err != nil {
		return bad
	}
	var result string
	ok := rows.Next() && rows.Scan(&result) == nil && result == "ok" && !rows.Next() && rows.Err() == nil
	rows.Close()
	if !ok {
		return bad
	}
	rows, err = db.QueryContext(ctx, "SELECT id,marker,typeof(payload),length(payload),payload=zeroblob(?) FROM fixture", providerFixturePayload)
	if err != nil {
		return bad
	}
	defer rows.Close()
	var id, size int
	var marker, kind string
	var zero bool
	if !rows.Next() || rows.Scan(&id, &marker, &kind, &size, &zero) != nil || id != 1 || marker != providerFixtureMarker || kind != "blob" || size != providerFixturePayload || !zero || rows.Next() || rows.Err() != nil {
		return bad
	}
	return nil
}

func providerResumeFileDigest(ctx context.Context, path string) ([sha256.Size]byte, error) {
	var out [sha256.Size]byte
	before, err := providerResumePrivateFile(path)
	if err != nil || before.Size() < 100 || before.Size() > providerFixturePlainLimit {
		return out, errors.New("invalid bounded resume image")
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return out, err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	actual, err := f.Stat()
	if err != nil || !os.SameFile(before, actual) || actual.Size() != before.Size() {
		return out, errors.New("resume source changed during open")
	}
	h := sha256.New()
	if err := ctx.Err(); err != nil {
		return out, err
	}
	n, err := io.Copy(h, io.LimitReader(f, providerFixturePlainLimit+1))
	after, statErr := f.Stat()
	if err != nil || statErr != nil || n != actual.Size() || after.Size() != actual.Size() || !after.ModTime().Equal(actual.ModTime()) || ctx.Err() != nil {
		return out, errors.New("resume source changed during read")
	}
	copy(out[:], h.Sum(nil))
	return out, nil
}

// RoundTripper permits exactly signed isolated machine chunk endpoint.
// Drop a successful commit response locally AFTER the server returns ACK;
// the native sender must reconcile rather than reseal/upload again.
type providerFixtureHTTP struct {
	origin                           string
	base                             *http.Transport
	mu                               sync.Mutex
	stages, commits, reads, renewals int
	dropped                          bool
}

func newProviderFixtureHTTP(origin string) *providerFixtureHTTP {
	base := http.DefaultTransport.(*http.Transport).Clone()
	base.Proxy = nil
	return &providerFixtureHTTP{origin: origin, base: base}
}
func (t *providerFixtureHTTP) RoundTrip(req *http.Request) (*http.Response, error) {
	u := *req.URL
	action := strings.TrimPrefix(u.Path, "/v1/chunks/")
	u.Path = ""
	if u.String() != t.origin || req.URL.RawQuery != "" || req.URL.Fragment != "" || req.URL.RawPath != "" ||
		req.URL.Path != "/v1/chunks/"+action {
		return nil, errors.New("fixture refused unpinned endpoint")
	}
	switch action {
	case "receipt", "begin", "status", "stage", "promote", "verify", "commit", "renew_receipt", "read_chunk":
	default:
		return nil, errors.New("fixture refused unexpected action")
	}
	if (action == "stage" && req.Method != "PUT") || (action != "stage" && req.Method != "POST") {
		return nil, errors.New("fixture refused unexpected HTTP method")
	}
	t.mu.Lock()
	switch action {
	case "stage":
		t.stages++
	case "commit":
		t.commits++
	case "read_chunk":
		t.reads++
	case "renew_receipt":
		t.renewals++
	}
	t.mu.Unlock()
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	drop := action == "commit" && resp.StatusCode == 200 && !t.dropped
	if drop {
		t.dropped = true
	}
	t.mu.Unlock()
	if drop {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 8192))
		resp.Body.Close()
		return nil, errors.New("synthetic fixture deliberately discarded committed response")
	}
	return resp, nil
}
func (t *providerFixtureHTTP) counts() (int, int, int, int, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.stages, t.commits, t.reads, t.renewals, t.dropped
}

// Phase 3: explicit owner-reviewed isolated synthetic provider canary. This
// test is skipped in all ordinary builds. It touches only its dedicated local
// fixture artifacts, the normal enrolled proof sequence, and explicitly
// configured isolated provider services. No real DB or production deployment.
func TestIsolatedKiloProviderBaselineE2E(t *testing.T) {
	if providerEnv("RUN") != "run-isolated-synthetic-provider-e2e-v1" {
		t.Skip("explicit isolated provider run required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	p, owner, receipt, err := readProviderFixtureApproval()
	if err != nil {
		t.Fatal("independently signed and pinned isolated fixture required")
	}
	scope, wrapped, recovery, err := providerOpaqueArtifacts(p)
	if err != nil {
		t.Fatal("protected synthetic recovery envelope required")
	}
	envelopeScope := snapshotstream.KeyEnvelopeScope{Purpose: "snapshot", KeyScope: scope, EnvelopeSHA256: p.EnvelopeSHA256}
	// Every local destination is tied to an approved synthetic fixture
	// before any provider mutation. Existing artifacts are denied by
	// default; only an explicit exact pre-baseline resume is accepted.
	var source, schema string
	switch providerEnv("RESUME") {
	case "":
		source, schema, err = providerFixtureDatabase(ctx, p)
	case providerFixtureResumeMode:
		source, schema, err = resumeProviderFixtureDatabase(ctx, p)
	default:
		t.Fatal("unknown isolated fixture resume opt-in")
	}
	if err != nil {
		t.Fatal("unable to prepare or strictly reconcile exact synthetic pre-baseline fixture")
	}
	// Verify existing enrollment only, then publish exact previously
	// approved opaque envelope to the isolated namespace. No new key or
	// source snapshot may be inferred from an absent read.
	if err := withProviderFixtureSession(ctx, p, func(s *nodeclient.Session) error {
		keyTransport, err := nodeclient.NewSessionKeyEnvelopeTransport(s)
		if err != nil {
			return err
		}
		created, err := keyTransport.Publish(ctx, envelopeScope, wrapped)
		if err != nil {
			// Native envelope transport returns only bounded sanitized
			// operation/status errors, never headers, body or credential.
			return fmt.Errorf("opaque fixture envelope publish: %w", err)
		}
		t.Logf("Opaque synthetic fixture envelope Publish verified (created=%t).", created)
		got, err := keyTransport.Read(ctx, envelopeScope)
		if err != nil {
			return fmt.Errorf("opaque fixture envelope read: %w", err)
		}
		if !bytes.Equal(got, wrapped) {
			return errors.New("opaque synthetic envelope exact readback failed")
		}
		_, err = snapshotstream.OpenSnapshotRecoveryEnvelope(envelopeScope, got, recovery)
		if err != nil {
			return errors.New("opaque synthetic fixture hybrid open failed")
		}
		t.Log("Opaque synthetic fixture envelope authenticated Read verified.")
		return nil
	}); err != nil {
		t.Fatalf("existing session or isolated synthetic envelope provider test failed: %v", err)
	}
	policy := nodeBaselinePolicy{Format: nodeBaselinePolicyVersion, Workspace: p.Workspace, NodeID: p.NodeID, Revision: p.FixtureID,
		IssuedAt: p.IssuedAt, ExpiresAt: p.ExpiresAt, AllowBackup: true, AllowRestore: true,
		Capture: snapshot.FullBaselineRequest{Source: source, Scratch: p.Scratch, SpoolPath: filepath.Join(p.Root, "spool", "fixture.spool"),
			Scope:      snapshotstream.Scope{Workspace: p.Workspace, Sender: p.NodeID, Receiver: p.NodeID, SnapshotID: p.FixtureID + "-snapshot", Dataset: "all", KeyID: p.FixtureID},
			Generation: 1, KeyEpoch: 1, ExpectedSchema: schema, MaxPlainBytes: providerFixturePlainLimit, SpoolQuotaBytes: providerFixtureSpoolQuota, ScratchQuotaBytes: p.ScratchQuotaBytes},
		WrappedKeyRef: p.FixtureID, RecoveryFingerprint: p.RecoveryFingerprint, ReceiptFingerprint: p.ReceiptFingerprint,
		TransportEndpoint: p.MachineOrigin + "/v1/chunks", RestoreCipherDir: filepath.Join(p.Root, "restore-cipher"), RecoveryTarget: filepath.Join(p.Root, "recovery", "detached")}
	rt := newProviderFixtureHTTP(p.MachineOrigin)
	defer rt.base.CloseIdleConnections()
	captures := 0
	b := &nodeBaselineBindings{
		PolicyAuthority: func(context.Context, *nodeclient.Session) (*ecdsa.PublicKey, error) { return owner, nil },
		VerifyCurrent: func(_ context.Context, _ *nodeclient.Session, actual nodeBaselinePolicy) error {
			now, _, _, err := readProviderFixtureApproval()
			if err != nil || now != p || actual != policy {
				return errBaselinePolicy
			}
			return nil
		},
		WithSourceFence: func(c context.Context, _ *nodeclient.Session, actual nodeBaselinePolicy, run func(context.Context, func(context.Context) error) error) error {
			if actual != policy || !canonicalNodePath(source) {
				return errBaselinePolicy
			}
			before, err := os.Lstat(source)
			if err != nil || !before.Mode().IsRegular() {
				return errBaselinePolicy
			}
			captures++
			// Only the harness created this synthetic closed DB.
			return run(c, func(context.Context) error {
				info, err := os.Lstat(source)
				if err != nil || !os.SameFile(before, info) || !canonicalNodePath(source) {
					return errBaselinePolicy
				}
				return nil
			})
		},
		ResolveCodec: func(c context.Context, s *nodeclient.Session, actual nodeBaselinePolicy) (unwrappedNodeBaselineCodec, error) {
			if actual != policy {
				return unwrappedNodeBaselineCodec{}, errBaselinePolicy
			}
			keyTransport, err := nodeclient.NewSessionKeyEnvelopeTransport(s)
			if err != nil {
				return unwrappedNodeBaselineCodec{}, err
			}
			got, err := keyTransport.Read(c, envelopeScope)
			if err != nil {
				return unwrappedNodeBaselineCodec{}, err
			}
			handle, err := snapshotstream.OpenSnapshotRecoveryEnvelope(envelopeScope, got, recovery)
			if err != nil {
				return unwrappedNodeBaselineCodec{}, err
			}
			codec, err := snapshotstream.New(handle, providerFixturePlainLimit)
			if err != nil {
				return unwrappedNodeBaselineCodec{}, err
			}
			return unwrappedNodeBaselineCodec{Codec: codec, Scope: actual.Capture.Scope, Generation: 1, KeyEpoch: 1, WrappedKeyRef: actual.WrappedKeyRef, RecoveryFingerprint: actual.RecoveryFingerprint}, nil
		},
		ReceiptAuthority: func(context.Context, *nodeclient.Session, nodeBaselinePolicy) (*ecdsa.PublicKey, error) {
			return receipt, nil
		},
		PrivateHTTPClient: func(context.Context, *nodeclient.Session, nodeBaselinePolicy) (*http.Client, error) {
			return &http.Client{Transport: rt}, nil
		},
	}
	run := func(op string) error {
		// Reopen the real protected enrolled session from its durable
		// sequence on each operation, like a native command restart.
		return withProviderFixtureSession(ctx, p, func(s *nodeclient.Session) error {
			journal, err := os.Open(filepath.Join(p.Root, "journal"))
			if err != nil {
				return err
			}
			defer journal.Close()
			return runAuthorizedBaselineNode(ctx, op, s, journal, io.Discard, b, policy)
		})
	}
	if err := run("backup-baseline"); err == nil {
		t.Fatal("deliberately dropped acknowledgement unexpectedly accepted")
	}
	stages, commits, _, _, dropped := rt.counts()
	if !dropped || commits != 1 || stages < 2 || captures != 1 {
		t.Fatal("provider commit was not proven before deliberate response loss")
	}
	if err := run("backup-baseline"); err != nil {
		t.Fatal("exact committed fixture retry failed; candidate retained")
	}
	afterStages, afterCommits, _, _, _ := rt.counts()
	if afterStages != stages || afterCommits != commits || captures != 1 {
		t.Fatal("exact committed retry re-uploaded or recaptured")
	}
	if err := run("restore-baseline"); err != nil {
		t.Fatal("isolated same-node fixture restore failed")
	}
	_, _, reads, renewals, _ := rt.counts()
	if reads != stages || renewals != 1 {
		t.Fatal("incomplete exact recipient chunk readback")
	}
	u := url.URL{Scheme: "file", Path: filepath.Join(policy.RecoveryTarget, "snapshot.sqlite"), RawQuery: "mode=ro&immutable=1"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		t.Fatal("cannot inspect detached synthetic artifact")
	}
	defer db.Close()
	var marker string
	var size int
	if err := db.QueryRowContext(ctx, "SELECT marker,length(payload) FROM fixture WHERE id=1").Scan(&marker, &size); err != nil ||
		marker != providerFixtureMarker || size != providerFixturePayload {
		t.Fatal("detached synthetic data differs")
	}
	if err := run("restore-baseline"); err != nil {
		t.Fatal("independent detached checkpoint re-verification failed")
	}
	_, _, afterReads, afterRenewals, _ := rt.counts()
	if afterReads != reads || afterRenewals != renewals {
		t.Fatal("verified detached checkpoint unnecessarily re-downloaded")
	}
	t.Logf("Isolated synthetic provider E2E verified: %d chunk uploads; zero repeated upload after deliberate lost ACK; %d immutable reads; detached checkpoint.", stages, reads)
}

// Local no-network guard test also runs in normal CI.
func TestProviderFixtureGuardRejectsUnsafeInputs(t *testing.T) {
	t.Setenv("WICK_KILO_PROVIDER_FIXTURE_ID", "production")
	t.Setenv("WICK_KILO_PROVIDER_FIXTURE_ROOT", "/tmp/production")
	if _, _, err := providerExpectedRoot(); err == nil {
		t.Fatal("non-fixture root accepted")
	}
	for _, name := range []string{"wick-agent", "wick-agent-temporary", "production", "../e2e"} {
		if providerGraphName(name) {
			t.Fatal("non-isolated provider graph name accepted")
		}
	}
	const stage = "wick-controlplane-staging-20261218"
	const immutable = "wick-controlplane-immutable-staging"
	if !providerBucketPair(stage, immutable) || !providerBucketPair("fixture-e2e-stage", "fixture-e2e-immutable") {
		t.Fatal("approved isolated development bucket pair denied")
	}
	for _, pair := range [][2]string{{immutable, stage}, {stage, "fixture-e2e-other"}, {"fixture-e2e-stage", immutable}, {"wick-agent", "wick-agent-temporary"}, {"wick-agent-temporary", "fixture-e2e-immutable"}, {stage, "wick-agent"}, {"fixture-e2e-same", "fixture-e2e-same"}} {
		if providerBucketPair(pair[0], pair[1]) {
			t.Fatal("unapproved bucket pair accepted")
		}
	}

	rt := newProviderFixtureHTTP("https://fixture.invalid")
	for _, target := range []string{"https://other.invalid/v1/chunks/receipt", "https://fixture.invalid/v1/nodes", "https://fixture.invalid/v1/chunks/stage", "https://fixture.invalid/v1/chunks/read_chunk?x=1"} {
		req, err := http.NewRequest("POST", target, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rt.RoundTrip(req); err == nil {
			t.Fatal("unexpected network target accepted")
		}
	}
}
