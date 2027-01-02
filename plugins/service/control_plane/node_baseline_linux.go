//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"golang.org/x/sys/unix"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/chunkwire"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshot"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
)

const nodeBaselinePolicyFile = "baseline-policy.json"
const nodeBaselinePolicyVersion = "wick-control-plane-local-baseline-policy-v1"
const nodeBaselinePolicyDomain = "wick/control-plane-local-baseline-policy/v1\x00"
const nodeBaselineJournalLimit = 64 << 10

var errBaselineBindings = errors.New("native full baseline unavailable: trusted owner policy, source fence, scoped key and private receipt bindings missing")
var errBaselinePolicy = errors.New("native full baseline unavailable: signed exact local policy absent, stale or invalid")
var errBaselineJournal = errors.New("native full baseline unavailable: durable intent, spool, receipt or detached recovery checkpoint requires reconciliation")

// First native rollout is an explicit same-enrolled-node backup and
// detached restore. Cross-node manifest distribution is not implied.
type nodeBaselinePolicy struct {
	Format              string                       `json:"format"`
	Workspace           string                       `json:"workspace"`
	NodeID              string                       `json:"node_id"`
	Revision            string                       `json:"revision"`
	IssuedAt            int64                        `json:"issued_at"`
	ExpiresAt           int64                        `json:"expires_at"`
	AllowBackup         bool                         `json:"allow_backup"`
	AllowRestore        bool                         `json:"allow_restore"`
	Capture             snapshot.FullBaselineRequest `json:"capture"`
	WrappedKeyRef       string                       `json:"wrapped_key_ref"`
	RecoveryFingerprint string                       `json:"recovery_fingerprint"`
	ReceiptFingerprint  string                       `json:"receipt_fingerprint"`
	TransportEndpoint   string                       `json:"transport_endpoint"`
	RestoreCipherDir    string                       `json:"restore_cipher_dir"`
	RecoveryTarget      string                       `json:"recovery_target"`
	GraphID             string                       `json:"graph_id,omitempty"`
	RemotePolicyEpoch   uint64                       `json:"remote_policy_epoch,omitempty"`
	EnvelopeSHA256      string                       `json:"envelope_sha256,omitempty"`
	SourceDevice        uint64                       `json:"source_device,omitempty"`
	SourceInode         uint64                       `json:"source_inode,omitempty"`
	SourceUID           uint32                       `json:"source_uid,omitempty"`
	CustodyMode         string                       `json:"custody_mode,omitempty"`
	LocalLossAccepted   bool                         `json:"local_loss_accepted,omitempty"`
}
type signedNodeBaselinePolicy struct {
	Policy    json.RawMessage `json:"policy"`
	Signature []byte          `json:"signature"`
}

// Bindings are reviewed in-process capabilities, not operator flags or
// remotely supplied function selection. The standalone default supplies
// none. No key bytes or reusable enrollment secret cross these callbacks.
type nodeBaselineBindings struct {
	ReadSignedPolicy  func(context.Context, *nodeclient.Session) ([]byte, error)
	PolicyAuthority   func(context.Context, *nodeclient.Session) (*ecdsa.PublicKey, error)
	VerifyCurrent     func(context.Context, *nodeclient.Session, nodeBaselinePolicy) error
	WithSourceFence   func(context.Context, *nodeclient.Session, nodeBaselinePolicy, func(context.Context, func(context.Context) error) error) error
	ResolveCodec      func(context.Context, *nodeclient.Session, nodeBaselinePolicy) (unwrappedNodeBaselineCodec, error)
	ReceiptAuthority  func(context.Context, *nodeclient.Session, nodeBaselinePolicy) (*ecdsa.PublicKey, error)
	PrivateHTTPClient func(context.Context, *nodeclient.Session, nodeBaselinePolicy) (*http.Client, error)
	// BeforePrivateRequest is optional for synthetic fixtures; production
	// pacing happens here before the enrolled sequence/proof lock.
	BeforePrivateRequest func(context.Context, *nodeclient.Session, nodeBaselinePolicy, chunkwire.Intent) error
	// Only set by the exact staged rebaseline source binding, never normal restore.
	StagedReceiptWindow    *snapshotstream.StagedBaselineWindow
	VerifyStagedChunkLocal func(context.Context, *nodeclient.Session, nodeBaselinePolicy) error
}
type unwrappedNodeBaselineCodec struct {
	Codec                              *snapshotstream.Codec
	Scope                              snapshotstream.Scope
	Generation                         uint64
	KeyEpoch                           uint32
	WrappedKeyRef, RecoveryFingerprint string
}

func (b *nodeBaselineBindings) complete() bool {
	return b != nil && b.PolicyAuthority != nil && b.VerifyCurrent != nil && b.WithSourceFence != nil && b.ResolveCodec != nil && b.ReceiptAuthority != nil && b.PrivateHTTPClient != nil
}
func (p nodeBaselinePolicy) validTime() bool {
	now := time.Now().Unix()
	return p.validWindow() && p.IssuedAt <= now && p.ExpiresAt > now
}

