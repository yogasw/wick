package replication

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hpke"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"time"

	"github.com/yogasw/wick/internal/connectors"
	"github.com/yogasw/wick/pkg/replica"
)

// LocalPermit is issued by the independently approved local grant authority,
// not by the calling plugin. A capture permit selects a single mapped record;
// an apply permit additionally binds the exact source revision, receipt and
// expected local CAS state after conflict resolution. Its short validity is
// essential: the issuing service must check current owner grant/revocation and
// causal eligibility before signing. This is not a permanent blanket grant.
type LocalPermit struct {
	Action                 string                           `json:"action"`
	Workspace              string                           `json:"workspace"`
	Graph                  string                           `json:"graph"`
	Node                   string                           `json:"node"`
	RecipientFingerprint   string                           `json:"recipientFingerprint"`
	Epoch                  uint64                           `json:"epoch"`
	Key                    replica.Key                      `json:"key"`
	SourceNode             string                           `json:"sourceNode"`
	RevisionID             string                           `json:"revisionId"`
	ReceiptSHA256          string                           `json:"receiptSHA256"`
	Local                  connectors.JoinConnectorIdentity `json:"local"`
	ExpectedLabel          *string                          `json:"expectedLabel"`
	PreviousRevision       string                           `json:"previousRevision"`
	ExpectedSettingsDigest string                           `json:"expectedSettingsDigest,omitempty"`
	ExpectedUI             bool                             `json:"expectedUI"`
	IssuedAt               int64                            `json:"issuedAt"`
	ExpiresAt              int64                            `json:"expiresAt"`
}
type SignedLocalPermit struct {
	Permit    LocalPermit `json:"permit"`
	Signature string      `json:"signature"`
}

// PermitDirectory is the core-owned authority channel. Do not make this
// writable or mintable by generic Host API calls. Files are bounded, signed
// and selected by exact key/revision, never a caller-provided file path.
type PermitDirectory interface {
	Capture(context.Context, replica.Key) (SignedLocalPermit, error)
	Apply(context.Context, string) (SignedLocalPermit, error)
}
type Trust struct {
	Workspace, Graph, Node, RecoveryFingerprint string
	Epoch                                       uint64
	GrantPin, ReceiptPin, RemotePin             *ecdsa.PublicKey
	Recovery                                    hpke.PrivateKey
}
type ProvisionedResolver struct {
	Trust     Trust
	Directory PermitDirectory
	Now       func() time.Time
	// checkTrust revokes cached trust immediately when local provisioning is
	// removed or changes. New pins/epochs require a reviewed restart.
	checkTrust func() error
}

const permitDomain = "wick/local-replica-permit/v1\x00"

