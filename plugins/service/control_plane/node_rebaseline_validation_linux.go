//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshot"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
	"golang.org/x/sys/unix"
)

// Private staged-only transport. The eventual ingress must independently
// authenticate every exact request with the existing enrolled proof-v1/session
// and check durable staged grant+recipient envelope membership. No old Join
// permit, preview/import endpoint, generic object path or provider writes.
type rebaselineValidationTransport interface {
	ReadRebaselineValidationManifest(context.Context, nodeclient.VerifiedRebaselineValidationPermit) (nodeclient.JoinR2Manifest, error)
	ReadRebaselineValidationEnvelope(context.Context, nodeclient.VerifiedRebaselineValidationPermit) ([]byte, error)
	ReadRebaselineValidationChunk(context.Context, nodeclient.VerifiedRebaselineValidationPermit, snapshotstream.ImmutableChunkRequest) ([]byte, error)
}

var _ rebaselineValidationTransport = (*nodeclient.Session)(nil)

// A single bounded tick downloads only exact staged immutable ciphertext,
// retains no plaintext, and attests only after independent SQLite validation,
// checked scratch deletion and a fresh durable grant/manifest readback.
// It has no live database path, import marker, source write or backup policy
// activation capability. The caller must resume the existing enrolled session.
func validateRebaselineDetachedTick(ctx context.Context, s pairingStatus, t r2JoinTrust, permit nodeclient.VerifiedRebaselineValidationPermit, session *nodeclient.Session,
	transport rebaselineValidationTransport, scratchRoot string) (*nodeclient.SignedRebaselineDetachedValidation, string, error) {
	b := permit.Body()
	if transport == nil || !session.MatchesRebaselineValidator(permit, time.Now()) || t.Node != s.NodeID || b.Validator.NodeID != s.NodeID || !nodeclient.ValidatorModeMatches(b.Validator.Mode, b.SourceNode, s.NodeID) ||
		b.Workspace != s.Workspace || b.Workspace != t.Workspace || b.GraphID != t.Graph || b.Validator.RecoveryFingerprint != t.RecoveryFingerprint {
		why := "session does not match the permit validator"
		switch {
		case transport == nil:
			why = "no validation transport"
		case t.Node != s.NodeID || b.Validator.NodeID != s.NodeID:
			why = fmt.Sprintf("validator node: trust %s, device %s, permit %s", t.Node, s.NodeID, b.Validator.NodeID)
		case b.Workspace != s.Workspace || b.Workspace != t.Workspace:
			why = fmt.Sprintf("workspace: permit %s, device %s, trust %s", b.Workspace, s.Workspace, t.Workspace)
		case b.GraphID != t.Graph:
			why = fmt.Sprintf("graph: permit %s, trust %s", b.GraphID, t.Graph)
		case b.Validator.RecoveryFingerprint != t.RecoveryFingerprint:
			why = "recovery fingerprint differs from the validation trust"
		case !nodeclient.ValidatorModeMatches(b.Validator.Mode, b.SourceNode, s.NodeID):
			why = "validator mode " + b.Validator.Mode
		}
		return nil, "Detached validator identity mismatch", fmt.Errorf("rebaseline_validator_identity_mismatch: %s: %w", why, errJoinR2Native)
	}
	remote, e := transport.ReadRebaselineValidationManifest(ctx, permit)
	if e != nil {
		return nil, "Waiting for exact staged manifest", e
	}
	m := remote.Manifest
	intent := r2JoinIntent(m)
	if m.Workspace != b.Workspace || m.Sender != b.SourceNode || m.Receiver != b.SourceNode || m.Dataset != "all" || m.GraphID != b.GraphID ||
		m.SnapshotID != b.SnapshotID || m.KeyID != b.KeyID || m.Generation != b.Generation || m.KeyEpoch != b.KeyEpoch || m.PolicyEpoch != b.PolicyEpoch || remote.EnvelopeDigest != b.RecipientEnvelopeSHA256 {
		return nil, "Staged manifest scope mismatch", errJoinR2Native
	}
	rawKey, e := nodeRead(t.ReceiptPublicPath, 4096)
	if e != nil {
		return nil, "Receipt authority unavailable", e
	}
	parsed, e := x509.ParsePKIXPublicKey(rawKey)
	if e != nil {
		return nil, "Receipt authority invalid", e
	}
	receiptPin, ok := parsed.(*ecdsa.PublicKey)
	receiptJSON, e := json.Marshal(remote.Receipt)
	receiptHash := sha256.Sum256(receiptJSON)
	if e != nil || hex.EncodeToString(receiptHash[:]) != b.ReceiptSHA256 {
		return nil, "Staged receipt digest mismatch", errJoinR2Native
	}
	if !ok || snapshotstream.VerifyHistoricalChunkReceipt(receiptPin, intent, m, b.ManifestSHA256, &remote.Receipt) != nil {
		return nil, "Staged receipt verification failed", errJoinR2Native
	}
	home, e := os.UserHomeDir()
	if e != nil {
		return nil, "Validator cache unavailable", e
	}
	cachePath := filepath.Join(home, ".local", "share", "wick-control-plane", "rebaseline-validation", b.OperationID)
	if !nodePathsDisjoint(cachePath, s.State) || !nodePathsDisjoint(cachePath, s.Credential) || !nodePathsDisjoint(cachePath, t.PermitDirectory) {
		return nil, "Validator cache path invalid", errJoinR2Native
	}
	cacheDir, e := privatePairParent(home, cachePath)
	if e != nil {
		return nil, "Validator cache unavailable", e
	}
	defer cacheDir.Close()
	const resultFile = "detached-result.json"
	if raw, readErr := nodeRead(filepath.Join(cachePath, resultFile), 4096); readErr == nil {
		result, e := session.VerifyRetainedRebaselineDetachedValidation(permit, raw, time.Now())
		if e != nil {
			return nil, "Retained detached proof mismatch", e
		}
		if ctx.Err() != nil {
			return nil, "Detached validation cancelled", ctx.Err()
		}
		return &result, "Detached SQLite already verified · acknowledgement pending", nil
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return nil, "Retained detached proof unreadable", readErr
	}
	cache, e := snapshotstream.NewJoinChunkCache(cachePath, intent, m, b.ManifestSHA256)
	if e != nil {
		return nil, "Validator cache invalid", e
	}
	count, verified, missing, e := cache.Scan(ctx)
	if e != nil {
		return nil, "Validator cache integrity failed", e
	}
	var disk unix.Statfs_t
	if unix.Fstatfs(int(cacheDir.Fd()), &disk) != nil || int64(disk.Bavail)*disk.Bsize < m.CipherBytes+(m.CipherBytes-verified)+(64<<20) {
		return nil, "Waiting for private validator disk space", errJoinR2Native
	}
	authorize := func(ctx context.Context) error {
		if ctx.Err() != nil || !permit.ValidAt(time.Now()) {
			return errJoinR2Native
		}
		return nil
	}
	open := func(ctx context.Context, k snapshotstream.ImmutableChunkRequest) (io.ReadCloser, error) {
		if e := authorize(ctx); e != nil {
			return nil, e
		}
		data, e := transport.ReadRebaselineValidationChunk(ctx, permit, k)
		if e != nil {
			return nil, e
		}
		return io.NopCloser(bytes.NewReader(data)), nil
	}
	progress := func() string {
		return fmt.Sprintf("Detached validation download · %d/%d verified chunks · %d/%d bytes", count, len(m.ChunkSHA256s), verified, m.CipherBytes)
	}
	if bt, ok := transport.(rebaselineValidationBulkTransport); ok && len(missing) > 0 {
		run := validationBulkStart(b.OperationID, func(bulkCtx context.Context) error {
			return validationBulkDownload(bulkCtx, bt, permit, cache, missing, authorize)
		})
		if run != nil {
			select {
			case <-run.done:
				// A Gate without the bulk route falls through to per-chunk reads.
				if run.err != nil && !errors.Is(run.err, errValidationBulkUnsupported) {
					return nil, progress() + " · bulk download failed, retrying", run.err
				}
				if count, verified, missing, e = cache.Scan(ctx); e != nil {
					return nil, "Validator cache integrity failed", e
				}
			case <-ctx.Done():
				return nil, progress() + " · bulk download running", nil
			}
		}
	}
	if len(missing) > 0 {
		download, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		for _, k := range missing[:min(len(missing), 24)] {
			if _, e = cache.Step(download, k, authorize, open); e != nil {
				return nil, progress(), e
			}
			count++
			verified += min(int64(snapshotstream.ChunkBytes), m.CipherBytes-int64(k)*snapshotstream.ChunkBytes)
		}
	}
	if count != len(m.ChunkSHA256s) {
		return nil, progress(), nil
	}
	envelope, e := transport.ReadRebaselineValidationEnvelope(ctx, permit)
	if e != nil {
		return nil, "Waiting for staged recipient recovery envelope", e
	}
	defer clear(envelope)
	private, e := r2JoinRecovery(t)
	if e != nil {
		return nil, "Validator recovery key unavailable", e
	}
	scope := snapshotstream.KeyEnvelopeScope{Purpose: "snapshot", EnvelopeSHA256: b.RecipientEnvelopeSHA256, KeyScope: snapshotstream.ChunkKeyScope{
		Workspace: b.Workspace, Dataset: "all", Sender: b.SourceNode, Receiver: b.Validator.NodeID, KeyID: b.KeyID, KeyEpoch: b.KeyEpoch, RecoveryFingerprint: b.Validator.RecoveryFingerprint}}
	bundle, e := snapshotstream.OpenSnapshotRecoveryEnvelope(scope, envelope, private)
	if e != nil {
		return nil, "Validator recovery envelope rejected", e
	}
	codec, e := snapshotstream.New(bundle, m.PlainBytes)
	if e != nil {
		return nil, "Validator snapshot codec unavailable", e
	}
	plain, cleanup, e := r2JoinScratchChecked(scratchRoot, m.PlainBytes)
	if e != nil {
		return nil, "Waiting for protected validator scratch", e
	}
	// No consumer gets the detached path. The actual native verifier checks
	// exact receipt, all ciphertext, AEAD, complete schema, SQLite integrity and
	// foreign keys. Callback does only the original grant readback.
	cleaned := false
	defer func() {
		if !cleaned {
			_ = cleanup()
		}
	}()
	req := snapshotstream.ChunkRestoreRequest{Intent: intent, CipherDir: cachePath, PlainScratch: plain}
	validateErr := snapshot.WithVerifiedJoinSQLite(ctx, codec, req, m, &remote.Receipt, receiptPin, time.Now, b.SchemaSHA256, b.ReceiptSHA256,
		func(ctx context.Context, _ snapshotstream.ChunkRestoreRequest, d string) error {
			if d != b.ManifestSHA256 {
				return errJoinR2Native
			}
			return authorize(ctx)
		},
		cache.Open, func(ctx context.Context, _ string, d string, recheck func() error) error {
			if d != b.ManifestSHA256 || recheck() != nil {
				return errJoinR2Native
			}
			current, e := transport.ReadRebaselineValidationManifest(ctx, permit)
			if e != nil || !reflect.DeepEqual(current, remote) {
				return errJoinR2Native
			}
			return recheck()
		})
	cleanupErr := cleanup()
	cleaned = cleanupErr == nil
	if e = errors.Join(validateErr, cleanupErr); e != nil {
		return nil, "Detached SQLite validation or scratch cleanup failed", e
	}
	// Only now can the separately enrolled validator sign the narrow proof.
	// Fresh private manifest authorization after cleanup prevents stale grant.
	current, e := transport.ReadRebaselineValidationManifest(ctx, permit)
	if e != nil || !reflect.DeepEqual(current, remote) || authorize(ctx) != nil {
		return nil, "Detached validation grant changed", errJoinR2Native
	}
	proof, e := session.SignRebaselineDetachedValidation(permit, time.Now())
	if e != nil {
		return nil, "Detached validator proof signing failed", e
	}
	raw, e := json.Marshal(proof)
	if e != nil {
		return nil, "Detached proof encoding failed", e
	}
	if authorize(ctx) != nil {
		return nil, "Detached proof authorization expired", errJoinR2Native
	}
	if e = nodePublish(cacheDir, resultFile, raw); e != nil {
		return nil, "Detached proof persistence failed", e
	}
	if authorize(ctx) != nil {
		return nil, "Detached proof authorization expired", errJoinR2Native
	}
	return &proof, "Detached SQLite verified and scratch removed", nil
}