// validWindow: the signed issued/expires pair is well formed (positive,
// ordered, at most 24h) regardless of the current time.
func (p nodeBaselinePolicy) validWindow() bool {
	return p.IssuedAt > 0 && p.ExpiresAt > p.IssuedAt && p.ExpiresAt-p.IssuedAt <= 24*60*60
}
func nodeBaselinePath(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && path != "/"
}
func nodePathWithin(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) && !filepath.IsAbs(rel)
}
func nodePathsDisjoint(a, b string) bool { return !nodePathWithin(a, b) && !nodePathWithin(b, a) }

func readNodeBaselinePolicy(ctx context.Context, o nodeOptions, workspace, nodeID string, session *nodeclient.Session, b *nodeBaselineBindings) (nodeBaselinePolicy, error) {
	var bad nodeBaselinePolicy
	var raw []byte
	var err error
	if b.ReadSignedPolicy != nil {
		raw, err = b.ReadSignedPolicy(ctx, session)
	} else {
		raw, err = nodeRead(filepath.Join(o.state, nodeBaselinePolicyFile), nodeBaselineJournalLimit)
	}
	if err != nil {
		return bad, fmt.Errorf("%w: read protected policy", errBaselinePolicy)
	}
	defer clear(raw)
	var e signedNodeBaselinePolicy
	if !decodeCanonicalBaseline(raw, &e) || len(e.Signature) == 0 || len(e.Signature) > 80 {
		return bad, fmt.Errorf("%w: signed policy envelope", errBaselinePolicy)
	}
	var p nodeBaselinePolicy
	if !decodeCanonicalBaseline(e.Policy, &p) || validateLocalBaselinePolicy(o, workspace, nodeID, p) != nil {
		return bad, fmt.Errorf("%w: local policy scope or validity", errBaselinePolicy)
	}
	key, err := b.PolicyAuthority(ctx, session)
	if err != nil || key == nil || key.Curve != elliptic.P256() || key.X == nil || key.Y == nil || !elliptic.P256().IsOnCurve(key.X, key.Y) {
		return bad, fmt.Errorf("%w: pinned owner authority", errBaselinePolicy)
	}
	d := sha256.Sum256(append([]byte(nodeBaselinePolicyDomain), e.Policy...))
	if !ecdsa.VerifyASN1(key, d[:], e.Signature) {
		return bad, fmt.Errorf("%w: owner signature", errBaselinePolicy)
	}
	if err := b.VerifyCurrent(ctx, session, p); err != nil {
		return bad, fmt.Errorf("%w: current policy check: %w", errBaselinePolicy, err)
	}
	return p, nil
}

func validateLocalBaselinePolicy(o nodeOptions, workspace, nodeID string, p nodeBaselinePolicy) error {
	if !p.validTime() {
		return errBaselinePolicy
	}
	return validateLocalBaselinePolicyShape(o, workspace, nodeID, p)
}

// validateLocalBaselinePolicyShape is validateLocalBaselinePolicy without the
// current-time check (the issued/expires pair must still be well formed).
func validateLocalBaselinePolicyShape(o nodeOptions, workspace, nodeID string, p nodeBaselinePolicy) error {
	if p.Format != nodeBaselinePolicyVersion || p.Workspace != workspace || p.NodeID != nodeID ||
		!syncReference.MatchString(p.Revision) || !p.validWindow() || (!p.AllowBackup && !p.AllowRestore) ||
		p.Capture.Scope.Workspace != workspace || p.Capture.Scope.Sender != nodeID || p.Capture.Scope.Receiver != nodeID ||
		p.Capture.Scope.Dataset != "all" || p.Capture.Scope.PlainBytes != 0 || p.Capture.GraphID != p.GraphID || p.Capture.PolicyEpoch != p.RemotePolicyEpoch || p.Capture.Generation == 0 ||
		p.Capture.Generation > (1<<53)-1 || p.Capture.KeyEpoch == 0 || !syncReference.MatchString(p.Capture.Scope.SnapshotID) ||
		!syncReference.MatchString(p.Capture.Scope.KeyID) || !syncReference.MatchString(p.WrappedKeyRef) ||
		!recoveryFingerprint.MatchString(p.RecoveryFingerprint) || !recoveryFingerprint.MatchString(p.Capture.ExpectedSchema) ||
		!validReceiverFingerprint(p.ReceiptFingerprint) {
		return errBaselinePolicy
	}
	if _, err := snapshotstream.ChunkedBaselineSpoolBudget(p.Capture.MaxPlainBytes); err != nil || p.Capture.SpoolQuotaBytes <= 0 || p.Capture.ScratchQuotaBytes <= 0 {
		return errBaselinePolicy
	}
	u, err := url.Parse(p.TransportEndpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		u.RawPath != "" || u.Opaque != "" || u.Path == "" || u.Path == "/" || path.Clean(u.Path) != u.Path {
		return errBaselinePolicy
	}
	names := []string{p.Capture.Source, p.Capture.Scratch, p.Capture.SpoolPath}
	dirs := []string{filepath.Dir(p.Capture.Source), filepath.Dir(p.Capture.SpoolPath), p.Capture.Scratch}
	// Backup-only policies need not provision a recovery destination yet.
	// A later signed policy can authorize one without changing the exact
	// backup journal. If either optional path is present, validate both.
	if p.AllowRestore || p.RestoreCipherDir != "" || p.RecoveryTarget != "" {
		names = append(names, p.RestoreCipherDir, p.RecoveryTarget)
		dirs = append(dirs, p.RestoreCipherDir, filepath.Dir(p.RecoveryTarget))
	}
	for _, name := range names {
		if !nodeBaselinePath(name) || !nodePathsDisjoint(name, o.state) || !nodePathsDisjoint(name, o.credential) {
			return errBaselinePolicy
		}
	}
	// Separate live-source neighborhood and every privileged recovery
	// directory. The precise source file is already excluded from the
	// node state/credential; its parent may legitimately contain them.
	for i, dir := range dirs {
		if !nodeBaselinePath(dir) || (i != 0 && (!nodePathsDisjoint(dir, o.state) || !nodePathsDisjoint(dir, o.credential))) {
			return errBaselinePolicy
		}
		for j := 0; j < i; j++ {
			if !nodePathsDisjoint(dir, dirs[j]) {
				return errBaselinePolicy
			}
		}
	}
	return nil
}

func decodeCanonicalBaseline(raw []byte, out any) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(out) != nil || d.Decode(new(any)) != io.EOF {
		return false
	}
	canonical, err := json.Marshal(out)
	return err == nil && bytes.Equal(raw, canonical)
}

