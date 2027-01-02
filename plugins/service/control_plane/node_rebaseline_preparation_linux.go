//go:build linux && !android

package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/yogasw/wick/internal/pqwrap"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/sqlitepages"
)

// Local preflight only. No owner grant, new policy, DB capture, R2 transfer,
// active-pointer change or machine route is provided by this increment.
const rebaselinePreparationFile = "rebaseline-preparation.json"
const rebaselinePreparationFormat = "wick-control-plane-rebaseline-preparation-v1"

var errRebaselinePreparation = errors.New("rebaseline preparation unavailable: exact current physical authority and protected encrypted operation required")

// rebaselinePreparationError names the exact preparation check that refused
// (errors.Is errRebaselinePreparation). The cause text is informational only:
// it is not unwrapped, so a refusal never turns into a pending wait.
type rebaselinePreparationError struct {
	reason string
	cause  error
}

func (e *rebaselinePreparationError) Error() string {
	s := errRebaselinePreparation.Error() + ": " + e.reason
	if e.cause != nil {
		s += ": " + e.cause.Error()
	}
	return s
}
func (e *rebaselinePreparationError) Is(target error) bool { return target == errRebaselinePreparation }

func rebaselinePreparationFailed(reason string, cause error) error {
	var named *rebaselinePreparationError
	if errors.As(cause, &named) {
		return named
	}
	return &rebaselinePreparationError{reason: reason, cause: cause}
}

// rebaselinePreparationDrift names the first retained pin a fresh selection
// no longer matches; "" when every compared pin is equal.
func rebaselinePreparationDrift(wanted, saved rebaselinePreparation) string {
	switch {
	case wanted.PriorHead != saved.PriorHead:
		return "prior_physical_head_changed"
	case wanted.PriorChain != saved.PriorChain:
		return "prior_physical_chain_changed"
	case wanted.LocalRecoveryFingerprint != saved.LocalRecoveryFingerprint:
		return "local_recovery_fingerprint_changed"
	case wanted.WorkspaceRecoveryFingerprint != saved.WorkspaceRecoveryFingerprint:
		return "workspace_recovery_fingerprint_changed"
	case wanted.KeyEpoch != saved.KeyEpoch || wanted.DeltaKeyEpoch != saved.DeltaKeyEpoch:
		return "key_epoch_changed"
	case wanted.PolicyEpoch != saved.PolicyEpoch:
		return "policy_epoch_changed"
	}
	return ""
}

type rebaselinePreparation struct {
	Format                       string                   `json:"format"`
	OperationID                  string                   `json:"operationId"`
	Workspace                    string                   `json:"workspace"`
	NodeID                       string                   `json:"sourceNode"`
	GraphID                      string                   `json:"graphId"`
	PriorManifestSHA256          string                   `json:"priorManifestSHA256"`
	PriorPhysicalProvisionSHA256 string                   `json:"priorPhysicalProvisionSHA256"`
	PriorChain                   nodeclient.PhysicalChain `json:"priorChain"`
	PriorHead                    nodeclient.PhysicalHead  `json:"priorHead"`
	SnapshotID                   string                   `json:"snapshotId"`
	KeyID                        string                   `json:"keyId"`
	KeyEpoch                     uint32                   `json:"keyEpoch"`
	PolicyEpoch                  uint64                   `json:"policyEpoch"`
	DeltaKeyID                   string                   `json:"deltaKeyId"`
	DeltaKeyEpoch                uint32                   `json:"deltaKeyEpoch"`
	LocalRecoveryFingerprint     string                   `json:"localRecoveryFingerprint"`
	WorkspaceRecoveryFingerprint string                   `json:"workspaceRecoveryFingerprint"`
	IssuedAt                     int64                    `json:"issuedAt"`
	ExpiresAt                    int64                    `json:"expiresAt"`
}
type rebaselinePreparedEnvelopes struct {
	Preparation             rebaselinePreparation `json:"preparation"`
	LocalEnvelopeSHA256     string                `json:"localEnvelopeSHA256"`
	WorkspaceEnvelopeSHA256 string                `json:"workspaceEnvelopeSHA256"`
	DeltaEnvelopeSHA256     string                `json:"deltaEnvelopeSHA256"`
	DeltaLocalWrappedSHA256 string                `json:"deltaLocalWrappedSHA256"`
	// Automatic mode only: offline-verified target schema for the Worker.
	TargetSchemaSHA256 string `json:"targetSchemaSHA256,omitempty"`
}

