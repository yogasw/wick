//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshot"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/sqlitepages"
)

const physicalLocalFile = "physical-provisioning.json"
const physicalRecoveryStageFile = "physical-recovery-stage.json"
const physicalLocalFormat = "wick-control-plane-physical-provisioning-v1"
const physicalLocalDomain = "wick/control-plane-physical-provisioning/v1\x00"
const physicalRemoteDomain = "wick/physical-delta-policy/v1\x00"

// The remote policy uses the same exact canonical field order as Security.
// Separate local owner signature binds protected filesystem identities and
// local PQ wrapper to this one exact already verified baseline/delta chain.
type physicalRemotePolicy struct {
	Chain                  nodeclient.PhysicalChain `json:"chain"`
	BaselineManifestSHA256 string                   `json:"baselineManifestSHA256"`
	BaselineKeyID          string                   `json:"baselineKeyId"`
	BaselineKeyEpoch       uint32                   `json:"baselineKeyEpoch"`
	BaselinePolicyEpoch    uint64                   `json:"baselinePolicyEpoch"`
	RecoveryFingerprint    string                   `json:"recoveryFingerprint"`
	BaselineEnvelopeSHA256 string                   `json:"baselineEnvelopeSHA256"`
	DeltaEnvelopeSHA256    string                   `json:"deltaEnvelopeSHA256"`
	MaxCipherBytes         int64                    `json:"maxCipherBytes"`
	IssuedAt               int64                    `json:"issuedAt"`
	ExpiresAt              int64                    `json:"expiresAt"`
}
type physicalLocalPolicy struct {
	Format                string               `json:"format"`
	Remote                physicalRemotePolicy `json:"remote"`
	RemoteSignature       string               `json:"remote_signature"`
	Source                nodeBaselinePolicy   `json:"source"`
	ReceiptPublicPath     string               `json:"receipt_public_path"`
	LocalWrappedSHA256    string               `json:"local_wrapped_sha256"`
	JournalDir            string               `json:"journal_dir"`
	MaxChangedBytes       int64                `json:"max_changed_bytes"`
	RequestIntervalMillis int64                `json:"request_interval_millis"`
}
type signedPhysicalLocal struct {
	OwnerPublicDER []byte          `json:"owner_public_der"`
	Policy         json.RawMessage `json:"policy"`
	Signature      []byte          `json:"signature"`
}
type loadedPhysical struct {
	state    string
	policy   physicalLocalPolicy
	prepared nativePhysicalKey
	root     baselineRootAnchor
	owner    *ecdsa.PublicKey
	receipt  *ecdsa.PublicKey
	digest   string
	baseline snapshot.PreparedFullBaseline
	ack      nodeBaselineAck
}

func physicalScope(c nodeclient.PhysicalChain) sqlitepages.DeltaScope {
	return sqlitepages.DeltaScope{Workspace: c.Workspace, Sender: c.Sender, Receiver: c.Receiver, Dataset: c.Dataset, KeyID: c.KeyID, KeyEpoch: c.KeyEpoch, RootReceiptSHA256: c.RootReceiptSHA256, PreviousReceiptSHA256: c.RootReceiptSHA256, Generation: 1}
}

func verifyPhysicalProvision(o nodeOptions, dir *os.File, meta nodePinned, nodeID string, raw []byte) (loadedPhysical, error) {
	var bad loadedPhysical
	a, err := readBaselineRootAnchor(o)
	if err != nil || a.Workspace != meta.Workspace || a.NodeID != nodeID || a.MachineOrigin != meta.Origin || a.CustodyMode != baselineLocalMode || !localCustodyDirValid(a.LocalCustodyDir) || verifyLocalCorePins(a) != nil {
		return bad, errPhysicalProvision
	}
	return verifyPhysicalProvisionInState(o, a, dir, raw)
}

