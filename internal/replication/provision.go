// Actual two-phase connected-profile installer. Only public commitments are
// sent over proof-v1, and the owner-signed response is independently verified
// in core before local trust is activated. No private mapping values leave.
package replication

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/yogasw/wick/pkg/replica"
)

func readTrustFile(path string) (TrustFile, error) {
	raw, e := protectedFile(path, 16384)
	if e != nil {
		return TrustFile{}, e
	}
	var f TrustFile
	if strictCanonical(raw, &f) != nil {
		return TrustFile{}, ErrDenied
	}
	return f, nil
}

// Protected, canonical, non-replacing creation. An interrupted generation
// never replaces existing custody or rewrites a different policy/proposal.
func writeProtectedNew(path string, raw []byte) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || len(raw) == 0 {
		return ErrDenied
	}
	parent := filepath.Dir(path)
	canonical, e := filepath.EvalSymlinks(parent)
	if e != nil || canonical != parent {
		return ErrDenied
	}
	st, e := os.Stat(parent)
	if e != nil || !st.IsDir() || !ownedByOperator(st) || st.Mode().Perm()&0077 != 0 {
		return ErrDenied
	}
	if old, e := protectedFile(path, int64(len(raw))); e == nil {
		equal := bytes.Equal(old, raw)
		clear(old)
		if equal {
			return nil
		}
		return ErrDenied
	} else if _, e = os.Lstat(path); !errors.Is(e, os.ErrNotExist) {
		return ErrDenied
	}
	f, e := os.CreateTemp(parent, ".wick-replica-")
	if e != nil {
		return ErrDenied
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if f.Chmod(0600) != nil {
		return ErrDenied
	}
	n, e := f.Write(raw)
	if e != nil || n != len(raw) || f.Sync() != nil || f.Close() != nil {
		return ErrDenied
	}
	if os.Link(f.Name(), path) != nil {
		return ErrDenied
	}
	dir, e := os.Open(parent)
	if e != nil {
		return ErrDenied
	}
	defer dir.Close()
	return dir.Sync()
}
func ensureGrantKey(f TrustFile) error {
	if f.LocalGrantPrivatePath == "" || f.GrantPublicPath == "" || f.LocalGrantPrivatePath == f.GrantPublicPath {
		return ErrDenied
	}
	raw, e := protectedFile(f.LocalGrantPrivatePath, 4096)
	if e != nil {
		if _, e = os.Lstat(f.LocalGrantPrivatePath); !errors.Is(e, os.ErrNotExist) {
			return ErrDenied
		}
		if _, e = os.Lstat(f.GrantPublicPath); !errors.Is(e, os.ErrNotExist) {
			return ErrDenied
		}
		p, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if e != nil {
			return ErrDenied
		}
		raw, e = x509.MarshalPKCS8PrivateKey(p)
		if e != nil {
			return ErrDenied
		}
		if e = writeProtectedNew(f.LocalGrantPrivatePath, raw); e != nil {
			clear(raw)
			return e
		}
	}
	defer clear(raw)
	key, e := x509.ParsePKCS8PrivateKey(raw)
	p, ok := key.(*ecdsa.PrivateKey)
	if e != nil || !ok || !validPin(&p.PublicKey) {
		return ErrDenied
	}
	pub, e := x509.MarshalPKIXPublicKey(&p.PublicKey)
	if e != nil {
		return ErrDenied
	}
	return writeProtectedNew(f.GrantPublicPath, pub)
}
func localProposal(f TrustFile, base *ProvisionedResolver, draftPath string) (LocalPolicy, replica.MappingOwnerProposal, error) {
	var policy LocalPolicy
	raw, e := protectedFile(draftPath, 2<<20)
	if e != nil || strictCanonical(raw, &policy) != nil {
		return policy, replica.MappingOwnerProposal{}, ErrDenied
	}
	t := base.Trust
	if t.RemotePin == nil || policy.Workspace != t.Workspace || policy.Graph != t.Graph || policy.Node != t.Node || policy.RecoveryFingerprint != t.RecoveryFingerprint || policy.Epoch != t.Epoch || len(policy.Records) < 1 || len(policy.Records) > 1024 {
		return policy, replica.MappingOwnerProposal{}, ErrDenied
	}
	keys := make([]replica.Key, 0, len(policy.Records))
	seen := map[replica.Key]bool{}
	for _, r := range policy.Records {
		if !replica.LogicalMetadataKey(r.Key) || seen[r.Key] || (!r.Capture && !r.Apply) {
			return policy, replica.MappingOwnerProposal{}, ErrDenied
		}
		seen[r.Key] = true
		keys = append(keys, r.Key)
	}
	a := replica.MappingOwnerApproval{Workspace: t.Workspace, Graph: t.Graph, Node: t.Node, RecoveryFingerprint: t.RecoveryFingerprint, Epoch: t.Epoch, PolicySHA256: hashJSON(policy), GrantFingerprint: pinFingerprint(t.GrantPin), ReceiptFingerprint: pinFingerprint(t.ReceiptPin), RemoteFingerprint: pinFingerprint(t.RemotePin), RecordKeys: keys}
	pub, e := protectedFile(f.GrantPublicPath, 4096)
	if e != nil {
		return policy, replica.MappingOwnerProposal{}, e
	}
	return policy, replica.MappingOwnerProposal{Approval: a, GrantPublicDER: base64.RawURLEncoding.EncodeToString(pub), RecoveryPublic: base64.RawURLEncoding.EncodeToString(t.Recovery.PublicKey().Bytes())}, nil
}
func distinctSetupPaths(paths ...string) bool {
	seen := map[string]bool{}
	for _, p := range paths {
		if !filepath.IsAbs(p) || filepath.Clean(p) != p || seen[p] {
			return false
		}
		seen[p] = true
	}
	return true
}