// Names derive from exact immutable local backup identity; a policy renewal
// with unchanged backup fields uses the same durable journal. Different
// generation/source/key/path/transport must not inherit older intent.
type nodeBaselineJournal struct {
	dir    *os.File
	prefix string
}

func baselineJournal(dir *os.File, p nodeBaselinePolicy) (nodeBaselineJournal, error) {
	identity := struct {
		Workspace, NodeID                                                         string
		Capture                                                                   snapshot.FullBaselineRequest
		WrappedKeyRef, RecoveryFingerprint, ReceiptFingerprint, TransportEndpoint string
		GraphID                                                                   string `json:"GraphID,omitempty"`
		RemotePolicyEpoch                                                         uint64 `json:"RemotePolicyEpoch,omitempty"`
		EnvelopeSHA256                                                            string `json:"EnvelopeSHA256,omitempty"`
		SourceDevice                                                              uint64 `json:"SourceDevice,omitempty"`
		SourceInode                                                               uint64 `json:"SourceInode,omitempty"`
		SourceUID                                                                 uint32 `json:"SourceUID,omitempty"`
		CustodyMode                                                               string `json:"CustodyMode,omitempty"`
		LocalLossAccepted                                                         bool   `json:"LocalLossAccepted,omitempty"`
	}{p.Workspace, p.NodeID, p.Capture, p.WrappedKeyRef, p.RecoveryFingerprint, p.ReceiptFingerprint, p.TransportEndpoint, p.GraphID, p.RemotePolicyEpoch, p.EnvelopeSHA256, p.SourceDevice, p.SourceInode, p.SourceUID, p.CustodyMode, p.LocalLossAccepted}
	raw, err := json.Marshal(identity)
	if err != nil {
		return nodeBaselineJournal{}, errBaselineJournal
	}
	h := sha256.Sum256(raw)
	return nodeBaselineJournal{dir, "baseline-" + hex.EncodeToString(h[:]) + "-"}, nil
}
func (j nodeBaselineJournal) name(kind string) string { return j.prefix + kind + ".json" }
func (j nodeBaselineJournal) read(kind string, target any) (bool, error) {
	p := filepath.Join(j.dir.Name(), j.name(kind))
	if _, err := os.Lstat(p); errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	raw, err := nodeRead(p, nodeBaselineJournalLimit)
	if err != nil || !decodeCanonicalBaseline(raw, target) {
		return false, errBaselineJournal
	}
	return true, nil
}
func (j nodeBaselineJournal) record(kind string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil || len(raw) > nodeBaselineJournalLimit {
		return errBaselineJournal
	}
	name := j.name(kind)
	dest := filepath.Join(j.dir.Name(), name)
	if _, err := os.Lstat(dest); !errors.Is(err, os.ErrNotExist) {
		got, err := nodeRead(dest, nodeBaselineJournalLimit)
		if err != nil || !bytes.Equal(raw, got) {
			return errBaselineJournal
		}
		return j.dir.Sync()
	}
	if err := nodePublish(j.dir, name, raw); err != nil {
		return errBaselineJournal
	}
	return nil
}
func baselineIntentAllowed(p nodeBaselinePolicy, intent snapshotstream.BaselineIntent) bool {
	s := p.Capture.Scope
	s.PlainBytes = intent.Scope.PlainBytes
	return intent.Scope == s && intent.Generation == p.Capture.Generation && intent.KeyEpoch == p.Capture.KeyEpoch && intent.GraphID == p.GraphID && intent.PolicyEpoch == p.RemotePolicyEpoch &&
		s.PlainBytes > 0 && s.PlainBytes <= p.Capture.MaxPlainBytes
}
func preparedBaselineAllowed(p nodeBaselinePolicy, intent snapshotstream.BaselineIntent, prepared snapshot.PreparedFullBaseline) bool {
	return prepared.Intent == intent && baselineIntentAllowed(p, intent) &&
		snapshotstream.VerifyPreparedChunkManifest(intent, prepared.Manifest, prepared.ManifestSHA256) == nil
}