// The root anchor is always read from the enrolled parent. A narrowly
// verified rebaseline selector may choose its deterministic protected child;
// the original local policy and journal remain unchanged.
func verifyPhysicalProvisionInState(o nodeOptions, a baselineRootAnchor, dir *os.File, raw []byte) (loadedPhysical, error) {
	var bad loadedPhysical
	if dir == nil || !validBaselineAnchor(a, o) || !localCustodyDirValid(a.LocalCustodyDir) || verifyLocalCorePins(a) != nil {
		return bad, errPhysicalProvision
	}
	state := dir.Name()
	ds, e := dir.Stat()
	ps, e2 := os.Stat(state)
	if e != nil || e2 != nil || !os.SameFile(ds, ps) || !canonicalNodePath(state) || ds.Mode().Perm() != 0700 ||
		(state != o.state && (filepath.Dir(state) != o.state || !strings.HasPrefix(filepath.Base(state), "rebaseline-") || !recoveryFingerprint.MatchString(strings.TrimPrefix(filepath.Base(state), "rebaseline-")))) {
		return bad, errPhysicalProvision
	}
	var signed signedPhysicalLocal
	var p physicalLocalPolicy
	if !decodeCanonicalBaseline(raw, &signed) || !decodeCanonicalBaseline(signed.Policy, &p) || p.Format != physicalLocalFormat {
		return bad, errPhysicalProvision
	}
	owner, err := pinnedProvisioningPublic(signed.OwnerPublicDER, a.OwnerFingerprint)
	if err != nil || !verifyProvisioningSignature(owner, physicalLocalDomain, signed.Policy, signed.Signature) {
		return bad, errPhysicalProvision
	}
	rem := p.Remote
	c := rem.Chain
	now := time.Now().Unix()
	if c.Workspace != a.Workspace || c.Sender != a.NodeID || c.Receiver != a.NodeID || c.Dataset != "sqlite-db" || c.GraphID != a.GraphID ||
		!syncReference.MatchString(c.KeyID) || c.KeyID == rem.BaselineKeyID || c.KeyEpoch < 1 || c.PolicyEpoch < 1 || c.PolicyEpoch > (1<<53)-1 ||
		!recoveryFingerprint.MatchString(c.RootReceiptSHA256) || !recoveryFingerprint.MatchString(rem.BaselineManifestSHA256) ||
		!recoveryFingerprint.MatchString(rem.RecoveryFingerprint) || !recoveryFingerprint.MatchString(rem.BaselineEnvelopeSHA256) || !recoveryFingerprint.MatchString(rem.DeltaEnvelopeSHA256) ||
		rem.BaselineEnvelopeSHA256 == rem.DeltaEnvelopeSHA256 || rem.IssuedAt <= 0 || rem.IssuedAt > now || rem.ExpiresAt <= now || rem.ExpiresAt-rem.IssuedAt > 30*24*60*60 ||
		rem.MaxCipherBytes < 1024 || rem.MaxCipherBytes > 8<<20 || p.MaxChangedBytes < 512 || p.MaxChangedBytes > rem.MaxCipherBytes/2 ||
		p.RequestIntervalMillis < 4000 || p.RequestIntervalMillis > 60000 || p.JournalDir != filepath.Join(state, "physical-chain") || !canonicalNodePath(p.ReceiptPublicPath) {
		return bad, errPhysicalProvision
	}
	canonical, err := json.Marshal(rem)
	if err != nil {
		return bad, errPhysicalProvision
	}
	sig, err := base64.RawURLEncoding.Strict().DecodeString(p.RemoteSignature)
	h := sha256.Sum256(append([]byte(physicalRemoteDomain), canonical...))
	if err != nil || len(sig) != 64 || base64.RawURLEncoding.EncodeToString(sig) != p.RemoteSignature || !ecdsa.Verify(owner, h[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		return bad, errPhysicalProvision
	}
	// The historical baseline upload permission may have expired. The new
	// exact physical owner signature independently authorizes the same
	// source identity; it never enables or creates a new full upload.
	source := p.Source
	source.IssuedAt = now - 1
	source.ExpiresAt = now + 1
	if validateLocalBaselinePolicy(o, a.Workspace, a.NodeID, source) != nil || p.Source.CustodyMode != baselineLocalMode || !p.Source.LocalLossAccepted ||
		source.GraphID != a.GraphID || source.RemotePolicyEpoch != rem.BaselinePolicyEpoch || source.Capture.Generation != 1 || source.Capture.KeyEpoch != rem.BaselineKeyEpoch ||
		source.Capture.Scope.KeyID != rem.BaselineKeyID || source.RecoveryFingerprint != rem.RecoveryFingerprint || source.EnvelopeSHA256 != rem.BaselineEnvelopeSHA256 ||
		source.TransportEndpoint != a.MachineOrigin+"/v1/chunks" || p.MaxChangedBytes > source.Capture.MaxPlainBytes ||
		exactProductionSource(source) != nil {
		return bad, errPhysicalProvision
	}
	receipt, err := readPinnedBaselinePublic(p.ReceiptPublicPath, source.ReceiptFingerprint)
	if err != nil {
		return bad, errPhysicalProvision
	}
	j, err := baselineJournal(dir, p.Source)
	if err != nil {
		return bad, err
	}
	prepared, ack, err := readAcknowledgedBaseline(j, p.Source, receipt)
	if err != nil || prepared.ManifestSHA256 != rem.BaselineManifestSHA256 {
		return bad, errPhysicalProvision
	}
	r, err := json.Marshal(ack.Receipt)
	if err != nil || provisioningHash(r) != c.RootReceiptSHA256 {
		return bad, errPhysicalProvision
	}
	keyAnchor := a
	keyAnchor.State = state
	key, err := readPinnedPhysicalKey(state, a.Workspace, a.NodeID, keyAnchor)
	if err != nil {
		return bad, err
	}
	i := key.Envelope.Intent
	if i.KeyID != c.KeyID || i.KeyEpoch != c.KeyEpoch || i.EnvelopeSHA256 != rem.DeltaEnvelopeSHA256 || i.RecoveryFingerprint != rem.RecoveryFingerprint ||
		provisioningHash(key.LocalWrapped) != p.LocalWrappedSHA256 {
		return bad, errPhysicalProvision
	}
	return loadedPhysical{state: state, policy: p, prepared: key, root: a, owner: owner, receipt: receipt, digest: provisioningHash(raw), baseline: prepared, ack: ack}, nil
}
func loadOriginalPhysicalProvision(o nodeOptions, dir *os.File, meta nodePinned, nodeID string) (loadedPhysical, error) {
	raw, err := nodeRead(filepath.Join(o.state, physicalLocalFile), productionBundleLimit)
	if err != nil {
		return loadedPhysical{}, errPhysicalProvision
	}
	defer clear(raw)
	return verifyPhysicalProvision(o, dir, meta, nodeID, raw)
}
func loadPhysicalProvision(o nodeOptions, dir *os.File, meta nodePinned, nodeID string) (loadedPhysical, error) {
	raw, err := nodeRead(filepath.Join(o.state, rebaselineActiveFile), rebaselineActiveLimit)
	if os.IsNotExist(err) {
		return loadOriginalPhysicalProvision(o, dir, meta, nodeID)
	}
	if err != nil {
		return loadedPhysical{}, errPhysicalProvision
	}
	defer clear(raw)
	var selection nodeclient.RebaselineSourceActivation
	if !decodeCanonicalBaseline(raw, &selection) {
		return loadedPhysical{}, errPhysicalProvision
	}
	old, err := loadOriginalPhysicalProvision(o, dir, meta, nodeID)
	if err != nil {
		return loadedPhysical{}, err
	}
	return verifyActiveRebaselineSource(o, old, selection)
}

func importPhysicalProvision(o nodeOptions, dir *os.File, meta nodePinned, nodeID string) error {
	if !canonicalNodePath(o.provisioningPackage) || !nodePathsDisjoint(o.provisioningPackage, o.state) || !nodePathsDisjoint(o.provisioningPackage, o.credential) {
		return errPhysicalProvision
	}
	raw, err := nodeRead(o.provisioningPackage, productionBundleLimit)
	if err != nil {
		return errPhysicalProvision
	}
	defer clear(raw)
	if _, err = verifyPhysicalProvision(o, dir, meta, nodeID, raw); err != nil {
		return err
	}
	if prior, e := nodeRead(filepath.Join(o.state, physicalLocalFile), productionBundleLimit); e == nil {
		defer clear(prior)
		if bytes.Equal(prior, raw) {
			return nil
		}
		return errPhysicalProvision
	} else if !os.IsNotExist(e) {
		return errPhysicalProvision
	}
	return nodePublish(dir, physicalLocalFile, raw)
}

// Recovery observation is diagnostic only. It never authorizes, verifies or
// changes a chain, and is read independently from receipt/checkpoint evidence.
func recordPhysicalRecoveryStage(dir *os.File, result error) error {
	stage := "setup-returned"
	if result != nil {
		stage = snapshotstream.RecoveryStage(result)
		if stage == "" {
			stage = "unverified"
		}
	}
	raw, err := json.Marshal(struct {
		Stage     string `json:"stage"`
		CheckedAt int64  `json:"checked_at"`
	}{stage, time.Now().Unix()})
	if err != nil {
		return err
	}
	return replacePhysicalMetadata(dir, physicalRecoveryStageFile, raw)
}

func runPhysicalNode(ctx context.Context, op string, o nodeOptions, dir *os.File, meta nodePinned, nodeID string, session *nodeclient.Session, db *sql.DB, out io.Writer) error {
	result := runPhysicalNodeImpl(ctx, op, o, dir, meta, nodeID, session, db, out)
	if op == "physical-sync-setup" {
		if err := recordPhysicalRecoveryStage(dir, result); err != nil {
			fmt.Fprintln(os.Stderr, "control_plane physical recovery observation unavailable")
		}
	}
	return result
}

func runPhysicalNodeImpl(ctx context.Context, op string, o nodeOptions, dir *os.File, meta nodePinned, nodeID string, session *nodeclient.Session, db *sql.DB, out io.Writer) error {
	pending, pendingErr := rebaselineSourcePending(o.state)
	if pendingErr != nil {
		return pendingErr
	}
	if pending {
		if op != "sync-supervisor" {
			return errRebaselinePending
		}
		resumeCtx, cancelResume := context.WithTimeout(ctx, rebaselineResumeLimit)
		err := resumeManagedRebaselineSource(resumeCtx, o, dir, meta, nodeID, session, out)
		cancelResume()
		if err != nil {
			// Never swallow the reason: log it and record it for
			// rebaseline-status ("blocking: <reason> ... step <name>").
			observeRebaselineSupervisorDetached(ctx, o, dir, meta, nodeID, rebaselineAtStep("resume-checks", err), os.Stderr)
			return errRebaselinePending
		}
	}
	cfg, err := loadPhysicalProvision(o, dir, meta, nodeID)
	if err != nil {
		return snapshotstream.AtRecoveryStage("local-policy", err)
	}
	activeDir := dir
	if cfg.state != dir.Name() {
		activeDir, err = openNodeStateDirectory(cfg.state)
		if err != nil {
			return snapshotstream.AtRecoveryStage("local-policy", err)
		}
		defer activeDir.Close()
	}
	p := cfg.policy
	c := p.Remote.Chain
	scope := physicalScope(c)
	max := p.Source.Capture.MaxPlainBytes
	wire := sqlitepages.PhysicalWirePolicy{GraphID: c.GraphID, Epoch: c.PolicyEpoch}
	journal := sqlitepages.Journal{Dir: p.JournalDir}
	transport, err := nodeclient.NewPhysicalDeltaTransport(session, wire, cfg.receipt)
	if err != nil {
		return snapshotstream.AtRecoveryStage("local-policy", err)
	}
	localCurrent := func(ctx context.Context) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		now, e := loadPhysicalProvision(o, dir, meta, nodeID)
		if e != nil || now.digest != cfg.digest {
			return errPhysicalProvision
		}
		return nil
	}
	// Share the existing machine limiter budget; no proof or sequence lock
	// while pacing. A changed local owner package stops this run.
	var last time.Time
	transport.BeforeRequest = func(ctx context.Context) error {
		delay := time.Duration(p.RequestIntervalMillis)*time.Millisecond - time.Since(last)
		if delay > 0 {
			timer := time.NewTimer(delay)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-timer.C:
			}
		}
		if err := localCurrent(ctx); err != nil {
			return err
		}
		last = time.Now()
		return nil
	}
	authorize := func(ctx context.Context) error {
		if err := localCurrent(ctx); err != nil {
			return err
		}
		_, err := transport.Status(ctx, scope)
		return err
	}
	unwrap := func(ctx context.Context) ([]byte, error) {
		if err := localCurrent(ctx); err != nil {
			return nil, err
		}
		protector, err := physicalProtector(cfg.root)
		if err != nil {
			return nil, err
		}
		return snapshotstream.OpenDeltaKeyLocally(cfg.prepared.Envelope.scope().KeyScope, cfg.prepared.LocalWrapped, protector)
	}
	receiptRaw, err := json.Marshal(cfg.ack.Receipt)
	if err != nil {
		return errPhysicalProvision
	}
	cipherHash, err := hex.DecodeString(cfg.baseline.Manifest.CipherSHA256)
	if err != nil || len(cipherHash) != 32 {
		return errPhysicalProvision
	}
	baseIdentity := sqlitepages.CipherIdentity{Bytes: cfg.baseline.Manifest.CipherBytes}
	copy(baseIdentity.SHA[:], cipherHash)
	verify := func(ctx context.Context, s sqlitepages.DeltaScope, image sqlitepages.Image, id sqlitepages.CipherIdentity, receipt []byte) error {
		if s.Workspace != scope.Workspace || s.Sender != scope.Sender || s.Receiver != scope.Receiver || s.Dataset != scope.Dataset || s.KeyID != scope.KeyID || s.KeyEpoch != scope.KeyEpoch || s.RootReceiptSHA256 != scope.RootReceiptSHA256 {
			return errPhysicalProvision
		}
		if s.Generation == 1 {
			if s != scope || id != baseIdentity || image.Size != cfg.baseline.Intent.Scope.PlainBytes || !bytes.Equal(receipt, receiptRaw) {
				return errPhysicalProvision
			}
			return snapshotstream.VerifyHistoricalChunkReceipt(cfg.receipt, cfg.baseline.Intent, cfg.baseline.Manifest, cfg.baseline.ManifestSHA256, &cfg.ack.Receipt)
		}
		return sqlitepages.VerifyPhysicalWireReceipt(ctx, s, id, wire, cfg.receipt, receipt)
	}
	chainReady := func(ctx context.Context) bool {
		if physicalScratchEmpty(p.Source) != nil || withCoordinatedCoreSourceLease(ctx, p.Source, func(c context.Context, check func(context.Context) error) error { return check(c) }) != nil {
			return false
		}
		key, e := unwrap(ctx)
		if e != nil {
			return false
		}
		defer clear(key)
		checkpoint, e := journal.Inspect(ctx, key, max, verify)
		if e != nil {
			return false
		}
		head, e := transport.Status(ctx, scope)
		if e != nil {
			return false
		}
		if checkpoint.Pending != nil && checkpoint.Pending.Identity.Bytes > p.Remote.MaxCipherBytes {
			return false
		}
		if head.Generation == checkpoint.Scope.Generation && head.ReceiptSHA256 == checkpoint.ReceiptSHA256 {
			return true
		}
		// Lost acknowledgement: only the exact retained pending ciphertext
		// may reconcile a remote head one ahead of the local checkpoint.
		if checkpoint.Pending == nil || head.Generation != checkpoint.Pending.Scope.Generation {
			return false
		}
		r, e := transport.Lookup(ctx, *checkpoint.Pending)
		return e == nil && len(r) > 0 && provisioningHash(r) == head.ReceiptSHA256
	}
	ready := func(ctx context.Context) bool {
		if !physicalRecoveryVerified(activeDir, cfg) || !chainReady(ctx) {
			return false
		}
		key, e := unwrap(ctx)
		if e != nil {
			return false
		}
		defer clear(key)
		checkpoint, e := journal.Inspect(ctx, key, max, verify)
		return e == nil && checkpoint.Scope.Generation < sqlitepages.PhysicalGenerationLimit
	}
	restoreCheck := func() (nodeclient.PhysicalHead, error) {
		if !chainReady(ctx) {
			return nodeclient.PhysicalHead{}, snapshotstream.AtRecoveryStage("chain-check", errPhysicalProvision)
		}
		head, e := verifyPhysicalRecovery(ctx, cfg, activeDir, session, transport, localCurrent, out)
		if e != nil {
			return head, snapshotstream.AtRecoveryStage("provider-recovery", e)
		}
		if e = recordPhysicalRecovery(activeDir, cfg, head); e != nil {
			return head, snapshotstream.AtRecoveryStage("recovery-marker", e)
		}
		return head, nil
	}
	if op == "physical-restore-check" {
		head, e := restoreCheck()
		if e != nil {
			return e
		}
		return reportPhysicalRecovery(out, head)
	}
	if op == "physical-sync-setup" {
		if physicalScratchEmpty(p.Source) != nil {
			return snapshotstream.AtRecoveryStage("scratch", errPhysicalProvision)
		}
		if err = os.Mkdir(p.JournalDir, 0700); err != nil && !os.IsExist(err) {
			return snapshotstream.AtRecoveryStage("journal-initialize", errPhysicalProvision)
		}
		if chainReady(ctx) {
			if ready(ctx) {
				_, err = fmt.Fprintln(out, "Existing physical delta root, encrypted checkpoint and detached R2 recovery verified.")
				return err
			}
			head, e := restoreCheck()
			if e != nil {
				return e
			}
			return reportPhysicalRecovery(out, head)
		}
		if _, err = os.Lstat(filepath.Join(p.JournalDir, "checkpoint.json")); !os.IsNotExist(err) {
			return snapshotstream.AtRecoveryStage("chain-check", errPhysicalProvision)
		}
		head, e := transport.Initialize(ctx, scope)
		if e != nil || head.Generation != 1 || head.ReceiptSHA256 != scope.RootReceiptSHA256 {
			return snapshotstream.AtRecoveryStage("chain-initialize", errPhysicalProvision)
		}
		original, e := readPreparedBaselineEnvelope(activeDir.Name(), meta.Workspace, nodeID)
		if e != nil || original.Intent.EnvelopeSHA256 != p.Remote.BaselineEnvelopeSHA256 {
			return snapshotstream.AtRecoveryStage("retained-envelope", errPhysicalProvision)
		}
		defer clear(original.Ciphertext)
		recovery, e := readPinnedRecoveryKey(filepath.Join(cfg.root.LocalCustodyDir, localRecoveryPrivate), p.Remote.RecoveryFingerprint)
		if e != nil {
			return snapshotstream.AtRecoveryStage("recovery-key", e)
		}
		local, e := unwrap(ctx)
		if e != nil {
			return snapshotstream.AtRecoveryStage("delta-key", e)
		}
		defer clear(local)
		remote, e := snapshotstream.OpenDeltaRecoveryEnvelope(cfg.prepared.Envelope.scope(), cfg.prepared.Envelope.Ciphertext, recovery)
		defer clear(remote)
		if e != nil || !bytes.Equal(local, remote) {
			return snapshotstream.AtRecoveryStage("delta-key", errPhysicalProvision)
		}
		boot := sqlitepages.HistoricalBootstrap{Journal: journal, Spool: p.Source.Capture.SpoolPath, Scratch: p.Source.Capture.Scratch, ExpectedSchema: p.Source.Capture.ExpectedSchema, Intent: cfg.baseline.Intent, Manifest: cfg.baseline.Manifest, ManifestSHA: cfg.baseline.ManifestSHA256, ReceiptSHA: scope.RootReceiptSHA256, Receipt: &cfg.ack.Receipt, Authority: cfg.receipt, Scope: scope, SnapshotEnvelope: original.scope(), DeltaEnvelope: cfg.prepared.Envelope.scope(), SnapshotCiphertext: original.Ciphertext, DeltaCiphertext: cfg.prepared.Envelope.Ciphertext, Recovery: recovery, MaxImageBytes: max, Authorize: authorize}
		if err = withCoordinatedCoreSourceLease(ctx, p.Source, func(c context.Context, check func(context.Context) error) error {
			if check(c) != nil {
				return snapshotstream.AtRecoveryStage("source-lease", errPhysicalProvision)
			}
			return sqlitepages.BootstrapHistorical(c, boot)
		}); err != nil {
			return snapshotstream.AtRecoveryStage("source-lease", err)
		}
		if !chainReady(ctx) {
			return snapshotstream.AtRecoveryStage("chain-check", errPhysicalProvision)
		}
		head, e = restoreCheck()
		if e != nil {
			return e
		}
		return reportPhysicalRecovery(out, head)
	}
	if op == "sync-status" {
		if !ready(ctx) {
			return errPhysicalProvision
		}
		_, err = fmt.Fprintln(out, "Native physical incremental sync preflight verified; no upload requested.")
		return err
	}
	// Best effort: without it the source still syncs, only read-only mirrors wait.
	if a, e := readRebaselineSourceAnchor(o, cfg, rebaselineSourceAnchorPath); e == nil {
		if tr, e := nodeclient.NewSessionKeyEnvelopeTransport(session); e == nil {
			if e = publishWorkspaceDeltaKey(ctx, dir, cfg.prepared.Envelope.Intent, a, unwrap, tr.Publish); e != nil {
				fmt.Fprintln(out, "Workspace delta key not published; read-only mirrors wait:", e)
			}
		}
	}
	runner := &sqlitepages.Runner{Journal: journal, Authorize: authorize, Unwrap: unwrap, Capture: func(c context.Context) (*os.File, func() error, error) {
		targetSchema := ""
		if a, e := readRebaselineSourceAnchor(o, cfg, rebaselineSourceAnchorPath); e == nil {
			targetSchema = a.schemaTarget(p.Source.Capture.ExpectedSchema)
		}
		return capturePhysicalSource(c, p.Source, authorize, targetSchema)
	}, VerifyScratchEmpty: func(context.Context) error { return physicalScratchEmpty(p.Source) }, Transport: transport, Verify: verify, MaxImageBytes: max, MaxChangedBytes: p.MaxChangedBytes}
	syncJournal, err := nodeclient.NewSyncJournal(ctx, db, meta.Workspace, nodeID)
	if err != nil {
		return err
	}
	if !session.MatchesSyncScope(meta.Workspace, nodeID, o.version, syncJournal) {
		return errPhysicalProvision
	}
	published := false
	// Stamp before capture: a write during this cycle changes the stamp, so
	// the next controller tick still runs a real cycle.
	stamp, stampErr := stampPhysicalSource(o.state, p.Source.Capture.Source, time.Now())
	run := func(c context.Context) (nodeclient.SyncResult, error) {
		if !ready(c) {
			return nodeclient.SyncFailed, errPhysicalPreflight
		}
		result, err := runner.Tick(c)
		if err != nil {
			return nodeclient.SyncFailed, err
		}
		if result == sqlitepages.TickPublished {
			published = true
			return nodeclient.SyncPublished, nil
		}
		if result == sqlitepages.TickUpToDate {
			return nodeclient.SyncUpToDate, nil
		}
		return nodeclient.SyncFailed, errPhysicalProvision
	}
	for {
		_, scheduledErr := run(ctx)
		heartbeatErr := session.SyncTick(ctx, o.version, syncJournal, func(c context.Context) bool { return scheduledErr == nil && ready(c) }, run)
		if scheduledErr != nil {
			if classified := classifyActivePhysicalError(cfg, o.state, scheduledErr); classified != scheduledErr {
				// Activated target chain: a new managed rebaseline would only
				// answer rebaseline_active_present. Name the real cause.
				return classified
			}
			if errors.Is(scheduledErr, sqlitepages.ErrDeltaBudget) || errors.Is(scheduledErr, sqlitepages.ErrVerifiedSchemaDrift) {
				if e := beginManagedRebaselineSource(ctx, o, dir, meta, nodeID, session, cfg, scheduledErr, out); e != nil {
					observeRebaselineSupervisorDetached(ctx, o, dir, meta, nodeID, rebaselineAtStep("begin-checks", e), os.Stderr)
					if pending, _ := rebaselineSourcePending(o.state); pending {
						return errRebaselinePending
					}
				}
			}
			return scheduledErr
		}
		if heartbeatErr != nil {
			return heartbeatErr
		}
		if o.interval == 0 {
			// Record only when nothing changed during the cycle either (a
			// checkpoint or write meanwhile means the next tick runs again).
			if after, e := stampPhysicalSource(o.state, p.Source.Capture.Source, time.Now()); stampErr == nil && e == nil && physicalStampsEqual(stamp, after) {
				if e := recordPhysicalSourceFingerprint(o.state, stamp); e != nil {
					fmt.Fprintf(os.Stderr, "control_plane physical source fingerprint not recorded: %v\n", e)
				}
			}
			if !published {
				if _, err = fmt.Fprintln(out, "Native physical incremental cycle up to date."); err != nil {
					return err
				}
			}
			_, err = fmt.Fprintln(out, "Native physical incremental cycle verified.")
			return err
		}
		timer := time.NewTimer(o.interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
}
