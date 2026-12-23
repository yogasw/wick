// Core-owned connected-profile local permission authority. No plugin supplies
// local UUIDs, expected labels, owner, or grant state. The signed owner policy
// is bound to this enrolled device and a digest of private approved mappings.
package replication

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/yogasw/wick/internal/connectors"
	"github.com/yogasw/wick/pkg/replica"
)

type LocalRecordPolicy struct {
	Key                      replica.Key                      `json:"key"`
	Local                    connectors.JoinConnectorIdentity `json:"local"`
	InitialLabel             *string                          `json:"initialLabel"`
	InitialUI                bool                             `json:"initialUI"`
	Capture                  bool                             `json:"capture"`
	Apply                    bool                             `json:"apply"`
	PortableDefinitionSHA256 string                           `json:"portableDefinitionSHA256,omitempty"`
	PortableEndpoint         string                           `json:"portableEndpoint,omitempty"`
}
type LocalPolicy struct {
	Workspace           string              `json:"workspace"`
	Graph               string              `json:"graph"`
	Node                string              `json:"node"`
	RecoveryFingerprint string              `json:"recoveryFingerprint"`
	Epoch               uint64              `json:"epoch"`
	Records             []LocalRecordPolicy `json:"records"`
}
type LocalPolicyApproval = replica.MappingOwnerApproval
type SignedLocalPolicy struct {
	Policy    LocalPolicy         `json:"policy"`
	Approval  LocalPolicyApproval `json:"approval"`
	Signature string              `json:"signature"`
}

const localPolicyDomain = "wick/replica-owner-policy/v1\x00"
const authorityStateDomain = "wick/replica-local-authority-state/v1\x00"

type localRecordState struct {
	Key                      replica.Key `json:"key"`
	Label                    *string     `json:"label"`
	UI                       bool        `json:"ui"`
	Revision                 string      `json:"revision"`
	Kind                     string      `json:"kind,omitempty"`
	SettingsDigest           string      `json:"settingsDigest,omitempty"`
	PortableDefinitionSHA256 string      `json:"portableDefinitionSHA256,omitempty"`
	PortableEndpoint         string      `json:"portableEndpoint,omitempty"`
	ImportedDefinitionKind   string      `json:"importedDefinitionKind,omitempty"`
}
type localAuthorityState struct {
	PolicySHA256 string             `json:"policySHA256"`
	Records      []localRecordState `json:"records"`
	// Exact original expectations for already-issued deliveries, allowing a
	// crash after core CAS and before final acknowledgement to retry safely.
	Issued []LocalPermit `json:"issued"`
}
type signedAuthorityState struct {
	State     localAuthorityState `json:"state"`
	Signature string              `json:"signature"`
}
type LocalAuthority struct {
	base        *ProvisionedResolver
	policy      SignedLocalPolicy
	ownerPin    *ecdsa.PublicKey
	signer      *ecdsa.PrivateKey
	statePath   string
	checkPolicy func() error
	mu          sync.Mutex
}

