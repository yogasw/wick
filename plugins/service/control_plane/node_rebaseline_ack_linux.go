//go:build linux && !android

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"io"
	"os"
	"path/filepath"
	"time"
)

// Read already protected encrypted metadata without unwrapping keys, creating
// files, preparing new envelopes, capturing or uploading data.
func retainedRebaselineCandidateMetadata(state string, p rebaselinePreparation) (rebaselinePreparedEnvelopes, error) {
	var bad rebaselinePreparedEnvelopes
	if !recoveryFingerprint.MatchString(p.OperationID) {
		return bad, errRebaselineSource
	}
	child, err := openNodeStateDirectory(filepath.Join(state, "rebaseline-"+p.OperationID))
	if err != nil {
		return bad, err
	}
	defer child.Close()
	local, err := readPreparedBaselineEnvelope(child.Name(), p.Workspace, p.NodeID)
	if err != nil {
		return bad, err
	}
	defer clear(local.Ciphertext)
	ws, err := readPreparedEnvelopeMode(child.Name(), p.Workspace, p.NodeID, true)
	if err != nil {
		return bad, err
	}
	defer clear(ws.Ciphertext)
	delta, err := readPhysicalKeyMetadata(child.Name(), p.Workspace, p.NodeID)
	if err != nil {
		return bad, err
	}
	defer clear(delta.Envelope.Ciphertext)
	defer clear(delta.LocalWrapped)
	if local.Intent.KeyID != p.KeyID || ws.Intent.KeyID != p.KeyID || local.Intent.KeyEpoch != p.KeyEpoch || ws.Intent.KeyEpoch != p.KeyEpoch || local.Intent.RecoveryFingerprint != p.LocalRecoveryFingerprint || ws.Intent.RecoveryFingerprint != p.WorkspaceRecoveryFingerprint || delta.Envelope.Intent.KeyID != p.DeltaKeyID || delta.Envelope.Intent.KeyEpoch != p.DeltaKeyEpoch || delta.Envelope.Intent.RecoveryFingerprint != p.LocalRecoveryFingerprint {
		return bad, errRebaselineSource
	}
	return rebaselinePreparedEnvelopes{p, local.Intent.EnvelopeSHA256, ws.Intent.EnvelopeSHA256, delta.Envelope.Intent.EnvelopeSHA256, provisioningHash(delta.LocalWrapped), ""}, nil
}

// One explicit root-only diagnostic invocation. The existing device lock and
// enrolled proof sequence are held by the caller. No local reference is written.
func inspectExpiredRebaselineAck(ctx context.Context, o nodeOptions, dir *os.File, meta nodePinned, node string, session *nodeclient.Session, out io.Writer) error {
	cfg, e := loadOriginalPhysicalProvision(o, dir, meta, node)
	if e != nil {
		return e
	}
	a, e := readRebaselineSourceAnchor(o, cfg, rebaselineSourceAnchorPath)
	if e != nil {
		return e
	}
	attempt, e := resolveRebaselineAttempt(o.state, cfg)
	if e != nil || attempt.Preparation == nil || attempt.Depth != maxRebaselineRetryAttempts || attempt.Recovery != nil || attempt.Preparation.ExpiresAt > time.Now().Unix() || a.schemaTarget(cfg.policy.Source.Capture.ExpectedSchema) != attempt.TargetSchema {
		return errRebaselineSource
	}
	if verifyRebaselineSchemaSelection(o.state, cfg, attempt.OperationID, attempt.TargetSchema) != nil || checkRebaselineSourceSchema(ctx, cfg.policy.Source, attempt.TargetSchema) != nil {
		return errRebaselineSource
	}
	n, e := retainedRebaselineCandidateMetadata(o.state, *attempt.Preparation)
	if e != nil {
		return e
	}
	body, e := json.Marshal(n)
	if e != nil {
		return errRebaselineSource
	}
	r, e := session.ReadRebaselineCandidateAck(ctx, body)
	if e != nil {
		return e
	}
	if r.Status != "recorded-expired" && r.Status != "not-recorded" {
		return errRebaselineSource
	}
	_, e = fmt.Fprintln(out, "Rebaseline expired candidate acknowledgement:", r.Status)
	return e
}

// A prior successful remote enrollment can outlive a lost HTTP ACK. Read an
// exact durable metadata ACK first, never turn a denial into a new proposal,
// and never publish an expired observation. Signed approval remains separate.
func resolveRebaselineCandidateAck(ctx context.Context, body []byte, expires int64, now func() time.Time, lookup func(context.Context, []byte) (nodeclient.RebaselineCandidateAck, error), propose func(context.Context, []byte) (nodeclient.RebaselineSourceProposalResult, error)) (nodeclient.RebaselineSourceProposalResult, error) {
	var ref nodeclient.RebaselineSourceProposalResult
	if ctx.Err() != nil || now == nil || lookup == nil || propose == nil || now().Unix() >= expires {
		return ref, errRebaselinePending
	}
	ack, e := lookup(ctx, body)
	if e != nil {
		return ref, e
	}
	if ctx.Err() != nil || now().Unix() >= expires {
		return ref, errRebaselinePending
	}
	switch ack.Status {
	case "recorded-current":
		ref = nodeclient.RebaselineSourceProposalResult{ProposalSHA256: ack.ProposalSHA256, Status: "awaiting-owner"}
	case "not-recorded":
		ref, e = propose(ctx, body)
		if e != nil {
			return nodeclient.RebaselineSourceProposalResult{}, e
		}
	default:
		return ref, errRebaselinePending
	}
	if ctx.Err() != nil || now().Unix() >= expires || !recoveryFingerprint.MatchString(ref.ProposalSHA256) || ref.Status != "awaiting-owner" {
		return nodeclient.RebaselineSourceProposalResult{}, errRebaselinePending
	}
	return ref, nil
}
