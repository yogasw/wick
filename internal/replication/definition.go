package replication

import (
	"context"

	"github.com/yogasw/wick/internal/connectors"
	"github.com/yogasw/wick/pkg/replica"
)

func (a *LocalAuthority) definitionIdentity(s localAuthorityState, k replica.Key) (connectors.JoinConnectorIdentity, bool, localRecordState, error) {
	if !replica.ConnectorDefinitionKey(k) {
		return connectors.JoinConnectorIdentity{}, false, localRecordState{}, ErrDenied
	}
	p, ok := a.record(k)
	if !ok || (!p.Capture && !p.Apply) {
		return connectors.JoinConnectorIdentity{}, false, localRecordState{}, ErrDenied
	}
	parent, ok := a.record(replica.Key{Dataset: "connector", ID: k.ID})
	if !ok {
		return connectors.JoinConnectorIdentity{}, false, localRecordState{}, ErrDenied
	}
	for _, r := range s.Records {
		if r.Key == k {
			return parent.Local, parent.InitialLabel != nil, r, nil
		}
	}
	return connectors.JoinConnectorIdentity{}, false, localRecordState{}, ErrDenied
}
func (a *LocalAuthority) definitionContext(ctx context.Context, k replica.Key) (connectors.JoinConnectorIdentity, bool, localRecordState, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if ctx.Err() != nil || a.current() != nil {
		return connectors.JoinConnectorIdentity{}, false, localRecordState{}, ErrDenied
	}
	s, e := a.loadState()
	if e != nil {
		return connectors.JoinConnectorIdentity{}, false, localRecordState{}, e
	}
	return a.definitionIdentity(s, k)
}
func (a *LocalAuthority) definitionReady(ctx context.Context, k replica.Key, kind string) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if ctx.Err() != nil || a.current() != nil {
		return false, ErrDenied
	}
	dk := replica.Key{Dataset: "connector-definition", ID: k.ID}
	if _, ok := a.record(dk); !ok {
		return true, nil
	}
	s, e := a.loadState()
	if e != nil {
		return false, e
	}
	local, origin, state, e := a.definitionIdentity(s, dk)
	if e != nil {
		return false, e
	}
	if origin {
		if local.Kind != kind {
			return false, ErrConflict
		}
		return true, nil
	}
	if state.Revision == "" {
		return false, nil
	}
	if state.ImportedDefinitionKind != kind {
		return false, ErrConflict
	}
	return true, nil
}
func (a *LocalAuthority) completeDefinition(ctx context.Context, d replica.LogicalDelivery, v replica.ConnectorDefinition) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if ctx.Err() != nil || a.current() != nil {
		return ErrDenied
	}
	digest := replica.DefinitionDigest(v)
	s, e := a.loadState()
	if e != nil {
		return e
	}
	for _, p := range s.Issued {
		if p.RevisionID == d.RevisionID && p.Key == d.Revision.Key && p.ReceiptSHA256 == receiptFingerprint(d) {
			for j, r := range s.Records {
				if r.Key == p.Key {
					if r.Revision == d.RevisionID {
						if r.PortableDefinitionSHA256 != digest || r.ImportedDefinitionKind != v.Key {
							return ErrConflict
						}
						return nil
					}
					if r.Revision != "" || p.PreviousRevision != "" || (r.PortableDefinitionSHA256 != "" && r.PortableDefinitionSHA256 != digest) {
						return ErrConflict
					}
					r.Revision = d.RevisionID
					r.PortableDefinitionSHA256 = digest
					r.ImportedDefinitionKind = v.Key
					s.Records[j] = r
					return a.saveState(s, false)
				}
			}
		}
	}
	return ErrDenied
}