func hashJSON(v any) string {
	b, e := json.Marshal(v)
	if e != nil {
		return ""
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
func signedBytes(domain string, v any) ([]byte, error) {
	b, e := json.Marshal(v)
	if e != nil {
		return nil, ErrDenied
	}
	return append([]byte(domain), b...), nil
}
func signObject(key *ecdsa.PrivateKey, domain string, v any) (string, error) {
	if key == nil || !validPin(&key.PublicKey) {
		return "", ErrDenied
	}
	b, e := signedBytes(domain, v)
	if e != nil {
		return "", e
	}
	h := sha256.Sum256(b)
	r, s, e := ecdsa.Sign(rand.Reader, key, h[:])
	if e != nil {
		return "", ErrDenied
	}
	raw := make([]byte, 64)
	r.FillBytes(raw[:32])
	s.FillBytes(raw[32:])
	return base64.RawURLEncoding.EncodeToString(raw), nil
}
func verifyObject(pin *ecdsa.PublicKey, domain string, v any, sig string) bool {
	if !validPin(pin) {
		return false
	}
	raw, e := base64.RawURLEncoding.Strict().DecodeString(sig)
	if e != nil || len(raw) != 64 || base64.RawURLEncoding.EncodeToString(raw) != sig {
		return false
	}
	b, e := signedBytes(domain, v)
	if e != nil {
		return false
	}
	h := sha256.Sum256(b)
	return ecdsa.Verify(pin, h[:], new(big.Int).SetBytes(raw[:32]), new(big.Int).SetBytes(raw[32:]))
}
func strictCanonical(raw []byte, out any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(out) != nil {
		return ErrDenied
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return ErrDenied
	}
	b, e := json.Marshal(out)
	if e != nil || !bytes.Equal(b, raw) {
		return ErrDenied
	}
	return nil
}
func pinFingerprint(k *ecdsa.PublicKey) string {
	if !validPin(k) {
		return ""
	}
	raw, e := x509.MarshalPKIXPublicKey(k)
	if e != nil {
		return ""
	}
	return replica.Fingerprint(raw)
}
func verifyLocalPolicy(t Trust, p SignedLocalPolicy, owner *ecdsa.PublicKey) error {
	a := p.Approval
	s := p.Policy
	if !validPin(owner) || samePin(owner, t.GrantPin) || samePin(owner, t.ReceiptPin) || samePin(owner, t.RemotePin) || !validPin(t.RemotePin) || a.Workspace != t.Workspace || a.Graph != t.Graph || a.Node != t.Node || a.RecoveryFingerprint != t.RecoveryFingerprint || a.Epoch != t.Epoch || s.Workspace != a.Workspace || s.Graph != a.Graph || s.Node != a.Node || s.RecoveryFingerprint != a.RecoveryFingerprint || s.Epoch != a.Epoch || a.PolicySHA256 != hashJSON(s) || a.GrantFingerprint != pinFingerprint(t.GrantPin) || a.ReceiptFingerprint != pinFingerprint(t.ReceiptPin) || a.RemoteFingerprint != pinFingerprint(t.RemotePin) || len(a.RecordKeys) != len(s.Records) || !verifyObject(owner, localPolicyDomain, a, p.Signature) || len(s.Records) < 1 || len(s.Records) > 1024 {
		return ErrDenied
	}
	seen := map[replica.Key]bool{}
	localIDs := map[string]bool{}
	for i, r := range s.Records {
		if a.RecordKeys[i] != r.Key || !replica.LogicalMetadataKey(r.Key) || seen[r.Key] || (!r.Capture && !r.Apply) {
			return ErrDenied
		}
		seen[r.Key] = true
		if !validPortablePins(r.Key, r.PortableDefinitionSHA256, r.PortableEndpoint) {
			return ErrDenied
		}
		if r.Key.Dataset == "connector" {
			if r.Local.Workspace != s.Workspace || r.Local.StableID != r.Key.ID || r.Local.LocalID == "" || r.Local.Owner == "" || (r.Local.Kind == "" && (r.InitialLabel != nil || !r.Apply)) || (r.Local.Kind != "" && !replica.ValidID(r.Local.Kind)) || localIDs[r.Local.LocalID] || r.InitialUI {
				return ErrDenied
			}
			if r.InitialLabel != nil && !replica.ValidMetadata(r.Key, replica.Metadata{Kind: r.Local.Kind, Label: *r.InitialLabel}) {
				return ErrDenied
			}
			localIDs[r.Local.LocalID] = true
		} else if r.Local != (connectors.JoinConnectorIdentity{}) || r.InitialLabel != nil || (replica.OpaqueLogicalKey(r.Key) && r.InitialUI) {
			return ErrDenied
		}
	}
	for _, r := range s.Records {
		if replica.OpaqueLogicalKey(r.Key) && !seen[replica.Key{Dataset: "connector", ID: r.Key.ID}] {
			return ErrDenied
		}
	}
	return nil
}
func (a *LocalAuthority) current() error {
	if a == nil || a.base == nil || a.signer == nil || !samePin(&a.signer.PublicKey, a.base.Trust.GrantPin) || a.checkPolicy == nil || a.checkPolicy() != nil || a.base.checkTrust == nil || a.base.checkTrust() != nil {
		return ErrDenied
	}
	return verifyLocalPolicy(a.base.Trust, a.policy, a.ownerPin)
}
func (a *LocalAuthority) record(k replica.Key) (LocalRecordPolicy, bool) {
	for _, r := range a.policy.Policy.Records {
		if r.Key == k {
			return r, true
		}
	}
	return LocalRecordPolicy{}, false
}
func (a *LocalAuthority) initialState() localAuthorityState {
	s := localAuthorityState{PolicySHA256: a.policy.Approval.PolicySHA256, Records: []localRecordState{}, Issued: []LocalPermit{}}
	for _, r := range a.policy.Policy.Records {
		s.Records = append(s.Records, localRecordState{Key: r.Key, Label: r.InitialLabel, UI: r.InitialUI, PortableDefinitionSHA256: r.PortableDefinitionSHA256, PortableEndpoint: r.PortableEndpoint})
	}
	return s
}
func (a *LocalAuthority) loadState() (localAuthorityState, error) {
	var signed signedAuthorityState
	marker, e := protectedFile(a.statePath+".initialized", 256)
	if e != nil || string(marker) != a.policy.Approval.PolicySHA256 {
		return localAuthorityState{}, ErrDenied
	}
	raw, e := protectedFile(a.statePath, 8<<20)
	if e != nil || strictCanonical(raw, &signed) != nil || signed.State.PolicySHA256 != a.policy.Approval.PolicySHA256 || !verifyObject(a.base.Trust.GrantPin, authorityStateDomain, signed.State, signed.Signature) || len(signed.State.Records) != len(a.policy.Policy.Records) || len(signed.State.Issued) > 4096 {
		return localAuthorityState{}, ErrDenied
	}
	for i, r := range signed.State.Records {
		policy := a.policy.Policy.Records[i]
		if (r.ImportedDefinitionKind != "" && (!replica.ConnectorDefinitionKey(r.Key) || r.Revision == "" || !replica.ValidID(r.ImportedDefinitionKind))) || !validPortablePins(r.Key, r.PortableDefinitionSHA256, r.PortableEndpoint) || (policy.PortableDefinitionSHA256 != "" && (policy.PortableDefinitionSHA256 != r.PortableDefinitionSHA256 || policy.PortableEndpoint != r.PortableEndpoint)) || r.Key != policy.Key || (r.Revision != "" && !replica.Digest(r.Revision)) ||
			(r.Kind != "" && (policy.Key.Dataset != "connector" || policy.Local.Kind != "" || !replica.ValidID(r.Kind) || r.Label == nil || r.Revision == "")) ||
			(policy.Key.Dataset == "connector" && policy.Local.Kind == "" && ((r.Kind == "") != (r.Label == nil))) || (r.SettingsDigest != "" && (!replica.ConnectorSettingKey(r.Key) || !replica.Digest(r.SettingsDigest) || r.Revision == "")) || (replica.ConnectorSettingKey(r.Key) && r.Revision != "" && r.SettingsDigest == "") {
			return localAuthorityState{}, ErrDenied
		}
	}
	return signed.State, nil
}
func (a *LocalAuthority) saveState(s localAuthorityState, initial bool) error {
	sig, e := signObject(a.signer, authorityStateDomain, s)
	if e != nil {
		return e
	}
	raw, e := json.Marshal(signedAuthorityState{s, sig})
	if e != nil || len(raw) > 8<<20 {
		return ErrDenied
	}
	if initial {
		if _, e = os.Lstat(a.statePath); !errors.Is(e, os.ErrNotExist) {
			return ErrDenied
		}
	} else if _, e = protectedFile(a.statePath, 8<<20); e != nil {
		return ErrDenied
	}
	dir := filepath.Dir(a.statePath)
	st, e := os.Stat(dir)
	if e != nil || !st.IsDir() || !ownedByOperator(st) || st.Mode().Perm()&0077 != 0 {
		return ErrDenied
	}
	f, e := os.CreateTemp(dir, ".replica-state-")
	if e != nil {
		return ErrDenied
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if e = f.Chmod(0600); e != nil {
		return ErrDenied
	}
	if _, e = f.Write(raw); e != nil || f.Sync() != nil || f.Close() != nil {
		return ErrDenied
	}
	if initial {
		// No-clobber creation is essential; missing state cannot be silently reset.
		if e = os.Link(f.Name(), a.statePath); e != nil {
			return ErrDenied
		}
	} else if e = os.Rename(f.Name(), a.statePath); e != nil {
		return ErrDenied
	}
	parent, e := os.Open(dir)
	if e != nil {
		return ErrDenied
	}
	defer parent.Close()
	return parent.Sync()
}

// Initialize is one-time explicit provisioning. Startup never recreates a
// removed journal, which could otherwise resurrect stale expected values.
func (a *LocalAuthority) Initialize() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.current() != nil {
		return ErrDenied
	}
	// Marker is installed first with O_EXCL. Any interruption or removed
	// state must fail closed and be restored by reviewed recovery.
	marker := a.statePath + ".initialized"
	if _, e := os.Lstat(a.statePath); !errors.Is(e, os.ErrNotExist) {
		return ErrDenied
	}
	dir := filepath.Dir(marker)
	st, e := os.Stat(dir)
	if e != nil || !st.IsDir() || !ownedByOperator(st) || st.Mode().Perm()&0077 != 0 {
		return ErrDenied
	}
	f, e := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return ErrDenied
	}
	_, e = f.WriteString(a.policy.Approval.PolicySHA256)
	if e != nil || f.Sync() != nil || f.Close() != nil {
		return ErrDenied
	}
	return a.saveState(a.initialState(), true)
}
func (a *LocalAuthority) ResolveCapture(ctx context.Context, k replica.Key) (CaptureGrant, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if ctx.Err() != nil || a.current() != nil {
		return CaptureGrant{}, ErrDenied
	}
	r, ok := a.record(k)
	if !ok || !r.Capture {
		return CaptureGrant{}, ErrDenied
	}
	state, e := a.loadState()
	if e != nil {
		return CaptureGrant{}, e
	}
	if k.Dataset == "connector" && r.Local.Kind == "" {
		for _, record := range state.Records {
			if record.Key == k {
				r.Local.Kind = record.Kind
			}
		}
		if r.Local.Kind == "" {
			return CaptureGrant{}, errAwaitingInitial
		}
	}
	t := a.base.Trust
	return CaptureGrant{Workspace: t.Workspace, Node: t.Node, Key: k, Local: r.Local}, nil
}

// prepare obtains exact local CAS expectations from the last durable core
// acknowledgement, never from current plugin input or an arbitrary live edit.
func (a *LocalAuthority) prepare(ctx context.Context, d replica.LogicalDelivery) (LocalPermit, error) {
	if ctx.Err() != nil || a.current() != nil {
		return LocalPermit{}, ErrDenied
	}
	t := a.base.Trust
	recipient := replica.Recipient{Node: t.Node, RecoveryFingerprint: t.RecoveryFingerprint, GrantEpoch: t.Epoch}
	r, ok := a.record(d.Revision.Key)
	if !ok || !r.Apply || d.Revision.Deleted || replica.VerifyLogicalDelivery(d, t.Graph, t.Workspace, recipient, t.ReceiptPin) != nil {
		return LocalPermit{}, ErrDenied
	}
	s, e := a.loadState()
	if e != nil {
		return LocalPermit{}, e
	}
	if replica.ConnectorDefinitionKey(r.Key) {
		local, _, _, err := a.definitionIdentity(s, r.Key)
		if err != nil {
			return LocalPermit{}, err
		}
		r.Local = local
	}
	if replica.ConnectorSettingKey(r.Key) {
		local, _, _, err := a.settingIdentity(s, r.Key)
		if err != nil {
			return LocalPermit{}, err
		}
		r.Local = local
	}
	now := a.base.now().UnixMilli()
	for i, p := range s.Issued {
		if p.RevisionID != d.RevisionID {
			continue
		}
		identity := p.Local
		if r.Local.Kind == "" {
			identity.Kind = ""
		}
		if p.ReceiptSHA256 != receiptFingerprint(d) || p.Key != r.Key || identity != r.Local {
			return LocalPermit{}, ErrDenied
		}
		// A previously issued head cannot resurrect old expectations after
		// another core revision has been acknowledged.
		current := false
		for _, state := range s.Records {
			if state.Key == p.Key && (state.Revision == p.PreviousRevision || state.Revision == p.RevisionID) {
				current = true
			}
		}
		if !current {
			return LocalPermit{}, ErrConflict
		}
		if p.ExpiresAt > now {
			return p, nil
		}
		p.IssuedAt = now
		p.ExpiresAt = now + 30_000
		s.Issued[i] = p
		if e = a.saveState(s, false); e != nil {
			return LocalPermit{}, e
		}
		return p, nil
	}
	for _, state := range s.Records {
		if state.Key != r.Key {
			continue
		}
		if r.Local.Kind == "" && r.Key.Dataset == "connector" {
			r.Local.Kind = state.Kind
			if r.Local.Kind == "" && (state.Label != nil || d.Revision.Actor == t.Node) {
				return LocalPermit{}, ErrDenied
			}
		}
		p := LocalPermit{Action: "apply", Workspace: t.Workspace, Graph: t.Graph, Node: t.Node, RecipientFingerprint: t.RecoveryFingerprint, Epoch: t.Epoch, Key: r.Key, SourceNode: d.Revision.Actor, RevisionID: d.RevisionID, ReceiptSHA256: receiptFingerprint(d), Local: r.Local, ExpectedLabel: state.Label, ExpectedUI: state.UI, ExpectedSettingsDigest: state.SettingsDigest, PreviousRevision: state.Revision, IssuedAt: now, ExpiresAt: now + 30_000}
		if len(s.Issued) >= 4096 {
			return LocalPermit{}, ErrDenied
		}
		s.Issued = append(s.Issued, p)
		if e = a.saveState(s, false); e != nil {
			return LocalPermit{}, e
		}
		return p, nil
	}
	return LocalPermit{}, ErrDenied
}
func (a *LocalAuthority) ResolveApply(ctx context.Context, d replica.LogicalDelivery, remote []byte) (ApplyGrant, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	p, e := a.prepare(ctx, d)
	if e != nil {
		return ApplyGrant{}, e
	}
	if a.base.verifyRemoteApply(remote, p) != nil {
		return ApplyGrant{}, ErrDenied
	}
	t := a.base.Trust
	return ApplyGrant{Workspace: t.Workspace, Graph: t.Graph, Recipient: replica.Recipient{Node: t.Node, RecoveryFingerprint: t.RecoveryFingerprint, GrantEpoch: t.Epoch}, Local: p.Local, Key: p.Key, RevisionID: p.RevisionID, ReceiptPin: t.ReceiptPin, Recovery: t.Recovery, ExpectedLabel: p.ExpectedLabel, PreviousRevision: p.PreviousRevision, ExpectedUI: p.ExpectedUI, ExpectedSettingsDigest: p.ExpectedSettingsDigest, CausalReady: true, AllowInitialKind: p.Key.Dataset == "connector" && p.Local.Kind == "" && p.ExpectedLabel == nil, ExpiresAt: time.UnixMilli(p.ExpiresAt)}, nil
}

// Complete is invoked only after the core adapter has atomically acknowledged
// the exact change. If this fails, the journal retains the original expected
// state, and retry uses the idempotent core receipt rather than recapturing.
func (a *LocalAuthority) Complete(ctx context.Context, d replica.LogicalDelivery, m replica.Metadata) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if ctx.Err() != nil || a.current() != nil || !replica.ValidMetadata(d.Revision.Key, m) {
		return ErrDenied
	}
	s, e := a.loadState()
	if e != nil {
		return e
	}
	var p *LocalPermit
	for i := range s.Issued {
		if s.Issued[i].RevisionID == d.RevisionID {
			p = &s.Issued[i]
			break
		}
	}
	if p == nil || p.ReceiptSHA256 != receiptFingerprint(d) {
		return ErrDenied
	}
	for i, state := range s.Records {
		if state.Key != p.Key {
			continue
		}
		if state.Revision == d.RevisionID {
			return nil
		}
		// A duplicate older receipt must never move the expectation backward.
		if !equalLabel(state.Label, p.ExpectedLabel) || state.UI != p.ExpectedUI || state.Revision != p.PreviousRevision {
			return ErrConflict
		}
		state.Revision = d.RevisionID
		if p.Key.Dataset == "connector" {
			if p.Local.Kind != "" && p.Local.Kind != m.Kind || state.Kind != "" && state.Kind != m.Kind {
				return ErrConflict
			}
			if r, ok := a.record(p.Key); ok && r.Local.Kind == "" {
				state.Kind = m.Kind
			}
			label := m.Label
			state.Label = &label
		} else {
			state.UI = *m.ConfigGroupsCollapsed
		}
		s.Records[i] = state
		return a.saveState(s, false)
	}
	return ErrDenied
}
func equalLabel(a, b *string) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}

