package replication

import (
	"context"
	"reflect"

	"github.com/yogasw/wick/pkg/replica"
)

// AttestMatch verifies current local core data against the durable applied
// state for every approved stable record. The result contains no plaintext
// settings, local identities, or secret comparison hashes. Missing,
// unsupported, edited or conflicted records produce no verified head.
func (s *MetadataService) AttestMatch(ctx context.Context, cohort replica.SignedCohort) (replica.MatchEvidence, error) {
	if s == nil || ctx.Err() != nil {
		return replica.MatchEvidence{}, ErrDenied
	}
	a, ok := s.Resolve.(*LocalAuthority)
	if !ok {
		return replica.MatchEvidence{}, ErrDenied
	}
	s.applyMu.Lock()
	defer s.applyMu.Unlock()
	p, e := a.settingsProposal()
	if e != nil {
		return replica.MatchEvidence{}, e
	}
	t := a.base.Trust
	if _, e = replica.VerifyCohort(cohort, p, t.RemotePin, s.now()); e != nil {
		return replica.MatchEvidence{}, ErrDenied
	}
	load := func() (localAuthorityState, error) {
		a.mu.Lock()
		defer a.mu.Unlock()
		if ctx.Err() != nil || a.current() != nil {
			return localAuthorityState{}, ErrDenied
		}
		return a.loadState()
	}
	state, e := load()
	if e != nil {
		return replica.MatchEvidence{}, e
	}
	check := func(c context.Context) error {
		if c.Err() != nil {
			return ErrDenied
		}
		current, e := load()
		if e != nil || !reflect.DeepEqual(state, current) {
			return ErrDenied
		}
		_, e = replica.VerifyCohort(cohort, p, t.RemotePin, s.now())
		return e
	}
	claims := replica.MatchClaims{Workspace: t.Workspace, GraphID: t.Graph, Epoch: t.Epoch, MappingDigest: replica.MatchScopeDigest(cohort.Claims), Node: t.Node, At: s.now().UnixMilli(), Heads: []replica.MatchHead{}}
	if !replica.Digest(claims.MappingDigest) {
		return replica.MatchEvidence{}, ErrDenied
	}
	records := map[replica.Key]localRecordState{}
	for _, r := range state.Records {
		records[r.Key] = r
	}
	for _, k := range cohort.Claims.Records {
		if e = check(ctx); e != nil {
			return replica.MatchEvidence{}, e
		}
		r, exists := records[k]
		if !exists || !replica.Digest(r.Revision) {
			continue
		}
		match := false
		switch k.Dataset {
		case "connector":
			m, e := s.Capture(ctx, replica.CaptureRequest{Key: k})
			kind := r.Kind
			if record, ok := a.record(k); ok && kind == "" {
				kind = record.Local.Kind
			}
			match = e == nil && r.Label != nil && m.Metadata.Label == *r.Label && m.Metadata.Kind == kind
		case "shared-setting":
			m, e := s.Capture(ctx, replica.CaptureRequest{Key: k})
			match = e == nil && m.Metadata.ConfigGroupsCollapsed != nil && *m.Metadata.ConfigGroupsCollapsed == r.UI
		case "connector-setting":
			if s.Configs == nil || !replica.Digest(r.SettingsDigest) {
				continue
			}
			local, _, _, e := a.settingsContext(ctx, k)
			if e != nil {
				continue
			}
			value, e := s.Configs.CaptureReplicaConnector(ctx, coreConfigIdentity(local), check)
			match = e == nil && a.settingsDigest(k, value) == r.SettingsDigest
		case "connector-definition":
			if s.Custom == nil || !replica.Digest(r.PortableDefinitionSHA256) {
				continue
			}
			local, _, _, e := a.definitionContext(ctx, k)
			if e != nil {
				continue
			}
			if local.Kind == "" {
				local.Kind = r.ImportedDefinitionKind
			}
			value, e := s.Custom.CaptureReplicaDefinition(ctx, local.Kind, local.LocalID, local.Owner)
			match = e == nil && replica.DefinitionDigest(value) == r.PortableDefinitionSHA256
		}
		if match {
			claims.Heads = append(claims.Heads, replica.MatchHead{Key: k, Revision: r.Revision, Commitment: replica.MatchRevisionCommitment(r.Revision)})
		}
	}
	if e = check(ctx); e != nil {
		return replica.MatchEvidence{}, e
	}
	signature, e := signObject(a.signer, replica.MatchDomain, claims)
	if e != nil {
		return replica.MatchEvidence{}, e
	}
	return replica.MatchEvidence{MatchClaims: claims, Signature: signature}, nil
}
func (d *DeferredMetadataService) AttestMatch(ctx context.Context, c replica.SignedCohort) (replica.MatchEvidence, error) {
	s, e := d.get(ctx)
	if e != nil {
		return replica.MatchEvidence{}, e
	}
	return s.AttestMatch(ctx, c)
}