// PrepareCoreProposal creates local grant custody once and writes only the
// public proposal. The draft must come from the trusted local setup agent or
// owner-reviewed core selection, not a network request.
func PrepareCoreProposal(trustPath, draftPath, proposalPath string) error {
	f, e := readTrustFile(trustPath)
	if e != nil {
		return e
	}
	if !distinctSetupPaths(trustPath, draftPath, proposalPath, f.LocalPolicyPath, f.LocalGrantPrivatePath, f.GrantPublicPath, f.ReceiptPublicPath, f.RemoteApplyPublicPath, f.OwnerPolicyPublicPath, f.RecoveryPrivatePath, f.AuthorityStatePath) {
		return ErrDenied
	}
	if e = ensureGrantKey(f); e != nil {
		return e
	}
	b, e := LoadProvisionedResolver(trustPath)
	if e != nil {
		return e
	}
	_, p, e := localProposal(f, b, draftPath)
	if e != nil {
		return e
	}
	raw, e := json.Marshal(p)
	if e != nil {
		return ErrDenied
	}
	return writeProtectedNew(proposalPath, raw)
}

// CompleteCoreProposal checks the exact approved public response, trusted
// owner pin, and unchanged private draft. Safe retries return existing
// valid authority; missing initialized state is never reset.
func CompleteCoreProposal(trustPath, draftPath, approvalPath string) error {
	f, e := readTrustFile(trustPath)
	if e != nil {
		return e
	}
	if !distinctSetupPaths(trustPath, draftPath, approvalPath, f.LocalPolicyPath, f.LocalGrantPrivatePath, f.GrantPublicPath, f.ReceiptPublicPath, f.RemoteApplyPublicPath, f.OwnerPolicyPublicPath, f.RecoveryPrivatePath, f.AuthorityStatePath) {
		return ErrDenied
	}
	b, e := LoadProvisionedResolver(trustPath)
	if e != nil {
		return e
	}
	policy, expected, e := localProposal(f, b, draftPath)
	if e != nil {
		return e
	}
	raw, e := protectedFile(approvalPath, 65536)
	if e != nil {
		return e
	}
	var approved replica.SignedMappingApproval
	if strictCanonical(raw, &approved) != nil || hashJSON(approved.Approval) != hashJSON(expected.Approval) || approved.GrantPublicDER != expected.GrantPublicDER || approved.RecoveryPublic != expected.RecoveryPublic {
		return ErrDenied
	}
	raw, e = protectedFile(f.OwnerPolicyPublicPath, 4096)
	if e != nil {
		return e
	}
	pub, e := x509.ParsePKIXPublicKey(raw)
	owner, ok := pub.(*ecdsa.PublicKey)
	if e != nil || !ok {
		return ErrDenied
	}
	signed := SignedLocalPolicy{Policy: policy, Approval: approved.Approval, Signature: approved.Signature}
	if verifyLocalPolicy(b.Trust, signed, owner) != nil {
		return ErrDenied
	}
	raw, e = json.Marshal(signed)
	if e != nil {
		return ErrDenied
	}
	if e = writeProtectedNew(f.LocalPolicyPath, raw); e != nil {
		return e
	}
	if _, e = LoadCoreResolver(trustPath); e == nil {
		return nil
	}
	return InitializeCoreAuthority(trustPath)
}