type nodeBaselineAck struct {
	ManifestSHA256 string                      `json:"manifest_sha256"`
	Receipt        snapshotstream.ChunkReceipt `json:"receipt"`
}

func validBaselineAck(prepared snapshot.PreparedFullBaseline, key *ecdsa.PublicKey, a nodeBaselineAck) bool {
	return a.ManifestSHA256 == prepared.ManifestSHA256 && snapshotstream.VerifyHistoricalChunkReceipt(key, prepared.Intent, prepared.Manifest, prepared.ManifestSHA256, &a.Receipt) == nil
}

// readAcknowledgedBaseline is read-only: select the original, exact signed
// receipt already persisted by backup-baseline. Never create an alias or
// rebase from a newly renewed transport receipt.
func readAcknowledgedBaseline(j nodeBaselineJournal, p nodeBaselinePolicy, key *ecdsa.PublicKey) (snapshot.PreparedFullBaseline, nodeBaselineAck, error) {
	var intent snapshotstream.BaselineIntent
	var prepared snapshot.PreparedFullBaseline
	var ack nodeBaselineAck
	have, err := j.read("intent", &intent)
	if err != nil || !have {
		return prepared, ack, errBaselineJournal
	}
	have, err = j.read("prepared", &prepared)
	if err != nil || !have || !preparedBaselineAllowed(p, intent, prepared) {
		return prepared, ack, errBaselineJournal
	}
	have, err = j.read("receipt", &ack)
	if err != nil || !have || !validBaselineAck(prepared, key, ack) {
		return prepared, ack, errBaselineJournal
	}
	return prepared, ack, nil
}

// baselineCaptureFailure preserves a bounded diagnostic without printing raw
// SQLite errors, source contents, filesystem paths or provider responses.
func baselineCaptureFailure(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "capture deadline exceeded"
	case errors.Is(err, context.Canceled):
		return "capture cancelled"
	case errors.Is(err, snapshot.ErrBaselineQuota):
		return "scratch or ciphertext spool quota"
	case errors.Is(err, snapshot.ErrBaselineFence):
		return "source lifecycle lease"
	case errors.Is(err, snapshot.ErrOfflineRestoreStructure):
		return "SQLite image integrity or schema"
	case errors.Is(err, snapshot.ErrBaselineDenied):
		return "capture authorization or codec"
	case errors.Is(err, snapshot.ErrBaselineExists):
		return "prior ciphertext spool requires reconciliation"
	case errors.Is(err, errProductionBaseline):
		return "production source lease or scratch preflight"
	default:
		return "snapshot or spool preparation"
	}
}

func runBaselineNode(ctx context.Context, op string, o nodeOptions, workspace, nodeID string, session *nodeclient.Session, dir *os.File, out io.Writer, b *nodeBaselineBindings) error {
	if !b.complete() {
		return errBaselineBindings
	}
	p, err := readNodeBaselinePolicy(ctx, o, workspace, nodeID, session, b)
	if err != nil {
		return err
	}
	return runAuthorizedBaselineNode(ctx, op, session, dir, out, b, p)
}

// runAuthorizedBaselineNode is the shared operation body. The production
// entrypoint above must first load its protected, independently verified
// signed policy. An isolated test may independently authenticate the
// synthetic fixture policy and use a separate durable fixture journal;
// it must not replace the enrolled node's production policy or journal.
// The staged provider independently authorizes every actual proof-bound
// chunk request against the live exact lease. Only remote setup readbacks
// redundant with those checks are removed from per-chunk preparation.
func baselineDeliveryCurrent(ctx context.Context, action string, staged bool, full, local func(context.Context) error) error {
	if staged {
		switch action {
		case "local-spool", "status", "stage", "promote", "verify", "ensure", "ensure_range":
			return local(ctx)
		}
	}
	return full(ctx)
}