type rebaselineHeadRead func(context.Context) (nodeclient.PhysicalHead, error)

// Call only under the existing enrolled device lock. The actual native
// preflight re-verifies the independently pinned source, signed physical
// provisioning, historical receipt, local core key pins and a fresh enrolled
// physical authority status before exposing any candidate metadata.
func prepareNativeRebaseline(ctx context.Context, o nodeOptions, dir *os.File, meta nodePinned, node string, session *nodeclient.Session, operationID, workspacePublic string) (rebaselinePreparedEnvelopes, error) {
	cfg, err := loadPhysicalProvision(o, dir, meta, node)
	if err != nil {
		return rebaselinePreparedEnvelopes{}, rebaselinePreparationFailed("physical_provision_unavailable", err)
	}
	c := cfg.policy.Remote.Chain
	t, err := nodeclient.NewPhysicalDeltaTransport(session, sqlitepages.PhysicalWirePolicy{GraphID: c.GraphID, Epoch: c.PolicyEpoch}, cfg.receipt)
	if err != nil {
		return rebaselinePreparedEnvelopes{}, rebaselinePreparationFailed("physical_transport_unconfigured", err)
	}
	current := func(ctx context.Context) (nodeclient.PhysicalHead, error) {
		fresh, e := loadPhysicalProvision(o, dir, meta, node)
		if e != nil {
			return nodeclient.PhysicalHead{}, rebaselinePreparationFailed("physical_provision_unavailable", e)
		}
		if fresh.digest != cfg.digest {
			return nodeclient.PhysicalHead{}, rebaselinePreparationFailed("physical_provision_changed", nil)
		}
		return t.Status(ctx, physicalScope(c))
	}
	protector, err := physicalProtector(cfg.root)
	if err != nil {
		return rebaselinePreparedEnvelopes{}, rebaselinePreparationFailed("core_pq_protector_unavailable", err)
	}
	return prepareRebaselineEnvelopes(ctx, o, dir, cfg, protector, current, operationID, workspacePublic, time.Now)
}

