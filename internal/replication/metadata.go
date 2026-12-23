// Package replication is the narrow core boundary for trusted logical metadata
// synchronization. Neither a plugin nor a signed transport receipt alone is
// an owner grant; the core-owned resolver is required on every operation.
package replication

import (
	"context"
	"crypto/ecdsa"
	"crypto/hpke"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"sync"
	"time"

	"github.com/yogasw/wick/internal/configs"
	"github.com/yogasw/wick/internal/connectors"
	"github.com/yogasw/wick/internal/connectors/custom"
	"github.com/yogasw/wick/pkg/replica"
)

var ErrDenied = errors.New("replica metadata not authorized")
var ErrConflict = errors.New("replica metadata requires conflict reconciliation")
var errAwaitingInitial = errors.New("approved foreign record awaits initial delivery")

// CaptureGrant is resolved from local approved mappings, never from plugin.
type CaptureGrant struct {
	Workspace, Node string
	Key             replica.Key
	Local           connectors.JoinConnectorIdentity
}

// ApplyGrant is the result of independently verifying current recipient scope,
// authoritative owner consent, local record identity, and causal eligibility.
// It is trusted local state, not a wire object. ReceiptPin and Recovery are
// resolved from core-owned provisioning; the host request contains no keys.
// ExpectedLabel=nil explicitly authorizes creating a new disabled connector.
// For existing settings PreviousRevision/ExpectedUI come from current durable
// mapping and local change history, never from the incoming plugin payload.
type ApplyGrant struct {
	Workspace, Graph       string
	Recipient              replica.Recipient
	Local                  connectors.JoinConnectorIdentity
	Key                    replica.Key
	RevisionID             string
	ReceiptPin             *ecdsa.PublicKey
	Recovery               hpke.PrivateKey
	ExpectedLabel          *string
	PreviousRevision       string
	ExpectedUI             bool
	ExpectedSettingsDigest string
	// CausalReady is only true when current trusted causal state has no
	// unresolved conflict for this revision; a remote boolean is not proof.
	CausalReady bool
	// Only connected owner-signed fresh foreign mappings may bind their kind once.
	AllowInitialKind bool
	ExpiresAt        time.Time
}

// Resolver is an independently provisioned, core-owned local authority. It
// must check current exact owner/record grant and revocation, recipient pin,
// predecessor/conflict and local actor access. ResolveApply is repeatedly
// called inside the core CAS boundary and must not perform network I/O.
type Resolver interface {
	ResolveCapture(context.Context, replica.Key) (CaptureGrant, error)
	ResolveApply(context.Context, replica.LogicalDelivery, []byte) (ApplyGrant, error)
}

// MetadataService is installed only by reviewed core provisioning. Missing
// resolver, services, current scope or recovery key fails closed.
type MetadataService struct {
	Connectors *connectors.Service
	Custom     *custom.Service
	Configs    *configs.Service
	Resolve    Resolver
	Now        func() time.Time
	applyMu    sync.Mutex
}