// PrepareCommitment exports only an independently core-signed commitment to
// its durable private CAS state. Receipt and current approved mapping are
// verified before signing. Neither plaintext metadata nor local IDs leave
// core. The remote issuer must verify the enrolled local grant public pin.
func (a *LocalAuthority) PrepareCommitment(ctx context.Context, d replica.LogicalDelivery) (replica.MappingAttestation, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	p, e := a.prepare(ctx, d)
	if e != nil {
		return replica.MappingAttestation{}, e
	}
	c := replica.MappingCommitmentClaims{Workspace: p.Workspace, Graph: p.Graph, Node: p.Node, RecipientFingerprint: p.RecipientFingerprint, Epoch: p.Epoch, Key: p.Key, SourceNode: p.SourceNode, RevisionID: p.RevisionID, ReceiptSHA256: p.ReceiptSHA256, MappingDigest: MappingCommitment(p), IssuedAt: p.IssuedAt, ExpiresAt: p.ExpiresAt}
	sig, e := signObject(a.signer, replica.MappingAttestationDomain, c)
	if e != nil {
		return replica.MappingAttestation{}, e
	}
	return replica.MappingAttestation{Claims: c, Signature: sig}, nil
}

// LoadCoreResolver chooses the connected core-owned authority only when all
// explicit protected provisioning inputs are present. An incomplete connected
// profile is an error, not a fallback to per-file offline permits.
func LoadCoreResolver(trustPath string) (Resolver, error) {
	base, e := LoadProvisionedResolver(trustPath)
	if e != nil {
		return nil, e
	}
	raw, e := protectedFile(trustPath, 16384)
	if e != nil {
		return nil, e
	}
	var f TrustFile
	if json.Unmarshal(raw, &f) != nil {
		return nil, ErrDenied
	}
	if f.LocalPolicyPath == "" && f.OwnerPolicyPublicPath == "" && f.LocalGrantPrivatePath == "" && f.AuthorityStatePath == "" {
		return base, nil
	}
	a, e := loadLocalAuthority(base, f)
	if e != nil {
		return nil, e
	}
	if _, e = a.loadState(); e != nil {
		return nil, ErrDenied
	}
	return a, nil
}