// The concrete caller above obtains cfg/current from the existing verified
// native paths. This helper stages only an encrypted keyset; it cannot create
// a RebaselineProposal or authorize any operation at the provider.
func prepareRebaselineEnvelopes(ctx context.Context, o nodeOptions, dir *os.File, cfg loadedPhysical, protector pqwrap.Protector, current rebaselineHeadRead, operationID, workspacePublic string, now func() time.Time) (rebaselinePreparedEnvelopes, error) {
	fail := func(reason string, cause ...error) (rebaselinePreparedEnvelopes, error) {
		var c error
		if len(cause) > 0 {
			c = cause[0]
		}
		return rebaselinePreparedEnvelopes{}, rebaselinePreparationFailed(reason, c)
	}
	if ctx.Err() != nil || current == nil || now == nil || dir == nil || !recoveryFingerprint.MatchString(operationID) || !recoveryFingerprint.MatchString(cfg.digest) {
		return fail("preflight_arguments_invalid")
	}
	p, a, c := cfg.policy, cfg.root, cfg.policy.Remote.Chain
	dstat, e := dir.Stat()
	ps, e2 := os.Stat(o.state)
	if e != nil || e2 != nil || !os.SameFile(dstat, ps) || dir.Name() != o.state || !canonicalNodePath(o.state) ||
		dstat.Mode().Perm() != 0700 || a.State != o.state || a.Credential != o.credential || a.Workspace != c.Workspace ||
		a.NodeID != c.Sender || c.Sender != c.Receiver || c.Dataset != "sqlite-db" || a.GraphID != c.GraphID ||
		!canonicalNodePath(a.LocalCustodyDir) || !recoveryFingerprint.MatchString(p.Remote.BaselineManifestSHA256) {
		return fail("state_or_anchor_mismatch")
	}
	custody, e := openNodeStateDirectory(a.LocalCustodyDir)
	if e != nil {
		return fail("local_custody_unavailable", e)
	}
	defer custody.Close()
	old, e := readPreparedBaselineEnvelope(o.state, a.Workspace, a.NodeID)
	if e != nil {
		return fail("original_local_envelope_unreadable", e)
	}
	defer clear(old.Ciphertext)
	oldWS, e := readPreparedEnvelopeMode(o.state, a.Workspace, a.NodeID, true)
	if e != nil {
		return fail("original_workspace_envelope_unreadable", e)
	}
	defer clear(oldWS.Ciphertext)
	if old.Intent.KeyID != p.Remote.BaselineKeyID || old.Intent.KeyEpoch != p.Remote.BaselineKeyEpoch ||
		old.Intent.EnvelopeSHA256 != p.Remote.BaselineEnvelopeSHA256 ||
		old.Intent.RecoveryFingerprint != p.Remote.RecoveryFingerprint || oldWS.Intent.KeyID != old.Intent.KeyID ||
		oldWS.Intent.KeyEpoch != old.Intent.KeyEpoch || oldWS.Intent.RecoveryFingerprint == old.Intent.RecoveryFingerprint ||
		oldWS.Intent.EnvelopeSHA256 == old.Intent.EnvelopeSHA256 {
		return fail("original_envelopes_not_bound_to_physical_policy")
	}
	// Re-use the pinned source recovery public/private pair and the exact
	// already retained workspace fingerprint. A caller path grants no trust.
	localPublic := filepath.Join(a.LocalCustodyDir, localRecoveryPublic)
	localPrivate := filepath.Join(a.LocalCustodyDir, localRecoveryPrivate)
	if !canonicalNodePath(workspacePublic) || !nodePathsDisjoint(workspacePublic, o.state) || !nodePathsDisjoint(workspacePublic, o.credential) || workspacePublic == localPublic || workspacePublic == localPrivate {
		return fail("workspace_recovery_path_invalid")
	}
	for _, pin := range []struct{ path, fingerprint string }{{localPublic, old.Intent.RecoveryFingerprint}, {workspacePublic, oldWS.Intent.RecoveryFingerprint}} {
		pub, e := nodeRead(pin.path, 4096)
		if e != nil {
			return fail("recovery_public_key_unreadable", e)
		}
		match := provisioningHash(pub) == pin.fingerprint
		clear(pub)
		if !match {
			return fail("recovery_public_key_fingerprint_mismatch")
		}
	}
	head, e := current(ctx)
	if e != nil || ctx.Err() != nil {
		return fail("current_physical_head_unavailable", errors.Join(e, ctx.Err()))
	}
	if head.Generation < 1 || head.Generation > sqlitepages.PhysicalGenerationLimit || !recoveryFingerprint.MatchString(head.ReceiptSHA256) || (head.Generation == 1 && head.ReceiptSHA256 != c.RootReceiptSHA256) {
		return fail("current_physical_head_invalid")
	}
	epoch := max(old.Intent.KeyEpoch, c.KeyEpoch)
	policyEpoch := max(p.Remote.BaselinePolicyEpoch, c.PolicyEpoch)
	if epoch == ^uint32(0) || policyEpoch >= (1<<53)-1 {
		return fail("key_or_policy_epoch_exhausted")
	}
	issued := now().Unix()
	expires := issued + snapshotstream.StagedBaselineWindowMaxSeconds
	if p.Remote.ExpiresAt < expires {
		expires = p.Remote.ExpiresAt
	}
	if issued <= 0 || expires <= issued {
		return fail("physical_policy_expired")
	}
	wanted := rebaselinePreparation{rebaselinePreparationFormat, operationID, a.Workspace, a.NodeID, a.GraphID,
		p.Remote.BaselineManifestSHA256, cfg.digest, c, head, "rb-" + operationID, "rb-data-" + operationID, epoch + 1,
		policyEpoch + 1, "rb-delta-" + operationID, epoch + 1, old.Intent.RecoveryFingerprint, oldWS.Intent.RecoveryFingerprint, issued, expires}
	// Exactly one protected operation selection at a time. Retrying preserves
	// original expiry; stale/changed operation is rejected, never overwritten.
	attempt, selectionErr := resolveRebaselineAttempt(o.state, cfg)
	if selectionErr != nil && !os.IsNotExist(selectionErr) {
		return fail("linked_attempt_unresolved", selectionErr)
	}
	if selectionErr == nil && attempt.PreviousPreparation != nil {
		prior := attempt.PreviousPreparation
		if drift := rebaselinePreparationDrift(wanted, *prior); drift != "" {
			return fail("linked_prior_attempt_" + drift)
		}
		if wanted.IssuedAt < prior.ExpiresAt {
			return fail("linked_prior_attempt_not_expired")
		}
	}
	selectionPath, e := rebaselineOperationDirectory(o.state, cfg, operationID)
	if e != nil {
		return fail("operation_not_current_linked_attempt", e)
	}
	selectionDir := dir
	if selectionPath != o.state {
		selectionDir, e = openNodeStateDirectory(selectionPath)
		if e != nil {
			return fail("operation_directory_unavailable", e)
		}
		defer selectionDir.Close()
	}
	selection := filepath.Join(selectionPath, rebaselinePreparationFile)
	if raw, e := nodeRead(selection, 32<<10); e == nil {
		defer clear(raw)
		var saved rebaselinePreparation
		if !decodeCanonicalBaseline(raw, &saved) {
			return fail("retained_selection_malformed")
		}
		if saved.ExpiresAt <= issued {
			return fail("retained_selection_expired")
		}
		if saved.IssuedAt > issued {
			return fail("retained_selection_issued_in_future")
		}
		wanted.IssuedAt, wanted.ExpiresAt = saved.IssuedAt, saved.ExpiresAt
		if wanted != saved {
			drift := rebaselinePreparationDrift(wanted, saved)
			if drift == "" {
				drift = "operation_fields_changed"
			}
			return fail("retained_selection_" + drift)
		}
		if saved.ExpiresAt > p.Remote.ExpiresAt || saved.ExpiresAt-saved.IssuedAt > snapshotstream.StagedBaselineWindowMaxSeconds {
			return fail("retained_selection_outside_policy_window")
		}
	} else if !os.IsNotExist(e) {
		return fail("retained_selection_unreadable", e)
	} else {
		body, e := json.Marshal(wanted)
		if e != nil || nodePublish(selectionDir, rebaselinePreparationFile, body) != nil {
			return fail("selection_publish_failed", e)
		}
	}
	childPath := filepath.Join(o.state, "rebaseline-"+operationID)
	if e := os.Mkdir(childPath, 0700); e != nil && !os.IsExist(e) {
		return fail("operation_child_create_failed", e)
	}
	child, e := openNodeStateDirectory(childPath)
	if e != nil {
		return fail("operation_child_unavailable", e)
	}
	defer child.Close()
	if e = dir.Sync(); e != nil {
		return fail("state_sync_failed", e)
	}
	cand := nodeOptions{state: childPath, credential: o.credential, recoveryPublic: localPublic, recoveryFingerprint: wanted.LocalRecoveryFingerprint, envelopeKeyID: wanted.KeyID, envelopeEpoch: uint(wanted.KeyEpoch)}
	if e = prepareNativeBaselineEnvelope(cand, child, a.Workspace, a.NodeID, io.Discard); e != nil {
		return fail("fresh_local_envelope_failed", e)
	}
	cand.workspaceRecovery = true
	cand.recoveryPublic = workspacePublic
	cand.recoveryFingerprint = wanted.WorkspaceRecoveryFingerprint
	cand.sourceRecoveryPrivate = localPrivate
	if e = prepareNativeBaselineEnvelope(cand, child, a.Workspace, a.NodeID, io.Discard); e != nil {
		return fail("fresh_workspace_envelope_failed", e)
	}
	local, e := readPreparedBaselineEnvelope(childPath, a.Workspace, a.NodeID)
	if e != nil {
		return fail("fresh_local_envelope_unreadable", e)
	}
	defer clear(local.Ciphertext)
	ws, e := readPreparedEnvelopeMode(childPath, a.Workspace, a.NodeID, true)
	if e != nil {
		return fail("fresh_workspace_envelope_unreadable", e)
	}
	defer clear(ws.Ciphertext)
	if local.Intent.KeyID != wanted.KeyID || ws.Intent.KeyID != wanted.KeyID || local.Intent.KeyEpoch != wanted.KeyEpoch ||
		ws.Intent.KeyEpoch != wanted.KeyEpoch || local.Intent.RecoveryFingerprint != wanted.LocalRecoveryFingerprint ||
		ws.Intent.RecoveryFingerprint != wanted.WorkspaceRecoveryFingerprint ||
		local.Intent.EnvelopeSHA256 == ws.Intent.EnvelopeSHA256 || local.Intent.EnvelopeSHA256 == old.Intent.EnvelopeSHA256 ||
		ws.Intent.EnvelopeSHA256 == oldWS.Intent.EnvelopeSHA256 {
		return fail("fresh_envelopes_not_bound_to_operation")
	}
	// Prepare a distinct delta key under the same independent local recipient
	// and exact core PQ protector. The old verified physical key remains intact.
	recovery, e := readPinnedRecoveryKey(localPrivate, wanted.LocalRecoveryFingerprint)
	if e != nil {
		return fail("local_recovery_private_key_unavailable", e)
	}
	if !protector.Enabled() {
		return fail("core_pq_protector_disabled")
	}
	oldDelta, e := readPhysicalKey(o.state, a.Workspace, a.NodeID, protector, recovery)
	if e != nil {
		return fail("original_delta_key_unreadable", e)
	}
	defer clear(oldDelta.Envelope.Ciphertext)
	defer clear(oldDelta.LocalWrapped)
	if oldDelta.Envelope.Intent.KeyID != c.KeyID || oldDelta.Envelope.Intent.KeyEpoch != c.KeyEpoch || oldDelta.Envelope.Intent.EnvelopeSHA256 != p.Remote.DeltaEnvelopeSHA256 || provisioningHash(oldDelta.LocalWrapped) != p.LocalWrappedSHA256 {
		return fail("original_delta_key_not_bound_to_physical_policy")
	}
	deltaOptions := cand
	deltaOptions.envelopeKeyID = wanted.DeltaKeyID
	deltaOptions.envelopeEpoch = uint(wanted.DeltaKeyEpoch)
	delta, e := preparePhysicalKeyInState(deltaOptions, child, a.Workspace, a.NodeID, local, protector, recovery)
	if e != nil {
		return fail("fresh_delta_key_failed", e)
	}
	defer clear(delta.Envelope.Ciphertext)
	defer clear(delta.LocalWrapped)
	oldKey, e := snapshotstream.OpenDeltaKeyLocally(oldDelta.Envelope.scope().KeyScope, oldDelta.LocalWrapped, protector)
	if e != nil {
		return fail("original_delta_key_unopenable", e)
	}
	defer clear(oldKey)
	freshKey, e := snapshotstream.OpenDeltaKeyLocally(delta.Envelope.scope().KeyScope, delta.LocalWrapped, protector)
	if e != nil {
		return fail("fresh_delta_key_unopenable", e)
	}
	defer clear(freshKey)
	if subtle.ConstantTimeCompare(oldKey, freshKey) == 1 || delta.Envelope.Intent.EnvelopeSHA256 == oldDelta.Envelope.Intent.EnvelopeSHA256 || provisioningHash(delta.LocalWrapped) == provisioningHash(oldDelta.LocalWrapped) {
		return fail("fresh_delta_key_not_distinct")
	}
	// Recheck independently current authority after durable encrypted local
	// stage. Revocation or head movement leaves inert local ciphertext only.
	latest, e := current(ctx)
	if e != nil || ctx.Err() != nil {
		return fail("current_physical_head_unavailable_after_stage", errors.Join(e, ctx.Err()))
	}
	if latest != head {
		return fail("physical_head_moved_during_preparation")
	}
	if now().Unix() >= wanted.ExpiresAt {
		return fail("operation_expired_during_preparation")
	}
	return rebaselinePreparedEnvelopes{wanted, local.Intent.EnvelopeSHA256, ws.Intent.EnvelopeSHA256, delta.Envelope.Intent.EnvelopeSHA256, provisioningHash(delta.LocalWrapped), ""}, nil
}