func (s *MetadataService) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}
func (s *MetadataService) Capture(ctx context.Context, req replica.CaptureRequest) (replica.CaptureResult, error) {
	if s == nil || s.Resolve == nil || !replica.MetadataKey(req.Key) || ctx.Err() != nil {
		return replica.CaptureResult{}, ErrDenied
	}
	g, err := s.Resolve.ResolveCapture(ctx, req.Key)
	if errors.Is(err, errAwaitingInitial) {
		return replica.CaptureResult{Key: req.Key, Status: "awaiting-initial"}, nil
	}
	if err != nil || g.Key != req.Key || !replica.ValidID(g.Workspace) || !replica.ValidID(g.Node) {
		return replica.CaptureResult{}, ErrDenied
	}
	check := func(c context.Context) error {
		again, e := s.Resolve.ResolveCapture(c, req.Key)
		if e != nil || again != g {
			return ErrDenied
		}
		return nil
	}
	switch req.Key.Dataset {
	case "connector":
		if s.Connectors == nil || g.Local.Workspace != g.Workspace || g.Local.StableID != req.Key.ID {
			return replica.CaptureResult{}, ErrDenied
		}
		p, e := s.Connectors.CaptureJoinMetadata(ctx, g.Local, func(c context.Context, i connectors.JoinConnectorIdentity) error {
			if i != g.Local {
				return ErrDenied
			}
			return check(c)
		})
		if e != nil || check(ctx) != nil {
			return replica.CaptureResult{}, ErrDenied
		}
		m := replica.Metadata{Kind: p.Kind, Label: p.Label}
		if p.StableID != req.Key.ID || !replica.ValidMetadata(req.Key, m) {
			return replica.CaptureResult{}, ErrDenied
		}
		return replica.CaptureResult{Key: req.Key, Metadata: m}, nil
	case "shared-setting":
		if s.Configs == nil || req.Key.ID != replica.ConfigGroupsCollapsed {
			return replica.CaptureResult{}, ErrDenied
		}
		v, e := s.Configs.CaptureReplicaUI(ctx, check)
		if e != nil || check(ctx) != nil {
			return replica.CaptureResult{}, ErrDenied
		}
		return replica.CaptureResult{Key: req.Key, Metadata: replica.Metadata{ConfigGroupsCollapsed: &v}}, nil
	default:
		return replica.CaptureResult{}, ErrDenied
	}
}
func copyGrant(g ApplyGrant) ApplyGrant {
	if g.ExpectedLabel != nil {
		v := *g.ExpectedLabel
		g.ExpectedLabel = &v
	}
	return g
}
func sameGrant(a, b ApplyGrant) bool {
	if a.ReceiptPin == nil || b.ReceiptPin == nil || a.Recovery == nil || b.Recovery == nil {
		return false
	}
	aPin, e := x509.MarshalPKIXPublicKey(a.ReceiptPin)
	bPin, f := x509.MarshalPKIXPublicKey(b.ReceiptPin)
	if e != nil || f != nil || !reflect.DeepEqual(aPin, bPin) || replica.Fingerprint(a.Recovery.PublicKey().Bytes()) != replica.Fingerprint(b.Recovery.PublicKey().Bytes()) {
		return false
	}
	a.ReceiptPin = nil
	b.ReceiptPin = nil
	a.Recovery = nil
	b.Recovery = nil
	return reflect.DeepEqual(a, b)
}
func (s *MetadataService) valid(g ApplyGrant, d replica.LogicalDelivery) bool {
	return g.Workspace == d.Revision.Workspace && g.Graph == d.GraphID && g.Key == d.Revision.Key && g.RevisionID == d.RevisionID && g.CausalReady && g.ExpiresAt.After(s.now()) && g.Recipient.Node == d.Recipient.Node && g.Recipient.RecoveryFingerprint == d.Recipient.RecoveryFingerprint && g.Recipient.GrantEpoch == d.Recipient.GrantEpoch && g.Recovery != nil && g.ReceiptPin != nil && replica.Fingerprint(g.Recovery.PublicKey().Bytes()) == g.Recipient.RecoveryFingerprint
}