func permitInput(p LocalPermit) ([]byte, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return nil, ErrDenied
	}
	return append([]byte(permitDomain), raw...), nil
}
func receiptFingerprint(d replica.LogicalDelivery) string {
	raw, _ := json.Marshal(d.Receipt)
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:])
}
func (r *ProvisionedResolver) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}
func validPin(key *ecdsa.PublicKey) bool {
	return key != nil && key.Curve == elliptic.P256() && key.X != nil && key.Y != nil && key.Curve.IsOnCurve(key.X, key.Y)
}
func (r *ProvisionedResolver) verify(ctx context.Context, v SignedLocalPermit, action string) error {
	if r == nil || r.Directory == nil || ctx.Err() != nil {
		return ErrDenied
	}
	if r.checkTrust != nil && r.checkTrust() != nil {
		return ErrDenied
	}
	t := r.Trust
	p := v.Permit
	now := r.now().UnixMilli()
	max := int64(30_000)
	if action == "capture" {
		max = 300_000
	}
	if !validPin(t.GrantPin) || !validPin(t.ReceiptPin) || (t.GrantPin.X.Cmp(t.ReceiptPin.X) == 0 && t.GrantPin.Y.Cmp(t.ReceiptPin.Y) == 0) || !replica.ValidID(t.Workspace) || !replica.Digest(t.Graph) || !replica.ValidID(t.Node) || !replica.Digest(t.RecoveryFingerprint) || t.Epoch == 0 || p.Action != action || p.Workspace != t.Workspace || p.Graph != t.Graph || p.Node != t.Node || p.RecipientFingerprint != t.RecoveryFingerprint || p.Epoch != t.Epoch || !replica.MetadataKey(p.Key) || !replica.ValidID(p.SourceNode) || p.IssuedAt <= 0 || p.IssuedAt > now || p.ExpiresAt <= now || p.ExpiresAt-p.IssuedAt > max {
		return ErrDenied
	}
	if action == "capture" {
		if p.SourceNode != t.Node || p.RevisionID != "" || p.ReceiptSHA256 != "" || p.ExpectedLabel != nil || p.PreviousRevision != "" || p.ExpectedUI {
			return ErrDenied
		}
	} else if !replica.Digest(p.RevisionID) || !replica.Digest(p.ReceiptSHA256) || (p.PreviousRevision != "" && !replica.Digest(p.PreviousRevision)) {
		return ErrDenied
	}
	if p.Key.Dataset == "connector" {
		if p.Local.Workspace != t.Workspace || p.Local.StableID != p.Key.ID || p.Local.LocalID == "" || p.Local.Owner == "" || p.Local.Kind == "" {
			return ErrDenied
		}
	} else if p.Local != (connectors.JoinConnectorIdentity{}) || p.ExpectedLabel != nil {
		return ErrDenied
	}
	raw, err := permitInput(p)
	if err != nil {
		return ErrDenied
	}
	signature, err := base64.RawURLEncoding.Strict().DecodeString(v.Signature)
	if err != nil || len(signature) != 64 || base64.RawURLEncoding.EncodeToString(signature) != v.Signature {
		return ErrDenied
	}
	h := sha256.Sum256(raw)
	if !ecdsa.Verify(t.GrantPin, h[:], new(big.Int).SetBytes(signature[:32]), new(big.Int).SetBytes(signature[32:])) {
		return ErrDenied
	}
	return nil
}
func (r *ProvisionedResolver) ResolveCapture(ctx context.Context, key replica.Key) (CaptureGrant, error) {
	if r == nil || r.Directory == nil || !replica.MetadataKey(key) {
		return CaptureGrant{}, ErrDenied
	}
	signed, err := r.Directory.Capture(ctx, key)
	if err != nil || signed.Permit.Key != key || r.verify(ctx, signed, "capture") != nil {
		return CaptureGrant{}, ErrDenied
	}
	p := signed.Permit
	return CaptureGrant{Workspace: p.Workspace, Node: p.Node, Key: p.Key, Local: p.Local}, nil
}
func (r *ProvisionedResolver) ResolveApply(ctx context.Context, d replica.LogicalDelivery, remote []byte) (ApplyGrant, error) {
	if r == nil || r.Directory == nil || !replica.Digest(d.RevisionID) {
		return ApplyGrant{}, ErrDenied
	}
	signed, err := r.Directory.Apply(ctx, d.RevisionID)
	if err != nil || r.verify(ctx, signed, "apply") != nil {
		return ApplyGrant{}, ErrDenied
	}
	p := signed.Permit
	t := r.Trust
	if r.verifyRemoteApply(remote, p) != nil {
		return ApplyGrant{}, ErrDenied
	}
	if p.RevisionID != d.RevisionID || p.ReceiptSHA256 != receiptFingerprint(d) || p.SourceNode != d.Revision.Actor || p.Key != d.Revision.Key || t.Recovery == nil || t.Recovery.KEM().ID() != hpke.MLKEM768X25519().ID() || replica.Fingerprint(t.Recovery.PublicKey().Bytes()) != t.RecoveryFingerprint {
		return ApplyGrant{}, ErrDenied
	}
	g := replica.Recipient{Node: t.Node, RecoveryFingerprint: t.RecoveryFingerprint, GrantEpoch: t.Epoch}
	if replica.VerifyLogicalDelivery(d, t.Graph, t.Workspace, g, t.ReceiptPin) != nil {
		return ApplyGrant{}, ErrDenied
	}
	return ApplyGrant{Workspace: t.Workspace, Graph: t.Graph, Recipient: g, Local: p.Local, Key: p.Key, RevisionID: p.RevisionID, ReceiptPin: t.ReceiptPin, Recovery: t.Recovery, ExpectedLabel: p.ExpectedLabel, PreviousRevision: p.PreviousRevision, ExpectedUI: p.ExpectedUI, CausalReady: true, ExpiresAt: time.UnixMilli(p.ExpiresAt)}, nil
}

