package replication

import (
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/json"
	"path/filepath"
	"sync"

	"github.com/yogasw/wick/internal/configs"
	"github.com/yogasw/wick/internal/connectors"
	"github.com/yogasw/wick/internal/connectors/custom"
	"github.com/yogasw/wick/pkg/replica"
)

// DeferredMetadataService is installed only by explicit core trust-path
// configuration. If owner approval has not yet arrived, every call denies.
// The first request after the approved installer completes activates the
// exact pinned resolver without a core restart or permission change.
type DeferredMetadataService struct {
	TrustPath  string
	Connectors *connectors.Service
	Custom     *custom.Service
	Configs    *configs.Service
	mu         sync.Mutex
	service    *MetadataService
}

func (d *DeferredMetadataService) get(ctx context.Context) (*MetadataService, error) {
	if d == nil || d.TrustPath == "" || d.Connectors == nil || d.Configs == nil {
		return nil, ErrDenied
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.service != nil {
		return d.service, nil
	}
	r, e := LoadCoreResolver(d.TrustPath)
	if e != nil {
		return nil, ErrDenied
	}
	if e = d.Configs.PrepareReplicaUI(ctx, func(context.Context) error { return nil }); e != nil {
		return nil, ErrDenied
	}
	if a, ok := r.(*LocalAuthority); ok {
		for _, record := range a.policy.Policy.Records {
			if replica.ConnectorSettingKey(record.Key) {
				if e = d.Configs.PrepareReplicaConnector(ctx, func(context.Context) error { return a.current() }); e != nil {
					return nil, e
				}
				break
			}
		}
	}
	d.service = &MetadataService{Connectors: d.Connectors, Custom: d.Custom, Configs: d.Configs, Resolve: r}
	return d.service, nil
}
func (d *DeferredMetadataService) Capture(ctx context.Context, q replica.CaptureRequest) (replica.CaptureResult, error) {
	s, e := d.get(ctx)
	if e != nil {
		return replica.CaptureResult{}, e
	}
	return s.Capture(ctx, q)
}
func (d *DeferredMetadataService) Apply(ctx context.Context, q replica.ApplyRequest) (replica.ApplyResult, error) {
	s, e := d.get(ctx)
	if e != nil {
		return replica.ApplyResult{}, e
	}
	return s.Apply(ctx, q)
}
func (d *DeferredMetadataService) PrepareCommitment(ctx context.Context, q replica.LogicalDelivery) (replica.MappingAttestation, error) {
	s, e := d.get(ctx)
	if e != nil {
		return replica.MappingAttestation{}, e
	}
	return s.PrepareCommitment(ctx, q)
}

// The default core trust location, protected bootstrap, and explicit Host
// scopes are the only setup path. No plugin-supplied paths are accepted.
func (d *DeferredMetadataService) catalogSetup() (TrustFile, string, string, string, error) {
	if d == nil || d.TrustPath == "" || d.Connectors == nil {
		return TrustFile{}, "", "", "", ErrDenied
	}
	f, e := readTrustFile(d.TrustPath)
	if e != nil || f.OwnerPolicyPublicPath == "" || f.RemoteApplyPublicPath == "" || f.LocalGrantPrivatePath == "" || f.LocalPolicyPath == "" || f.AuthorityStatePath == "" || !filepath.IsAbs(f.PermitDirectory) {
		return TrustFile{}, "", "", "", ErrDenied
	}
	draft, proposal, approval := filepath.Join(f.PermitDirectory, "automatic-draft.json"), filepath.Join(f.PermitDirectory, "automatic-proposal.json"), filepath.Join(f.PermitDirectory, "automatic-approval.json")
	if !distinctSetupPaths(d.TrustPath, draft, proposal, approval, f.LocalPolicyPath, f.LocalGrantPrivatePath, f.GrantPublicPath, f.ReceiptPublicPath, f.RemoteApplyPublicPath, f.OwnerPolicyPublicPath, f.RecoveryPrivatePath, f.AuthorityStatePath) {
		return TrustFile{}, "", "", "", ErrDenied
	}
	return f, draft, proposal, approval, nil
}
func (d *DeferredMetadataService) ConnectorCatalog(ctx context.Context) (replica.ConnectorCatalog, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	f, _, _, _, e := d.catalogSetup()
	if e != nil {
		return replica.ConnectorCatalog{}, e
	}
	s := MetadataService{Connectors: d.Connectors, Custom: d.Custom, Configs: d.Configs}
	c, e := s.privateCatalog(ctx, f, func(c context.Context) error { return c.Err() })
	return c.Public, e
}
func (d *DeferredMetadataService) PrepareConnectorDraft(ctx context.Context, q replica.ConnectorDraftRequest) (replica.MappingOwnerProposal, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	f, draft, proposal, _, e := d.catalogSetup()
	if e != nil {
		return replica.MappingOwnerProposal{}, e
	}
	// An interrupted retry must use the exact committed proposal, not silently
	// regenerate a mapping after local edits. The Gate checks the exact union.
	if raw, err := protectedFile(proposal, 65536); err == nil {
		var p replica.MappingOwnerProposal
		if strictCanonical(raw, &p) != nil || hashJSON(p.Approval.RecordKeys) != hashJSON(q.Union) || p.Approval.Node != f.Node {
			return p, ErrDenied
		}
		return p, nil
	}
	s := MetadataService{Connectors: d.Connectors, Custom: d.Custom, Configs: d.Configs}
	p, e := s.buildConnectorDraft(ctx, f, q.Union, q.Catalog, func(c context.Context) error { return c.Err() })
	if e != nil {
		return replica.MappingOwnerProposal{}, e
	}
	raw, e := json.Marshal(p)
	if e != nil || writeProtectedNew(draft, raw) != nil {
		return replica.MappingOwnerProposal{}, ErrDenied
	}
	if e = PrepareCoreProposal(d.TrustPath, draft, proposal); e != nil {
		return replica.MappingOwnerProposal{}, e
	}
	raw, e = protectedFile(proposal, 65536)
	var out replica.MappingOwnerProposal
	if e != nil || strictCanonical(raw, &out) != nil {
		return out, ErrDenied
	}
	return out, nil
}
func (d *DeferredMetadataService) CompleteConnectorDraft(ctx context.Context, a replica.SignedMappingApproval) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, draft, _, approval, e := d.catalogSetup()
	if e != nil || ctx.Err() != nil {
		return ErrDenied
	}
	// Verify against the independently pinned local draft BEFORE retaining a
	// response, so a forged response cannot block subsequent valid approval.
	f, e := readTrustFile(d.TrustPath)
	if e != nil {
		return e
	}
	base, e := LoadProvisionedResolver(d.TrustPath)
	if e != nil {
		return e
	}
	_, proposal, e := localProposal(f, base, draft)
	if e != nil {
		return e
	}
	raw, e := protectedFile(f.OwnerPolicyPublicPath, 4096)
	if e != nil {
		return e
	}
	pub, e := x509.ParsePKIXPublicKey(raw)
	owner, ok := pub.(*ecdsa.PublicKey)
	if e != nil || !ok || replica.VerifyMappingApproval(a, proposal, owner) != nil {
		return ErrDenied
	}
	raw, e = json.Marshal(a)
	if e != nil || writeProtectedNew(approval, raw) != nil {
		return ErrDenied
	}
	return CompleteCoreProposal(d.TrustPath, draft, approval)
}

func (d *DeferredMetadataService) SealSettings(ctx context.Context, q replica.SealSettingsRequest) (replica.SealSettingsResult, error) {
	s, e := d.get(ctx)
	if e != nil {
		return replica.SealSettingsResult{}, e
	}
	return s.SealSettings(ctx, q)
}