// Definition sync is immutable; edits require a new explicit mapping review.
// Both cores see only encrypted definitions and the receiving definition is
// disabled even though subsequent metadata/config records may be imported.
func (s *MetadataService) sealDefinition(ctx context.Context, q replica.SealSettingsRequest) (replica.SealSettingsResult, error) {
	a, ok := s.Resolve.(*LocalAuthority)
	if !ok || s.Custom == nil || q.Draft.Deleted || q.Draft.BlobSHA != "" {
		return replica.SealSettingsResult{}, ErrDenied
	}
	s.applyMu.Lock()
	defer s.applyMu.Unlock()
	local, origin, state, e := a.definitionContext(ctx, q.Draft.Key)
	if e != nil {
		return replica.SealSettingsResult{}, e
	}
	if !origin {
		return replica.SealSettingsResult{Status: "waiting"}, nil
	}
	if r, ok := a.record(q.Draft.Key); !ok || !r.Capture {
		return replica.SealSettingsResult{}, ErrDenied
	}
	t := a.base.Trust
	p, e := a.settingsProposal()
	if e != nil {
		return replica.SealSettingsResult{}, e
	}
	recipients, e := replica.VerifyCohort(q.Cohort, p, t.RemotePin, s.now())
	if e != nil || q.Draft.Actor != t.Node || q.Draft.Workspace != t.Workspace || q.Draft.Epoch != t.Epoch {
		return replica.SealSettingsResult{}, ErrDenied
	}
	v, e := s.Custom.CaptureReplicaDefinition(ctx, local.Kind, local.LocalID, local.Owner)
	if e != nil {
		return replica.SealSettingsResult{}, e
	}
	if replica.DefinitionDigest(v) != state.PortableDefinitionSHA256 {
		return replica.SealSettingsResult{}, ErrConflict
	}
	if state.Revision != "" {
		return replica.SealSettingsResult{Status: "unchanged"}, nil
	}
	if len(q.Draft.Parents) != 0 || q.Draft.Seq != 1 {
		return replica.SealSettingsResult{}, ErrConflict
	}
	check := func(c context.Context, _ replica.Event, _ replica.Recipient) error {
		l, o, st, e := a.definitionContext(c, q.Draft.Key)
		if e != nil || l != local || !o || st != state {
			return ErrDenied
		}
		_, e = replica.VerifyCohort(q.Cohort, p, t.RemotePin, s.now())
		return e
	}
	encrypted, e := replica.SealConnectorDefinition(ctx, q.Draft, v, recipients, check)
	if e != nil {
		return replica.SealSettingsResult{}, e
	}
	out, e := replica.PrepareLogicalPublication(t.Graph, encrypted)
	if e != nil {
		return replica.SealSettingsResult{}, e
	}
	return replica.SealSettingsResult{Status: "sealed", Publication: &out}, nil
}
func (s *MetadataService) applyDefinition(ctx context.Context, req replica.ApplyRequest, g ApplyGrant, check func(context.Context) error) (replica.ApplyResult, error) {
	a, ok := s.Resolve.(*LocalAuthority)
	if !ok || s.Custom == nil {
		return replica.ApplyResult{}, ErrDenied
	}
	d := req.Delivery
	local, origin, state, e := a.definitionContext(ctx, d.Revision.Key)
	if e != nil || local != g.Local {
		return replica.ApplyResult{}, ErrDenied
	}
	event := replica.Event{ID: d.RevisionID, Revision: d.Revision}
	v, e := replica.OpenConnectorDefinition(ctx, event, req.Content, replica.RecipientEnvelope{Grant: g.Recipient, Wrapped: req.Envelope}, g.Recipient, g.Recovery, func(c context.Context, _ replica.Event, _ replica.Recipient) error { return check(c) })
	if e != nil || (local.Kind != "" && local.Kind != v.Key) || check(ctx) != nil {
		return replica.ApplyResult{}, ErrDenied
	}
	digest := replica.DefinitionDigest(v)
	if state.PortableDefinitionSHA256 != "" && state.PortableDefinitionSHA256 != digest {
		return replica.ApplyResult{}, ErrConflict
	}
	if state.Revision != "" && state.Revision != d.RevisionID {
		return replica.ApplyResult{}, ErrConflict
	}
	if origin {
		if d.Revision.Actor != g.Recipient.Node {
			return replica.ApplyResult{}, ErrConflict
		}
		current, e := s.Custom.CaptureReplicaDefinition(ctx, local.Kind, local.LocalID, local.Owner)
		if e != nil || replica.DefinitionDigest(current) != digest {
			return replica.ApplyResult{}, ErrConflict
		}
	} else {
		if d.Revision.Actor == g.Recipient.Node {
			return replica.ApplyResult{}, ErrConflict
		}
		if _, e = s.Custom.ImportReplicaDefinition(ctx, v, local.Owner, check); e != nil {
			return replica.ApplyResult{}, ErrConflict
		}
	}
	if e = a.completeDefinition(ctx, d, v); e != nil {
		return replica.ApplyResult{}, e
	}
	status := "applied"
	if state.Revision == d.RevisionID {
		status = "duplicate"
	}
	return replica.ApplyResult{RevisionID: d.RevisionID, Status: status}, nil
}