// InitializeCoreAuthority is intentionally separate from boot. The explicit
// installer must have already obtained owner-approved signed policy and key
// pins; it cannot invent scope or reset an existing/missing journal at boot.
func InitializeCoreAuthority(trustPath string) error {
	base, e := LoadProvisionedResolver(trustPath)
	if e != nil {
		return e
	}
	raw, e := protectedFile(trustPath, 16384)
	if e != nil {
		return e
	}
	var f TrustFile
	if json.Unmarshal(raw, &f) != nil {
		return ErrDenied
	}
	a, e := loadLocalAuthority(base, f)
	if e != nil {
		return e
	}
	return a.Initialize()
}
func loadLocalAuthority(base *ProvisionedResolver, f TrustFile) (*LocalAuthority, error) {
	if base == nil || base.Trust.RemotePin == nil || f.LocalPolicyPath == "" || f.OwnerPolicyPublicPath == "" || f.LocalGrantPrivatePath == "" || f.AuthorityStatePath == "" || !filepath.IsAbs(f.AuthorityStatePath) || filepath.Clean(f.AuthorityStatePath) != f.AuthorityStatePath {
		return nil, ErrDenied
	}
	// Disallow aliasing private journal, policy, key or trust artifacts.
	paths := []string{f.GrantPublicPath, f.ReceiptPublicPath, f.RemoteApplyPublicPath, f.RecoveryPrivatePath, f.LocalPolicyPath, f.OwnerPolicyPublicPath, f.LocalGrantPrivatePath, f.AuthorityStatePath}
	seen := map[string]bool{}
	for _, p := range paths {
		if !filepath.IsAbs(p) || filepath.Clean(p) != p || seen[p] {
			return nil, ErrDenied
		}
		seen[p] = true
	}
	type pin struct {
		path   string
		limit  int64
		digest [32]byte
	}
	pins := []pin{}
	read := func(p string, max int64) ([]byte, error) {
		b, e := protectedFile(p, max)
		if e != nil {
			return nil, e
		}
		pins = append(pins, pin{p, max, sha256.Sum256(b)})
		return b, nil
	}
	raw, e := read(f.LocalPolicyPath, 2<<20)
	if e != nil {
		return nil, e
	}
	var policy SignedLocalPolicy
	if strictCanonical(raw, &policy) != nil {
		return nil, ErrDenied
	}
	raw, e = read(f.OwnerPolicyPublicPath, 4096)
	if e != nil {
		return nil, e
	}
	k, e := x509.ParsePKIXPublicKey(raw)
	owner, ok := k.(*ecdsa.PublicKey)
	if e != nil || !ok {
		return nil, ErrDenied
	}
	raw, e = read(f.LocalGrantPrivatePath, 4096)
	if e != nil {
		return nil, e
	}
	defer clear(raw)
	k, e = x509.ParsePKCS8PrivateKey(raw)
	signer, ok := k.(*ecdsa.PrivateKey)
	if e != nil || !ok || !samePin(&signer.PublicKey, base.Trust.GrantPin) {
		return nil, ErrDenied
	}
	check := func() error {
		for _, p := range pins {
			b, e := protectedFile(p.path, p.limit)
			ok := e == nil && sha256.Sum256(b) == p.digest
			clear(b)
			if !ok {
				return ErrDenied
			}
		}
		return nil
	}
	a := &LocalAuthority{base: base, policy: policy, ownerPin: owner, signer: signer, statePath: f.AuthorityStatePath, checkPolicy: check}
	if a.current() != nil {
		return nil, ErrDenied
	}
	return a, nil
}