func runAuthorizedBaselineNode(ctx context.Context, op string, session *nodeclient.Session, dir *os.File, out io.Writer, b *nodeBaselineBindings, p nodeBaselinePolicy) error {
	if !b.complete() || session == nil || dir == nil || !p.validTime() {
		return errBaselineBindings
	}
	if b.StagedReceiptWindow != nil && (b.VerifyStagedChunkLocal == nil || op != "backup-baseline" ||
		b.StagedReceiptWindow.IssuedAt != p.IssuedAt || b.StagedReceiptWindow.ExpiresAt != p.ExpiresAt ||
		p.Capture.Scope.SnapshotID != "rb-"+b.StagedReceiptWindow.OperationID ||
		p.Capture.Scope.KeyID != "rb-data-"+b.StagedReceiptWindow.OperationID) {
		return errBaselinePolicy
	}
	if (op == "backup-baseline" && !p.AllowBackup) || (op == "restore-baseline" && !p.AllowRestore) {
		return errBaselinePolicy
	}
	current := func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !p.validTime() {
			return fmt.Errorf("%w: policy validity expired", errBaselinePolicy)
		}
		if err := b.VerifyCurrent(ctx, session, p); err != nil {
			return fmt.Errorf("%w: current policy check: %w", errBaselinePolicy, err)
		}
		return nil
	}
	localCurrent := func(ctx context.Context) error {
		if ctx.Err() != nil || !p.validTime() || b.VerifyStagedChunkLocal == nil {
			return errBaselinePolicy
		}
		return b.VerifyStagedChunkLocal(ctx, session, p)
	}
	if err := current(ctx); err != nil {
		return err
	}
	authority, err := b.ReceiptAuthority(ctx, session, p)
	if err != nil || authority == nil || authority.Curve != elliptic.P256() {
		return errBaselinePolicy
	}
	fp, err := nodeclient.Fingerprint(authority)
	if err != nil || fp != p.ReceiptFingerprint {
		return errBaselinePolicy
	}
	client, err := b.PrivateHTTPClient(ctx, session, p)
	if err != nil {
		return errBaselinePolicy
	}
	j, err := baselineJournal(dir, p)
	if err != nil {
		return err
	}
	readCodec := func(ctx context.Context) (*snapshotstream.Codec, error) {
		if err := current(ctx); err != nil {
			return nil, err
		}
		k, err := b.ResolveCodec(ctx, session, p)
		if err != nil {
			return nil, fmt.Errorf("%w: resolve snapshot codec: %w", errBaselinePolicy, err)
		}
		if k.Codec == nil || k.Scope != p.Capture.Scope || k.Generation != p.Capture.Generation || k.KeyEpoch != p.Capture.KeyEpoch ||
			k.WrappedKeyRef != p.WrappedKeyRef || k.RecoveryFingerprint != p.RecoveryFingerprint {
			return nil, errBaselinePolicy
		}
		return k.Codec, nil
	}
	proof := nodeclient.SessionChunkAuthorizer(session)
	prove := func(ctx context.Context, workspace, actor string, i chunkwire.Intent, submit func(context.Context, []byte) error) error {
		if workspace != p.Workspace || actor != p.NodeID {
			return errBaselinePolicy
		}
		if err := baselineDeliveryCurrent(ctx, i.Action, b.StagedReceiptWindow != nil, current, localCurrent); err != nil {
			return err
		}
		// The session holds its durable sequence lock inside submit.
		// Never re-enter it through VerifyCurrent here. The private
		// authority independently checks the live enrolled proof.
		if b.BeforePrivateRequest != nil {
			if err := b.BeforePrivateRequest(ctx, session, p, i); err != nil {
				return err
			}
		}
		return proof(ctx, workspace, actor, i, func(proofCtx context.Context, credential []byte) error {
			if !p.validTime() {
				return errBaselinePolicy
			}
			return submit(proofCtx, credential)
		})
	}
	var intent snapshotstream.BaselineIntent
	haveIntent, err := j.read("intent", &intent)
	if err != nil || (haveIntent && !baselineIntentAllowed(p, intent)) {
		return errBaselineJournal
	}
	var prepared snapshot.PreparedFullBaseline
	havePrepared, err := j.read("prepared", &prepared)
	if err != nil || (havePrepared && (!haveIntent || !preparedBaselineAllowed(p, intent, prepared))) {
		return errBaselineJournal
	}
	var ack nodeBaselineAck
	haveAck, err := j.read("receipt", &ack)
	if err != nil || (haveAck && (!havePrepared || !validBaselineAck(prepared, authority, ack))) {
		return errBaselineJournal
	}
	if op == "backup-baseline" {
		if haveAck {
			if err := current(ctx); err != nil {
				return err
			}
			_, err := fmt.Fprintln(out, "Full baseline previously acknowledged; exact durable receipt verified. No upload.")
			return err
		}
		if err := current(ctx); err != nil {
			return err
		}
		_, spoolErr := os.Lstat(p.Capture.SpoolPath)
		if !haveIntent {
			if havePrepared || !errors.Is(spoolErr, os.ErrNotExist) {
				return errBaselineJournal
			}
			var captureDiagnostic error
			fresh, err := snapshot.PrepareAuthorizedFullSQLiteBaseline(ctx, p.Capture, snapshot.FullBaselineDependencies{
				Authorize: func(ctx context.Context, r snapshot.FullBaselineRequest) error {
					if r != p.Capture {
						return errBaselinePolicy
					}
					captureDiagnostic = current(ctx)
					return captureDiagnostic
				},
				WithSourceFence: func(ctx context.Context, r snapshot.FullBaselineRequest, run func(context.Context, func(context.Context) error) error) error {
					if r != p.Capture {
						return errBaselinePolicy
					}
					return b.WithSourceFence(ctx, session, p, run)
				},
				ResolveCodec: func(ctx context.Context, r snapshot.FullBaselineRequest) (*snapshotstream.Codec, error) {
					if r != p.Capture {
						return nil, errBaselinePolicy
					}
					codec, err := readCodec(ctx)
					captureDiagnostic = err
					return codec, err
				},
				RecordIntent: func(ctx context.Context, _ snapshot.FullBaselineRequest, i snapshotstream.BaselineIntent) error {
					if !baselineIntentAllowed(p, i) || current(ctx) != nil {
						return errBaselinePolicy
					}
					return j.record("intent", i)
				},
				RecordPrepared: func(ctx context.Context, _ snapshot.FullBaselineRequest, result snapshot.PreparedFullBaseline) error {
					if !preparedBaselineAllowed(p, result.Intent, result) || current(ctx) != nil {
						return errBaselinePolicy
					}
					return j.record("prepared", result)
				},
			})
			if err != nil {
				if captureDiagnostic != nil {
					return fmt.Errorf("%w: capture authorization: %w", errBaselineJournal, captureDiagnostic)
				}
				return fmt.Errorf("%w: capture failed: %s", errBaselineJournal, baselineCaptureFailure(err))
			}
			intent, prepared = fresh.Intent, fresh
		} else {
			// Once an intent was recorded, never silently reseal when a
			// spool is missing or unverified. A new owner-approved
			// snapshot identity is required for a fresh capture.
			if spoolErr != nil {
				return errBaselineJournal
			}
			if !havePrepared {
				// A crash after seal but during plaintext cleanup is
				// ambiguous; the dedicated scratch must be verified empty.
				if !canonicalNodePath(p.Capture.Scratch) {
					return errBaselineJournal
				}
				scratchInfo, err := os.Stat(p.Capture.Scratch)
				var scratchFS unix.Statfs_t
				if err != nil || !scratchInfo.IsDir() || scratchInfo.Mode().Perm() != 0700 ||
					unix.Statfs(p.Capture.Scratch, &scratchFS) != nil || scratchFS.Type != unix.TMPFS_MAGIC {
					return errBaselineJournal
				}
				entries, err := os.ReadDir(p.Capture.Scratch)
				if err != nil || len(entries) != 0 {
					return errBaselineJournal
				}
				manifest, digest, err := snapshotstream.InspectChunkedBaseline(ctx, p.Capture.SpoolPath, intent, func(ctx context.Context, i snapshotstream.BaselineIntent) error {
					if i != intent {
						return errBaselineJournal
					}
					return current(ctx)
				})
				if err != nil {
					return errBaselineJournal
				}
				prepared = snapshot.PreparedFullBaseline{Intent: intent, Manifest: manifest, ManifestSHA256: digest}
				if !preparedBaselineAllowed(p, intent, prepared) || j.record("prepared", prepared) != nil {
					return errBaselineJournal
				}
			}
		}
		// Verify actual on-disk ciphertext against the exact durable
		// prepared manifest again before any network delivery.
		m, d, err := snapshotstream.InspectChunkedBaseline(ctx, p.Capture.SpoolPath, intent, func(ctx context.Context, i snapshotstream.BaselineIntent) error {
			if i != intent {
				return errBaselineJournal
			}
			return current(ctx)
		})
		if err != nil || d != prepared.ManifestSHA256 || snapshotstream.VerifyPreparedChunkManifest(intent, m, d) != nil {
			return errBaselineJournal
		}
		if _, err := fmt.Fprintf(out, "Encrypted baseline prepared and verified (%d chunks); plaintext scratch cleaned. Temporary recovery custody may now be unmounted. Remote receipt pending.\n", len(m.ChunkSHA256s)); err != nil {
			return err
		}
		transport, err := snapshotstream.NewHTTPChunkTransport(p.TransportEndpoint, client, prove)
		if err != nil {
			return errBaselinePolicy
		}
		deliveryStage := "local ciphertext verification"
		startAt := time.Now()
		started := startAt.Unix()
		lastAt, lastVerified := startAt, 0
		j.publishProgress(baselineTransferProgress{ManifestSHA256: prepared.ManifestSHA256, StartedAt: started, UpdatedAt: started})
		reportResume := func(n int) {
			lastAt, lastVerified = time.Now(), n
			j.publishProgress(baselineTransferProgress{ManifestSHA256: prepared.ManifestSHA256, Verified: n, StartedAt: started, UpdatedAt: lastAt.Unix()})
		}
		reportProgress := func(n int) {
			if n <= lastVerified {
				return
			}
			now := time.Now()
			before := min(int64(lastVerified)*snapshotstream.ChunkBytes, prepared.Manifest.CipherBytes)
			after := min(int64(n)*snapshotstream.ChunkBytes, prepared.Manifest.CipherBytes)
			var bits int64
			if seconds := now.Sub(lastAt).Seconds(); seconds > 0 {
				bits = int64(float64((after-before)*8) / seconds)
			}
			lastAt, lastVerified = now, n
			j.publishProgress(baselineTransferProgress{ManifestSHA256: prepared.ManifestSHA256, Verified: n, StartedAt: started, UpdatedAt: now.Unix(), BitsPerSecond: bits})
		}
		authorizeDelivery := func(ctx context.Context, i snapshotstream.BaselineIntent) error {
			if i != intent {
				return errBaselineJournal
			}
			return baselineDeliveryCurrent(ctx, "local-spool", b.StagedReceiptWindow != nil, current, localCurrent)
		}
		bound := boundBaselineTransport{prepared: prepared, delegate: transport, progress: out, stage: &deliveryStage, report: reportProgress, reportResume: reportResume}
		var receipt *snapshotstream.ChunkReceipt
		if b.StagedReceiptWindow != nil {
			receipt, err = snapshotstream.SendStagedBaselineWithRetry(ctx, p.Capture.SpoolPath, intent, authorizeDelivery, bound, authority, time.Now, *b.StagedReceiptWindow)
		} else {
			receipt, err = snapshotstream.SendChunkedBaselineWithRetry(ctx, p.Capture.SpoolPath, intent, authorizeDelivery, bound, authority, time.Now)
		}
		if err != nil {
			return fmt.Errorf("full baseline delivery unacknowledged at %s (%s); exact ciphertext retained for authorized retry", deliveryStage, snapshotstream.ChunkDeliveryCause(err))
		}
		ack = nodeBaselineAck{ManifestSHA256: prepared.ManifestSHA256, Receipt: *receipt}
		if !validBaselineAck(prepared, authority, ack) || j.record("receipt", ack) != nil {
			return errBaselineJournal
		}
		if err := current(ctx); err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, "Full baseline acknowledged by verified signed receipt; exact ciphertext retained.")
		return err
	}
	if op != "restore-baseline" || !havePrepared {
		return errBaselineJournal
	}
	// Recovery journal target identity is independent of backup receipt;
	// owner may authorize a different isolated target for the same backup.
	hash := sha256.Sum256([]byte(p.RecoveryTarget))
	recoveryKind := "recovery-" + hex.EncodeToString(hash[:])
	var old snapshot.DetachedChunkCheckpoint
	haveOld, err := j.read(recoveryKind, &old)
	if err != nil {
		return errBaselineJournal
	}
	if haveOld {
		if old.Intent != intent || old.ExpectedSchema != p.Capture.ExpectedSchema || old.ManifestSHA256 != prepared.ManifestSHA256 ||
			old.CipherSHA256 != prepared.Manifest.CipherSHA256 || current(ctx) != nil || snapshot.VerifyDetachedChunkRecovery(ctx, p.RecoveryTarget, old) != nil {
			return errBaselineJournal
		}
		if err := current(ctx); err != nil {
			return err
		}
		_, err := fmt.Fprintln(out, "Detached recovery already installed; independent durable checkpoint verified.")
		return err
	}
	if _, err := os.Lstat(p.RecoveryTarget); !errors.Is(err, os.ErrNotExist) {
		return errBaselineJournal
	}
	if err := current(ctx); err != nil {
		return err
	}
	// Receipt renewal may also reconcile an exact remotely committed
	// backup whose original ACK was lost before local persistence.
	renewed, open, err := snapshotstream.RenewHTTPChunkRestore(ctx, p.TransportEndpoint, client, intent, prepared.Manifest, authority, time.Now, prove)
	if err != nil {
		return errors.New("private recipient renewal failed; no detached recovery installed")
	}
	if !haveAck {
		ack = nodeBaselineAck{ManifestSHA256: prepared.ManifestSHA256, Receipt: *renewed}
		if !validBaselineAck(prepared, authority, ack) || j.record("receipt", ack) != nil {
			return errBaselineJournal
		}
	}
	codec, err := readCodec(ctx)
	if err != nil {
		return err
	}
	restore := snapshot.DetachedChunkRecoveryRequest{Restore: snapshotstream.ChunkRestoreRequest{
		Intent: intent, CipherDir: p.RestoreCipherDir, PlainScratch: p.Capture.Scratch,
	}, TargetDirectory: p.RecoveryTarget, ExpectedSchema: p.Capture.ExpectedSchema}
	cp, err := snapshot.InstallDetachedChunkedSQLite(ctx, codec, restore, prepared.Manifest, renewed, authority, time.Now,
		func(ctx context.Context, r snapshot.DetachedChunkRecoveryRequest, digest string) error {
			if r != restore || digest != prepared.ManifestSHA256 {
				return errBaselinePolicy
			}
			return current(ctx)
		}, open)
	if err != nil {
		return errors.New("detached baseline recovery failed; live DB unchanged")
	}
	if j.record(recoveryKind, cp) != nil {
		return errors.New("detached artifact installed but independent checkpoint persistence requires operator reconciliation")
	}
	if err := current(ctx); err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, "Detached SQLite recovery and independent checkpoint verified. Live database unchanged.")
	return err
}

