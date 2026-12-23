package replication

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"

	"github.com/yogasw/wick/internal/configs"
	"github.com/yogasw/wick/internal/connectors"
	"github.com/yogasw/wick/pkg/replica"
)

// Only the core knows the local signed mapping and its private HMAC key.
// The digest never leaves as a raw plaintext hash or plugin-readable value.
func (a *LocalAuthority) settingsDigest(key replica.Key, p replica.ConnectorSettings) string {
	raw, e := json.Marshal(p)
	if e != nil {
		return ""
	}
	defer clear(raw)
	k := a.signer.D.Bytes()
	defer clear(k)
	h := hmac.New(sha256.New, k)
	h.Write([]byte("wick/replica-connector-settings/v1\x00" + key.ID + "\x00"))
	h.Write(raw)
	return hex.EncodeToString(h.Sum(nil))
}
func (a *LocalAuthority) settingIdentity(s localAuthorityState, k replica.Key) (connectors.JoinConnectorIdentity, bool, localRecordState, error) {
	if !replica.ConnectorSettingKey(k) {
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
	local := parent.Local
	var state localRecordState
	for _, r := range s.Records {
		if r.Key == parent.Key && local.Kind == "" {
			local.Kind = r.Kind
		}
		if r.Key == k {
			state = r
		}
	}
	if state.Key != k || !replica.ValidID(local.Kind) {
		return local, false, state, errAwaitingInitial
	}
	return local, parent.InitialLabel != nil, state, nil
}
func coreConfigIdentity(i connectors.JoinConnectorIdentity) configs.ReplicaConnectorIdentity {
	return configs.ReplicaConnectorIdentity{LocalID: i.LocalID, Owner: i.Owner, StableID: i.StableID, Kind: i.Kind}
}
func (a *LocalAuthority) settingsContext(ctx context.Context, k replica.Key) (connectors.JoinConnectorIdentity, bool, localRecordState, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if ctx.Err() != nil || a.current() != nil {
		return connectors.JoinConnectorIdentity{}, false, localRecordState{}, ErrDenied
	}
	s, e := a.loadState()
	if e != nil {
		return connectors.JoinConnectorIdentity{}, false, localRecordState{}, e
	}
	return a.settingIdentity(s, k)
}
func (a *LocalAuthority) settingsProposal() (replica.MappingOwnerProposal, error) {
	t := a.base.Trust
	der, e := x509.MarshalPKIXPublicKey(t.GrantPin)
	if e != nil {
		return replica.MappingOwnerProposal{}, e
	}
	return replica.MappingOwnerProposal{Approval: a.policy.Approval, GrantPublicDER: base64.RawURLEncoding.EncodeToString(der), RecoveryPublic: base64.RawURLEncoding.EncodeToString(t.Recovery.PublicKey().Bytes())}, nil
}
func validPortablePins(k replica.Key, digest, endpoint string) bool {
	if digest == "" && endpoint == "" {
		return true
	}
	if replica.ConnectorDefinitionKey(k) {
		return replica.Digest(digest) && endpoint == ""
	}
	return replica.ConnectorSettingKey(k) && replica.Digest(digest) && endpoint != "" && len(endpoint) <= 512
}
func (a *LocalAuthority) completeSettings(ctx context.Context, d replica.LogicalDelivery, digest string, v replica.ConnectorSettings) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if ctx.Err() != nil || a.current() != nil || !replica.Digest(digest) {
		return ErrDenied
	}
	s, e := a.loadState()
	if e != nil {
		return e
	}
	for _, p := range s.Issued {
		if p.RevisionID == d.RevisionID && p.Key == d.Revision.Key && p.ReceiptSHA256 == receiptFingerprint(d) {
			for j, r := range s.Records {
				if r.Key == p.Key {
					if r.Revision == d.RevisionID {
						if r.SettingsDigest != digest {
							return ErrConflict
						}
						return nil
					}
					if r.Revision != p.PreviousRevision || r.SettingsDigest != p.ExpectedSettingsDigest {
						return ErrConflict
					}
					r.Revision = d.RevisionID
					r.SettingsDigest = digest
					r.PortableDefinitionSHA256 = v.DefinitionSHA256
					r.PortableEndpoint = v.Endpoint
					s.Records[j] = r
					return a.saveState(s, false)
				}
			}
		}
	}
	return ErrDenied
}