// FilePermitDirectory reads only exact signed permit files from a fixed local
// protected directory. Filename is derived from record hash or revision ID.
// File replacement by an untrusted process does not create an authorization:
// every caller independently verifies the pinned grant signature and expiry.
type FilePermitDirectory struct{ Root string }

func (d FilePermitDirectory) Capture(ctx context.Context, k replica.Key) (SignedLocalPermit, error) {
	if !replica.MetadataKey(k) {
		return SignedLocalPermit{}, ErrDenied
	}
	raw, _ := json.Marshal(k)
	h := sha256.Sum256(raw)
	return d.read(ctx, "capture-"+hex.EncodeToString(h[:])+".json")
}
func (d FilePermitDirectory) Apply(ctx context.Context, id string) (SignedLocalPermit, error) {
	if !replica.Digest(id) {
		return SignedLocalPermit{}, ErrDenied
	}
	return d.read(ctx, "apply-"+id+".json")
}
func (d FilePermitDirectory) read(ctx context.Context, name string) (SignedLocalPermit, error) {
	if ctx.Err() != nil || !filepath.IsAbs(d.Root) || filepath.Clean(d.Root) != d.Root || filepath.Base(name) != name {
		return SignedLocalPermit{}, ErrDenied
	}
	root, err := filepath.EvalSymlinks(d.Root)
	if err != nil || root != d.Root {
		return SignedLocalPermit{}, ErrDenied
	}
	st, err := os.Stat(root)
	if err != nil || !st.IsDir() || !ownedByOperator(st) || st.Mode().Perm()&0077 != 0 {
		return SignedLocalPermit{}, ErrDenied
	}
	raw, err := protectedFile(filepath.Join(root, name), 16384)
	if err != nil {
		return SignedLocalPermit{}, ErrDenied
	}
	var v SignedLocalPermit
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&v) != nil {
		return SignedLocalPermit{}, ErrDenied
	}
	var extra any
	if dec.Decode(&extra) != io.EOF {
		return SignedLocalPermit{}, ErrDenied
	}
	canonical, e := json.Marshal(v)
	if e != nil || !bytes.Equal(raw, canonical) {
		return SignedLocalPermit{}, ErrDenied
	}
	return v, nil
}
func protectedFile(path string, max int64) ([]byte, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, ErrDenied
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil || canonical != path {
		return nil, ErrDenied
	}
	parent, err := os.Stat(filepath.Dir(path))
	if err != nil || !parent.IsDir() || !ownedByOperator(parent) || parent.Mode().Perm()&0022 != 0 {
		return nil, ErrDenied
	}
	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() || !ownedByOperator(before) || before.Mode().Perm()&0077 != 0 || before.Size() < 1 || before.Size() > max {
		return nil, ErrDenied
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, ErrDenied
	}
	defer f.Close()
	after, err := f.Stat()
	if err != nil || !os.SameFile(before, after) || !after.Mode().IsRegular() || !ownedByOperator(after) || after.Mode().Perm()&0077 != 0 || after.Size() > max {
		return nil, ErrDenied
	}
	raw, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil || int64(len(raw)) != after.Size() {
		return nil, ErrDenied
	}
	return raw, nil
}

// TrustFile is explicit local owner/operator configuration. It contains only
// identity/pin selectors and protected paths, never a raw private key. The
// core bootstrap does not create or discover these paths automatically. A
// future Gate-first signed provisioning flow installs them after join approval.
type TrustFile struct {
	Workspace             string `json:"workspace"`
	Graph                 string `json:"graph"`
	Node                  string `json:"node"`
	RecoveryFingerprint   string `json:"recoveryFingerprint"`
	Epoch                 uint64 `json:"epoch"`
	GrantPublicPath       string `json:"grantPublicPath"`
	ReceiptPublicPath     string `json:"receiptPublicPath"`
	RemoteApplyPublicPath string `json:"remoteApplyPublicPath,omitempty"`
	RecoveryPrivatePath   string `json:"recoveryPrivatePath"`
	PermitDirectory       string `json:"permitDirectory"`
	LocalPolicyPath       string `json:"localPolicyPath,omitempty"`
	OwnerPolicyPublicPath string `json:"ownerPolicyPublicPath,omitempty"`
	LocalGrantPrivatePath string `json:"localGrantPrivatePath,omitempty"`
	AuthorityStatePath    string `json:"authorityStatePath,omitempty"`
}

