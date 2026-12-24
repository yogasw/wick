package nodeclient

import (
	"bytes"
	"context"
	"encoding/json"
	"io"

	"github.com/yogasw/wick/pkg/plugin/host"
	"github.com/yogasw/wick/pkg/plugin/proto/hostpb"
	"github.com/yogasw/wick/pkg/replica"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/logicalmerge"
)

// ReplicaHost invokes only two narrow, default-off core methods. No SQL,
// connector execution, secret reads, arbitrary settings or local paths.
type ReplicaHost struct{ Host host.Host }

func (h ReplicaHost) call(ctx context.Context, name string, request, response any) error {
	if h.Host == nil {
		return errLogicalSync
	}
	raw, err := json.Marshal(request)
	if err != nil || len(raw) > 131072 {
		return errLogicalSync
	}
	r, err := h.Host.Invoke(ctx, &hostpb.InvokeRequest{Method: name, ArgsJson: raw})
	if err != nil {
		return err
	}
	if r == nil || len(r.ResultJson) > 131072 {
		return errLogicalSync
	}
	dec := json.NewDecoder(bytes.NewReader(r.ResultJson))
	dec.DisallowUnknownFields()
	if dec.Decode(response) != nil {
		return errLogicalSync
	}
	var extra any
	if dec.Decode(&extra) != io.EOF {
		return errLogicalSync
	}
	return nil
}
func (h ReplicaHost) Capture(ctx context.Context, k replica.Key) (replica.CaptureResult, error) {
	var result replica.CaptureResult
	if !replica.MetadataKey(k) {
		return result, errLogicalSync
	}
	if err := h.call(ctx, "replica.metadata.capture", replica.CaptureRequest{Key: k}, &result); err != nil {
		return replica.CaptureResult{}, err
	}
	if result.Key == k && result.Status == "awaiting-initial" && result.Metadata == (replica.Metadata{}) {
		return result, nil
	}
	if result.Status != "" || result.Key != k || !replica.ValidMetadata(k, result.Metadata) {
		return replica.CaptureResult{}, errLogicalSync
	}
	return result, nil
}
func (h ReplicaHost) Apply(ctx context.Context, req replica.ApplyRequest) (replica.ApplyResult, error) {
	var result replica.ApplyResult
	if err := h.call(ctx, "replica.metadata.apply", req, &result); err != nil {
		return result, err
	}
	if result.RevisionID != req.Delivery.RevisionID || (result.Status != "applied" && result.Status != "duplicate" && result.Status != "quarantined" && result.Status != "waiting") {
		return replica.ApplyResult{}, errLogicalSync
	}
	return result, nil
}

// CaptureAndEnqueue reads actual core metadata using the independently
// authorized stable record mapping, seals for each approved recipient and
// durably enqueues exact bytes. The supervisor supplies the trusted draft
// revision/parents and recipient grants; this method allocates no sequence
// and does not publish automatically. It fails closed if core scope is off.
func (h ReplicaHost) CaptureAndEnqueue(ctx context.Context, j *logicalmerge.LogicalJournal, graph string, draft replica.Revision, recipients []replica.RecipientPublic, authorize replica.AuthorizeEnvelope) (string, error) {
	if j == nil || authorize == nil || draft.Deleted || draft.BlobSHA != "" {
		return "", errLogicalSync
	}
	prior, err := j.FindCapture(ctx, draft)
	if err != nil {
		return "", err
	}
	if prior != nil {
		return prior.ID, nil
	}
	result, err := h.Capture(ctx, draft.Key)
	if err != nil {
		return "", err
	}
	sealed, err := replica.SealMetadataRevision(ctx, draft, result.Metadata, recipients, authorize)
	if err != nil {
		return "", err
	}
	out, err := replica.PrepareLogicalPublication(graph, sealed)
	if err != nil {
		return "", err
	}
	return j.Enqueue(ctx, out)
}

// PrepareCommitment requests only an opaque signed commitment from the
// independently owner-provisioned core authority. No expected local value
// or local identity is supplied by the plugin or returned from core.
func (h ReplicaHost) PrepareCommitment(ctx context.Context, d replica.LogicalDelivery) (replica.MappingAttestation, error) {
	var result replica.MappingAttestation
	if err := h.call(ctx, "replica.metadata.prepare", d, &result); err != nil {
		return replica.MappingAttestation{}, err
	}
	if result.Claims.RevisionID != d.RevisionID || result.Claims.Node != d.Recipient.Node || result.Claims.Graph != d.GraphID || result.Claims.Key != d.Revision.Key || !replica.Digest(result.Claims.MappingDigest) || len(result.Signature) != 86 {
		return replica.MappingAttestation{}, errLogicalSync
	}
	return result, nil
}

func (h ReplicaHost) ConnectorCatalog(ctx context.Context) (replica.ConnectorCatalog, error) {
	var result replica.ConnectorCatalog
	e := h.call(ctx, "replica.metadata.catalog", struct{}{}, &result)
	return result, e
}
func (h ReplicaHost) ConnectorDraft(ctx context.Context, q replica.ConnectorDraftRequest) (replica.MappingOwnerProposal, error) {
	var result replica.MappingOwnerProposal
	e := h.call(ctx, "replica.metadata.draft", q, &result)
	return result, e
}
func (h ReplicaHost) FinishConnectorDraft(ctx context.Context, q replica.SignedMappingApproval) error {
	var result struct {
		Status string `json:"status"`
	}
	if e := h.call(ctx, "replica.metadata.finish", q, &result); e != nil {
		return e
	}
	if result.Status != "installed" {
		return errLogicalSync
	}
	return nil
}

func (h ReplicaHost) SealSettings(ctx context.Context, q replica.SealSettingsRequest) (replica.SealSettingsResult, error) {
	var r replica.SealSettingsResult
	e := h.call(ctx, "replica.metadata.seal_settings", q, &r)
	return r, e
}

func (h ReplicaHost) AttestMatch(ctx context.Context, c replica.SignedCohort) (replica.MatchEvidence, error) {
	var result replica.MatchEvidence
	e := h.call(ctx, "replica.metadata.attest_heads", c, &result)
	return result, e
}