// Even if another writer mutates the ciphertext spool after local inspection,
// no manifest differing from the durable prepared record reaches private
// storage or the authority. SendChunkedBaseline itself rehashes each body.
type boundBaselineTransport struct {
	prepared     snapshot.PreparedFullBaseline
	delegate     snapshotstream.ChunkTransport
	progress     io.Writer
	stage        *string
	report       func(int)
	reportResume func(int)
}

// Only fixed stage labels and chunk counts are exposed. Progress output is
// best effort and may not interrupt or authorize any storage operation.
func (t boundBaselineTransport) mark(stage string) {
	if t.stage != nil {
		*t.stage = stage
	}
}

func (t boundBaselineTransport) match(m snapshotstream.ChunkManifest, d string) error {
	if d != t.prepared.ManifestSHA256 || snapshotstream.VerifyPreparedChunkManifest(t.prepared.Intent, m, d) != nil {
		return errBaselineJournal
	}
	return nil
}
func (t boundBaselineTransport) Lookup(ctx context.Context, m snapshotstream.ChunkManifest, d string) (*snapshotstream.ChunkReceipt, error) {
	t.mark("receipt lookup")
	if err := t.match(m, d); err != nil {
		return nil, err
	}
	return t.delegate.Lookup(ctx, m, d)
}
func (t boundBaselineTransport) Begin(ctx context.Context, m snapshotstream.ChunkManifest, d string) error {
	t.mark("manifest registration")
	if err := t.match(m, d); err != nil {
		return err
	}
	return t.delegate.Begin(ctx, m, d)
}