func LoadProvisionedResolver(path string) (*ProvisionedResolver, error) {
	raw, err := protectedFile(path, 16384)
	if err != nil {
		return nil, ErrDenied
	}
	var f TrustFile
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&f) != nil {
		return nil, ErrDenied
	}
	var extra any
	if dec.Decode(&extra) != io.EOF {
		return nil, ErrDenied
	}
	if !replica.ValidID(f.Workspace) || !replica.Digest(f.Graph) || !replica.ValidID(f.Node) || !replica.Digest(f.RecoveryFingerprint) || f.Epoch == 0 || f.Epoch > 1<<53-1 || f.GrantPublicPath == f.ReceiptPublicPath || f.RecoveryPrivatePath == f.GrantPublicPath || f.RecoveryPrivatePath == f.ReceiptPublicPath {
		return nil, ErrDenied
	}
	type filePin struct {
		path   string
		limit  int64
		digest [32]byte
	}
	pins := []filePin{{path, 16384, sha256.Sum256(raw)}}
	loadPin := func(path string) (*ecdsa.PublicKey, error) {
		b, e := protectedFile(path, 4096)
		if e != nil {
			return nil, ErrDenied
		}
		pins = append(pins, filePin{path, 4096, sha256.Sum256(b)})
		k, e := x509.ParsePKIXPublicKey(b)
		p, ok := k.(*ecdsa.PublicKey)
		if e != nil || !ok || !validPin(p) {
			return nil, ErrDenied
		}
		return p, nil
	}
	gp, err := loadPin(f.GrantPublicPath)
	if err != nil {
		return nil, err
	}
	rp, err := loadPin(f.ReceiptPublicPath)
	if err != nil || gp.X.Cmp(rp.X) == 0 && gp.Y.Cmp(rp.Y) == 0 {
		return nil, ErrDenied
	}
	var remotePin *ecdsa.PublicKey
	if f.RemoteApplyPublicPath != "" {
		remotePin, err = loadPin(f.RemoteApplyPublicPath)
		if err != nil || samePin(remotePin, gp) || samePin(remotePin, rp) {
			return nil, ErrDenied
		}
	}
	b, err := protectedFile(f.RecoveryPrivatePath, 4096)
	if err != nil {
		return nil, err
	}
	defer clear(b)
	pins = append(pins, filePin{f.RecoveryPrivatePath, 4096, sha256.Sum256(b)})
	private, err := hpke.MLKEM768X25519().NewPrivateKey(b)
	if err != nil || replica.Fingerprint(private.PublicKey().Bytes()) != f.RecoveryFingerprint {
		return nil, ErrDenied
	}
	dir := FilePermitDirectory{Root: f.PermitDirectory}
	root, e := filepath.EvalSymlinks(dir.Root)
	if e != nil || root != dir.Root || !filepath.IsAbs(root) {
		return nil, ErrDenied
	}
	st, e := os.Stat(root)
	if e != nil || !st.IsDir() || !ownedByOperator(st) || st.Mode().Perm()&0077 != 0 {
		return nil, ErrDenied
	}
	checkTrust := func() error {
		for _, pin := range pins {
			current, err := protectedFile(pin.path, pin.limit)
			match := err == nil && sha256.Sum256(current) == pin.digest
			clear(current)
			if !match {
				return ErrDenied
			}
		}
		return nil
	}
	return &ProvisionedResolver{checkTrust: checkTrust, Trust: Trust{Workspace: f.Workspace, Graph: f.Graph, Node: f.Node, RecoveryFingerprint: f.RecoveryFingerprint, Epoch: f.Epoch, GrantPin: gp, ReceiptPin: rp, RemotePin: remotePin, Recovery: private}, Directory: dir}, nil
}