// SealSettings captures only exact owner-approved core config and returns
// ciphertext. A fresh signed cohort must authorize both recipients.
func (s *MetadataService) SealSettings(ctx context.Context, q replica.SealSettingsRequest) (replica.SealSettingsResult, error) {
	if replica.ConnectorDefinitionKey(q.Draft.Key) {
		return s.sealDefinition(ctx, q)
	}
	a, ok := s.Resolve.(*LocalAuthority)
	if !ok || s.Configs == nil || s.Connectors == nil || !replica.ConnectorSettingKey(q.Draft.Key) || q.Draft.Deleted || q.Draft.BlobSHA != "" {
		return replica.SealSettingsResult{}, ErrDenied
	}
	s.applyMu.Lock()
	defer s.applyMu.Unlock()
	local, origin, state, e := a.settingsContext(ctx, q.Draft.Key)
	if e == errAwaitingInitial {
		return replica.SealSettingsResult{Status: "waiting"}, nil
	}
	if e != nil {
		return replica.SealSettingsResult{}, e
	}
	if !origin && state.Revision == "" {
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
	r, e := replica.VerifyCohort(q.Cohort, p, t.RemotePin, s.now())
	if e != nil || q.Draft.Actor != t.Node || q.Draft.Workspace != t.Workspace || q.Draft.Epoch != t.Epoch {
		return replica.SealSettingsResult{}, ErrDenied
	}
	if (state.Revision == "" && len(q.Draft.Parents) != 0) || (state.Revision != "" && (len(q.Draft.Parents) != 1 || q.Draft.Parents[0] != state.Revision)) {
		return replica.SealSettingsResult{}, ErrConflict
	}
	check := func(c context.Context) error {
		l, o, st, e := a.settingsContext(c, q.Draft.Key)
		if e != nil || l != local || o != origin || st.SettingsDigest != state.SettingsDigest || st.Revision != state.Revision {
			return ErrDenied
		}
		_, e = replica.VerifyCohort(q.Cohort, p, t.RemotePin, s.now())
		return e
	}
	v, e := s.Configs.CaptureReplicaConnector(ctx, coreConfigIdentity(local), check)
	if e != nil {
		return replica.SealSettingsResult{}, e
	}
	if v.DefinitionSHA256 != state.PortableDefinitionSHA256 || v.Endpoint != state.PortableEndpoint {
		return replica.SealSettingsResult{}, ErrConflict
	}
	if state.Revision != "" && a.settingsDigest(q.Draft.Key, v) == state.SettingsDigest {
		return replica.SealSettingsResult{Status: "unchanged"}, nil
	}
	sealed, e := replica.SealConnectorSettings(ctx, q.Draft, v, r, func(c context.Context, event replica.Event, g replica.Recipient) error { return check(c) })
	if e != nil {
		return replica.SealSettingsResult{}, e
	}
	out, e := replica.PrepareLogicalPublication(t.Graph, sealed)
	if e != nil {
		return replica.SealSettingsResult{}, e
	}
	return replica.SealSettingsResult{Status: "sealed", Publication: &out}, nil
}
func (s *MetadataService) applySettings(ctx context.Context, req replica.ApplyRequest, g ApplyGrant, check func(context.Context) error) (replica.ApplyResult, error) {
	a, ok := s.Resolve.(*LocalAuthority)
	if !ok || s.Configs == nil || s.Connectors == nil {
		return replica.ApplyResult{}, ErrDenied
	}
	d := req.Delivery
	local, origin, state, e := a.settingsContext(ctx, d.Revision.Key)
	if e != nil || local != g.Local {
		return replica.ApplyResult{}, ErrDenied
	}
	event := replica.Event{ID: d.RevisionID, Revision: d.Revision}
	v, e := replica.OpenConnectorSettings(ctx, event, req.Content, replica.RecipientEnvelope{Grant: g.Recipient, Wrapped: req.Envelope}, g.Recipient, g.Recovery, func(c context.Context, _ replica.Event, _ replica.Recipient) error { return check(c) })
	if e != nil || v.Kind != local.Kind {
		return replica.ApplyResult{}, ErrDenied
	}
	if (origin || state.Revision != "") && (v.DefinitionSHA256 != state.PortableDefinitionSHA256 || v.Endpoint != state.PortableEndpoint) {
		return replica.ApplyResult{}, ErrConflict
	}
	digest := a.settingsDigest(d.Revision.Key, v)
	if !origin {
		if e = s.Connectors.EnsureJoinPortableConfigs(ctx, local); e != nil {
			return replica.ApplyResult{}, ErrDenied
		}
	}
	expect := func(cur replica.ConnectorSettings) bool {
		current := a.settingsDigest(d.Revision.Key, cur)
		if d.Revision.Actor == g.Recipient.Node {
			return current == digest
		}
		if g.PreviousRevision == "" {
			return !origin && configs.InitialPortableDefaults(cur)
		}
		return g.ExpectedSettingsDigest != "" && current == g.ExpectedSettingsDigest
	}
	identity := coreConfigIdentity(local)
	identity.RequireDisabled = !origin && g.PreviousRevision == "" && d.Revision.Actor != g.Recipient.Node
	dupe, e := s.Configs.ApplyReplicaConnector(ctx, identity, d.RevisionID, v, expect, check)
	if e != nil {
		return replica.ApplyResult{}, ErrConflict
	}
	if e = a.completeSettings(ctx, d, digest, v); e != nil {
		return replica.ApplyResult{}, e
	}
	status := "applied"
	if dupe {
		status = "duplicate"
	}
	return replica.ApplyResult{RevisionID: d.RevisionID, Status: status}, nil
}