// Apply verifies the actual authority signature and recipient ciphertext in
// core, not a plugin claim that it decoded correctly. Only the narrowed
// metadata adapter is allowed; tombstones and unresolved conflicts stay in
// the detached ledger. They are never translated into core deletions.
func (s *MetadataService) Apply(ctx context.Context, req replica.ApplyRequest) (replica.ApplyResult, error) {
	if s == nil || s.Resolve == nil || ctx.Err() != nil {
		return replica.ApplyResult{}, ErrDenied
	}
	s.applyMu.Lock()
	defer s.applyMu.Unlock()
	d := req.Delivery
	if !replica.LogicalMetadataKey(d.Revision.Key) {
		return replica.ApplyResult{}, ErrDenied
	}
	g, err := s.Resolve.ResolveApply(ctx, d, req.RemotePermit)
	if err != nil {
		return replica.ApplyResult{}, ErrDenied
	}
	g = copyGrant(g)
	if !s.valid(g, d) || replica.VerifyLogicalDelivery(d, g.Graph, g.Workspace, g.Recipient, g.ReceiptPin) != nil || replica.VerifyLogicalDownload(d, req.Content, req.Envelope) != nil {
		return replica.ApplyResult{}, ErrDenied
	}
	if d.Revision.Deleted {
		return replica.ApplyResult{RevisionID: d.RevisionID, Status: "quarantined"}, nil
	}
	if !g.CausalReady {
		return replica.ApplyResult{}, ErrConflict
	}
	// Resolve immediately before mutation and at each trusted CAS check. The
	// grant must remain byte-for-byte equivalent, unexpired and not revoked.
	check := func(c context.Context) error {
		again, e := s.Resolve.ResolveApply(c, d, req.RemotePermit)
		if e != nil || !s.valid(again, d) || !sameGrant(g, again) {
			return ErrDenied
		}
		return nil
	}
	event := replica.Event{ID: d.RevisionID, Revision: d.Revision}
	if replica.ConnectorSettingKey(d.Revision.Key) {
		return s.applySettings(ctx, req, g, check)
	}
	if replica.ConnectorDefinitionKey(d.Revision.Key) {
		return s.applyDefinition(ctx, req, g, check)
	}
	m, err := replica.OpenMetadataRevision(ctx, event, req.Content, replica.RecipientEnvelope{Grant: g.Recipient, Wrapped: req.Envelope}, g.Recipient, g.Recovery, func(c context.Context, e replica.Event, r replica.Recipient) error {
		if e.ID != event.ID || r != g.Recipient {
			return ErrDenied
		}
		return check(c)
	})
	if err != nil || check(ctx) != nil {
		return replica.ApplyResult{}, ErrDenied
	}
	raw, _ := json.Marshal(d.Receipt)
	sum := sha256.Sum256(raw)
	receiptID := hex.EncodeToString(sum[:])
	result := replica.ApplyResult{RevisionID: d.RevisionID, Status: "applied"}
	switch d.Revision.Key.Dataset {
	case "connector":
		if a, ok := s.Resolve.(*LocalAuthority); ok {
			ready, e := a.definitionReady(ctx, d.Revision.Key, m.Kind)
			if e != nil {
				return replica.ApplyResult{}, e
			}
			if !ready {
				return replica.ApplyResult{RevisionID: d.RevisionID, Status: "waiting"}, nil
			}
		}
		if s.Connectors == nil || g.Local.Workspace != g.Workspace || g.Local.StableID != d.Revision.Key.ID {
			return replica.ApplyResult{}, ErrDenied
		}
		identity := g.Local
		if identity.Kind != m.Kind {
			if !g.AllowInitialKind || identity.Kind != "" || g.ExpectedLabel != nil || d.Revision.Actor == g.Recipient.Node {
				return replica.ApplyResult{}, ErrDenied
			}
			identity.Kind = m.Kind
		}
		expected := g.ExpectedLabel
		// Self-delivery acknowledges a locally captured change, not a remote
		// edit. It can only CAS an already equal current value and therefore
		// never overwrites a newer local edit. The trust commitment still
		// binds the previous acknowledged expectation.
		if d.Revision.Actor == g.Recipient.Node {
			label := m.Label
			expected = &label
		}
		request := connectors.ConnectorJoinApplyRequest{Identity: identity, ExpectedLabel: expected, Label: m.Label, Receipt: receiptID}
		ack, e := s.Connectors.ApplyJoinMetadata(ctx, request, func(c context.Context, q connectors.ConnectorJoinApplyRequest) error {
			if !reflect.DeepEqual(q, request) {
				return ErrDenied
			}
			return check(c)
		})
		if errors.Is(e, connectors.ErrJoinConflict) {
			return replica.ApplyResult{}, ErrConflict
		}
		if e != nil {
			return replica.ApplyResult{}, ErrDenied
		}
		if ack.AlreadyApplied {
			result.Status = "duplicate"
		}
	case "shared-setting":
		if s.Configs == nil || d.Revision.Key.ID != replica.ConfigGroupsCollapsed || m.ConfigGroupsCollapsed == nil {
			return replica.ApplyResult{}, ErrDenied
		}
		expected := g.ExpectedUI
		if d.Revision.Actor == g.Recipient.Node {
			expected = *m.ConfigGroupsCollapsed
		}
		request := configs.ReplicaUIRequest{Workspace: g.Workspace, SourceNode: d.Revision.Actor, Revision: d.RevisionID, PreviousRevision: g.PreviousRevision, Expected: expected, Desired: *m.ConfigGroupsCollapsed}
		if e := s.Configs.ApplyReplicaUI(ctx, request, func(c context.Context, q configs.ReplicaUIRequest) error {
			if q != request {
				return ErrDenied
			}
			return check(c)
		}); e != nil {
			return replica.ApplyResult{}, ErrConflict
		}
	default:
		return replica.ApplyResult{}, ErrDenied
	}
	if completion, ok := s.Resolve.(interface {
		Complete(context.Context, replica.LogicalDelivery, replica.Metadata) error
	}); ok {
		if e := completion.Complete(ctx, d, m); e != nil {
			return replica.ApplyResult{}, e
		}
	}
	return result, nil
}

// PrepareCommitment is restricted to the actual connected authority; the
// legacy offline permit resolver cannot mint attestations.
func (s *MetadataService) PrepareCommitment(ctx context.Context, d replica.LogicalDelivery) (replica.MappingAttestation, error) {
	if s == nil || s.Resolve == nil {
		return replica.MappingAttestation{}, ErrDenied
	}
	s.applyMu.Lock()
	defer s.applyMu.Unlock()
	a, ok := s.Resolve.(interface {
		PrepareCommitment(context.Context, replica.LogicalDelivery) (replica.MappingAttestation, error)
	})
	if !ok {
		return replica.MappingAttestation{}, ErrDenied
	}
	return a.PrepareCommitment(ctx, d)
}