func (t boundBaselineTransport) ResumeVerifiedPrefix(m snapshotstream.ChunkManifest, d string) int {
	if t.match(m, d) != nil {
		return -1
	}
	if resumed, ok := t.delegate.(interface {
		ResumeVerifiedPrefix(snapshotstream.ChunkManifest, string) int
	}); ok {
		n := resumed.ResumeVerifiedPrefix(m, d)
		if n >= 0 && n <= len(m.ChunkSHA256s) && t.reportResume != nil {
			t.reportResume(n)
		}
		return n
	}
	return 0
}

// Forward the optional compact capability through the production manifest
// guard; otherwise the native entry point silently falls back to single chunks.
func (t boundBaselineTransport) PreferredBatch(m snapshotstream.ChunkManifest, d string, i int) int {
	if t.match(m, d) != nil {
		return 0
	}
	if batched, ok := t.delegate.(interface {
		PreferredBatch(snapshotstream.ChunkManifest, string, int) int
	}); ok {
		return batched.PreferredBatch(m, d, i)
	}
	return 1
}
func (t boundBaselineTransport) EnsureBatch(ctx context.Context, m snapshotstream.ChunkManifest, d string, i, n int, body []byte) error {
	if t.match(m, d) != nil || n < 2 || n > 4 || i < 0 || i+n > len(m.ChunkSHA256s) {
		return errBaselineJournal
	}
	batched, ok := t.delegate.(interface {
		EnsureBatch(context.Context, snapshotstream.ChunkManifest, string, int, int, []byte) error
	})
	if !ok {
		return errBaselineJournal
	}
	t.mark(fmt.Sprintf("chunks %d–%d/%d", i+1, i+n, len(m.ChunkSHA256s)))
	if err := batched.EnsureBatch(ctx, m, d, i, n, body); err != nil {
		return err
	}
	t.reportVerified(i+n, len(m.ChunkSHA256s))
	return nil
}
func (t boundBaselineTransport) reportVerified(n, total int) {
	if t.report != nil {
		t.report(n)
	}
	if t.progress != nil {
		_, _ = fmt.Fprintf(t.progress, "R2 chunks verified: %d/%d (receipt pending)\n", n, total)
	}
}
func (t boundBaselineTransport) Ensure(ctx context.Context, m snapshotstream.ChunkManifest, d string, i int, body []byte) error {
	if err := t.match(m, d); err != nil {
		return err
	}
	t.mark(fmt.Sprintf("chunk %d/%d", i+1, len(m.ChunkSHA256s)))
	if err := t.delegate.Ensure(ctx, m, d, i, body); err != nil {
		return err
	}
	t.reportVerified(i+1, len(m.ChunkSHA256s))
	return nil
}
func (t boundBaselineTransport) Commit(ctx context.Context, m snapshotstream.ChunkManifest, d string) (*snapshotstream.ChunkReceipt, error) {
	t.mark("receipt verification")
	if err := t.match(m, d); err != nil {
		return nil, err
	}
	return t.delegate.Commit(ctx, m, d)
}
