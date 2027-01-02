//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hpke"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/chunkwire"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshot"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
	"golang.org/x/sys/unix"
)

const baselineTrustFile = "baseline-trust.json"
const baselineOwnerPublicFile = "baseline-owner-public.der"
const baselineTrustFormat = "wick-control-plane-baseline-trust-v1"
const baselineTrustDomain = "wick/control-plane/baseline-trust/v1\x00"

var errProductionBaseline = errors.New("production native baseline setup required: independent owner/graph trust, live authority, protected recovery storage or core source lease unavailable")

// baselineProductionTrust is signed by the separately pinned owner key.
// Public receipt/recovery identities, graph and exact private key path are
// explicit provisioning, not discovered from a database or Gate response.
type baselineProductionTrust struct {
	Format                string `json:"format"`
	Workspace             string `json:"workspace"`
	NodeID                string `json:"node_id"`
	OwnerFingerprint      string `json:"owner_fingerprint"`
	GraphID               string `json:"graph_id"`
	ReceiptFingerprint    string `json:"receipt_fingerprint"`
	ReceiptPublicPath     string `json:"receipt_public_path"`
	RecoveryFingerprint   string `json:"recovery_fingerprint"`
	RecoveryPrivatePath   string `json:"recovery_private_path"`
	IssuedAt              int64  `json:"issued_at"`
	ExpiresAt             int64  `json:"expires_at"`
	RequestIntervalMillis int64  `json:"request_interval_millis"`
	CustodyMode           string `json:"custody_mode,omitempty"`
	LocalLossAccepted     bool   `json:"local_loss_accepted,omitempty"`
}
type signedBaselineProductionTrust struct {
	Trust     json.RawMessage `json:"trust"`
	Signature []byte          `json:"signature"`
}

// Both pins arrive through independently reviewed provisioning (not flags,
// env, a local file whose signature has not yet been checked, or an HTTP
// response). The remaining two capabilities are real production blockers.
type baselineProductionDependencies struct {
	OwnerFingerprint string
	GraphID          string
	Provisioned      *baselineProvisionedSource
	// VerifyRecoveryStorage must independently verify recovery storage is
	// separately protected and recoverable from source storage loss.
	VerifyRecoveryStorage func(context.Context, nodeBaselinePolicy, string) error
}

func readPinnedBaselinePublic(file, pin string) (*ecdsa.PublicKey, error) {
	if !canonicalNodePath(file) || !validReceiverFingerprint(pin) {
		return nil, errProductionBaseline
	}
	b, err := nodeRead(file, 4096)
	if err != nil {
		return nil, errProductionBaseline
	}
	defer clear(b)
	value, err := x509.ParsePKIXPublicKey(b)
	key, ok := value.(*ecdsa.PublicKey)
	if err != nil || !ok || key.Curve != elliptic.P256() {
		return nil, errProductionBaseline
	}
	fp, err := nodeclient.Fingerprint(key)
	if err != nil || fp != pin {
		return nil, errProductionBaseline
	}
	return key, nil
}

func loadBaselineTrust(o nodeOptions, deps baselineProductionDependencies) (baselineProductionTrust, *ecdsa.PublicKey, error) {
	bad := baselineProductionTrust{}
	if deps.Provisioned != nil {
		cfg, err := deps.Provisioned.read()
		return cfg.trust, cfg.owner, err
	}
	if !canonicalNodePath(o.state) || !validReceiverFingerprint(deps.OwnerFingerprint) || !recoveryFingerprint.MatchString(deps.GraphID) {
		return bad, nil, errProductionBaseline
	}
	key, err := readPinnedBaselinePublic(filepath.Join(o.state, baselineOwnerPublicFile), deps.OwnerFingerprint)
	if err != nil {
		return bad, nil, err
	}
	raw, err := nodeRead(filepath.Join(o.state, baselineTrustFile), nodeBaselineJournalLimit)
	if err != nil {
		return bad, nil, errProductionBaseline
	}
	defer clear(raw)
	var env signedBaselineProductionTrust
	var tr baselineProductionTrust
	if !decodeCanonicalBaseline(raw, &env) || !decodeCanonicalBaseline(env.Trust, &tr) || len(env.Signature) == 0 || len(env.Signature) > 80 {
		return bad, nil, errProductionBaseline
	}
	sum := sha256.Sum256(append([]byte(baselineTrustDomain), env.Trust...))
	now := time.Now().Unix()
	if !ecdsa.VerifyASN1(key, sum[:], env.Signature) || tr.Format != baselineTrustFormat || tr.OwnerFingerprint != deps.OwnerFingerprint || tr.GraphID != deps.GraphID ||
		!syncReference.MatchString(tr.Workspace) || !syncReference.MatchString(tr.NodeID) || !validReceiverFingerprint(tr.ReceiptFingerprint) ||
		!recoveryFingerprint.MatchString(tr.RecoveryFingerprint) || !canonicalNodePath(tr.ReceiptPublicPath) || !canonicalNodePath(tr.RecoveryPrivatePath) ||
		tr.ReceiptPublicPath == tr.RecoveryPrivatePath || tr.IssuedAt <= 0 || tr.IssuedAt > now || tr.ExpiresAt <= now || tr.ExpiresAt-tr.IssuedAt > 30*24*60*60 || tr.RequestIntervalMillis < 4000 || tr.RequestIntervalMillis > 60000 {
		return bad, nil, errProductionBaseline
	}
	return tr, key, nil
}

func readCurrentProductionPolicy(o nodeOptions, owner *ecdsa.PublicKey, p nodeBaselinePolicy) error {
	raw, err := nodeRead(filepath.Join(o.state, nodeBaselinePolicyFile), nodeBaselineJournalLimit)
	if err != nil {
		return errProductionBaseline
	}
	defer clear(raw)
	var signed signedNodeBaselinePolicy
	var actual nodeBaselinePolicy
	if !decodeCanonicalBaseline(raw, &signed) || !decodeCanonicalBaseline(signed.Policy, &actual) || actual != p || !p.validTime() || len(signed.Signature) == 0 || len(signed.Signature) > 80 {
		return errProductionBaseline
	}
	sum := sha256.Sum256(append([]byte(nodeBaselinePolicyDomain), signed.Policy...))
	if !ecdsa.VerifyASN1(owner, sum[:], signed.Signature) {
		return errProductionBaseline
	}
	return nil
}

const baselineLocalMode = "same-node-local"
const baselineOfflineMode = "temporary-offline-custody"

func localCustodyApproved(p nodeBaselinePolicy, tr baselineProductionTrust) bool {
	return p.CustodyMode == baselineLocalMode && tr.CustodyMode == baselineLocalMode && p.LocalLossAccepted && tr.LocalLossAccepted
}
func offlineCustodyMode(mode string, loss bool) bool {
	return !loss && (mode == "" || mode == baselineOfflineMode)
}
func custodyModeMatches(p nodeBaselinePolicy, tr baselineProductionTrust) bool {
	return localCustodyApproved(p, tr) || (offlineCustodyMode(p.CustodyMode, p.LocalLossAccepted) && offlineCustodyMode(tr.CustodyMode, tr.LocalLossAccepted))
}
func productionPolicyTrustMatches(o nodeOptions, tr baselineProductionTrust, p nodeBaselinePolicy, mode string) bool {
	return p.validTime() && productionPolicyTrustShape(o, tr, p, mode)
}

// productionPolicyTrustShape is productionPolicyTrustMatches without the
// current-time check (the issued/expires pair must still be well formed).
func productionPolicyTrustShape(o nodeOptions, tr baselineProductionTrust, p nodeBaselinePolicy, mode string) bool {
	if !custodyModeMatches(p, tr) || p.Workspace != tr.Workspace || p.NodeID != tr.NodeID || p.GraphID != tr.GraphID || p.RemotePolicyEpoch == 0 || p.RemotePolicyEpoch > (1<<53)-1 || p.Capture.GraphID != p.GraphID || p.Capture.PolicyEpoch != p.RemotePolicyEpoch || p.RecoveryFingerprint != tr.RecoveryFingerprint || p.ReceiptFingerprint != tr.ReceiptFingerprint ||
		!recoveryFingerprint.MatchString(p.EnvelopeSHA256) || p.SourceDevice == 0 || p.SourceInode == 0 ||
		!p.validWindow() || p.Capture.Scope.Workspace != p.Workspace || p.Capture.Scope.Sender != p.NodeID || p.Capture.Scope.Receiver != p.NodeID || p.Capture.Scope.Dataset != "all" ||
		((mode == "backup") && !p.AllowBackup) || ((mode == "restore") && !p.AllowRestore) {
		return false
	}
	// Recovery private key is separate from live DB neighborhood, enrolled
	// state/counters, credential and any spool/scratch/recovery directory.
	for _, name := range []string{filepath.Dir(p.Capture.Source), filepath.Dir(p.Capture.SpoolPath), p.Capture.Scratch, o.state, o.credential, p.RestoreCipherDir, p.RecoveryTarget} {
		if name != "" && !nodePathsDisjoint(tr.RecoveryPrivatePath, name) {
			return false
		}
	}
	return true
}

func exactProductionSource(p nodeBaselinePolicy) error {
	source := p.Capture.Source
	if !canonicalNodePath(source) {
		return errProductionBaseline
	}
	var st unix.Stat_t
	if unix.Lstat(source, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || st.Dev != p.SourceDevice || st.Ino != p.SourceInode || st.Uid != p.SourceUID || st.Size < 100 {
		return errProductionBaseline
	}
	return nil
}
func productionScratch(p nodeBaselinePolicy, requireFree bool) error {
	d := p.Capture.Scratch
	var st unix.Stat_t
	var fs unix.Statfs_t
	var parent unix.Stat_t
	if !canonicalNodePath(d) || unix.Lstat(d, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFDIR || st.Uid != uint32(os.Geteuid()) || st.Mode&0777 != 0700 ||
		unix.Stat(filepath.Dir(d), &parent) != nil || parent.Dev == st.Dev || unix.Statfs(d, &fs) != nil || fs.Type != unix.TMPFS_MAGIC || fs.Flags&(unix.ST_NOSUID|unix.ST_NODEV|unix.ST_NOEXEC) != (unix.ST_NOSUID|unix.ST_NODEV|unix.ST_NOEXEC) {
		return errProductionBaseline
	}
	return productionScratchBudget(p.Capture, fs, requireFree)
}

// Repeated source-fence checks must still enforce the mount capacity, not
// reserve another full image while the first plaintext image occupies tmpfs.
// The independent capture budget also checks available space before VACUUM.
func productionScratchBudget(capture snapshot.FullBaselineRequest, fs unix.Statfs_t, requireFree bool) error {
	if fs.Bsize <= 0 || capture.ScratchQuotaBytes <= 0 || capture.MaxPlainBytes <= 0 ||
		uint64(fs.Blocks) > uint64(capture.ScratchQuotaBytes)/uint64(fs.Bsize) ||
		uint64(fs.Blocks) < (uint64(capture.MaxPlainBytes)+uint64(fs.Bsize)-1)/uint64(fs.Bsize) ||
		(requireFree && uint64(fs.Bavail) < (uint64(capture.MaxPlainBytes)+uint64(fs.Bsize)-1)/uint64(fs.Bsize)) {
		return errProductionBaseline
	}
	return nil
}
func productionRecoveryKey(ctx context.Context, tr baselineProductionTrust, p nodeBaselinePolicy, deps baselineProductionDependencies) (hpke.PrivateKey, error) {
	// Separate persistent filesystem, not source device or volatile key path.
	var st unix.Stat_t
	var fs unix.Statfs_t
	file := tr.RecoveryPrivatePath
	if !canonicalNodePath(file) || unix.Lstat(file, &st) != nil || !nodePrivateFile(st) || (st.Dev == p.SourceDevice && !(deps.Provisioned != nil && localCustodyApproved(p, tr))) ||
		unix.Statfs(file, &fs) != nil || fs.Type == unix.TMPFS_MAGIC || fs.Type == unix.RAMFS_MAGIC ||
		deps.VerifyRecoveryStorage(ctx, p, file) != nil {
		return nil, errProductionBaseline
	}
	raw, err := nodeRead(file, 4096)
	if err != nil {
		return nil, errProductionBaseline
	}
	defer clear(raw)
	private, err := hpke.MLKEM768X25519().NewPrivateKey(raw)
	if err != nil {
		return nil, errProductionBaseline
	}
	sum := sha256.Sum256(private.PublicKey().Bytes())
	if hex.EncodeToString(sum[:]) != tr.RecoveryFingerprint {
		return nil, errProductionBaseline
	}
	return private, nil
}

// newProductionBaselineBindings is never called by the current default CLI.
// It concretely binds local signed trust, independent remote current policy,
// exact enrolled engine transport, actual opaque recovery envelope read and
// source path/identity checks. Production cannot construct it without the
// independently pinned graph/owner and real lifecycle/recovery capabilities.
func newProductionBaselineBindings(o nodeOptions, op string, deps baselineProductionDependencies) (*nodeBaselineBindings, error) {
	mode := ""
	if op == "backup-baseline" {
		mode = "backup"
	} else if op == "restore-baseline" {
		mode = "restore"
	}
	if mode == "" || !validReceiverFingerprint(deps.OwnerFingerprint) || !recoveryFingerprint.MatchString(deps.GraphID) || deps.VerifyRecoveryStorage == nil {
		return nil, errProductionBaseline
	}
	pacer := &productionRequestPacer{}
	load := func(ctx context.Context, session *nodeclient.Session, p nodeBaselinePolicy) (baselineProductionTrust, error) {
		tr, owner, err := loadBaselineTrust(o, deps)
		if err != nil || !productionPolicyTrustMatches(o, tr, p, mode) || readProvisionedProductionPolicy(o, owner, p, deps) != nil {
			return baselineProductionTrust{}, errProductionBaseline
		}
		if _, err := session.SessionBaselineHTTPClient(p.TransportEndpoint); err != nil {
			return baselineProductionTrust{}, errProductionBaseline
		}
		return tr, nil
	}
	current := func(ctx context.Context, session *nodeclient.Session, p nodeBaselinePolicy) error {
		tr, err := load(ctx, session, p)
		if err != nil {
			return err
		}
		if err := pacer.wait(ctx, time.Duration(tr.RequestIntervalMillis)*time.Millisecond); err != nil {
			return err
		}
		if _, err := load(ctx, session, p); err != nil {
			return err
		}
		k := p.Capture.Scope
		i := chunkwire.BaselinePolicyIntent{Action: chunkwire.VerifyBaselinePolicy, Workspace: p.Workspace, ActorNode: p.NodeID, Dataset: k.Dataset, Sender: k.Sender, Receiver: k.Receiver, KeyID: k.KeyID, KeyEpoch: p.Capture.KeyEpoch, Generation: p.Capture.Generation, RecoveryFingerprint: p.RecoveryFingerprint, EnvelopeSHA256: p.EnvelopeSHA256, Mode: mode, GraphID: p.GraphID, PolicyEpoch: p.RemotePolicyEpoch}
		return session.VerifyBaselinePolicy(ctx, i)
	}
	b := &nodeBaselineBindings{
		PolicyAuthority: func(context.Context, *nodeclient.Session) (*ecdsa.PublicKey, error) {
			_, owner, err := loadBaselineTrust(o, deps)
			return owner, err
		},
		VerifyCurrent: current,
		BeforePrivateRequest: func(ctx context.Context, session *nodeclient.Session, p nodeBaselinePolicy, i chunkwire.Intent) error {
			tr, err := load(ctx, session, p)
			if err != nil {
				return err
			}
			weight := 1
			if i.Action == "ensure_range" {
				weight = i.Count
			}
			if err := pacer.waitWeighted(ctx, time.Duration(tr.RequestIntervalMillis)*time.Millisecond, weight); err != nil {
				return err
			}
			_, err = load(ctx, session, p)
			return err
		},
		ReceiptAuthority: func(ctx context.Context, session *nodeclient.Session, p nodeBaselinePolicy) (*ecdsa.PublicKey, error) {
			tr, err := load(ctx, session, p)
			if err != nil {
				return nil, err
			}
			return readPinnedBaselinePublic(tr.ReceiptPublicPath, p.ReceiptFingerprint)
		},
		PrivateHTTPClient: func(ctx context.Context, session *nodeclient.Session, p nodeBaselinePolicy) (*http.Client, error) {
			if _, err := load(ctx, session, p); err != nil {
				return nil, err
			}
			return session.SessionBaselineHTTPClient(p.TransportEndpoint)
		},
		WithSourceFence: func(ctx context.Context, session *nodeclient.Session, p nodeBaselinePolicy, run func(context.Context, func(context.Context) error) error) error {
			if mode != "backup" || current(ctx, session, p) != nil {
				return errProductionBaseline
			}
			return withCoordinatedCoreSourceLease(ctx, p, func(leaseCtx context.Context, recheck func(context.Context) error) error {
				if leaseCtx == nil || recheck == nil {
					return errProductionBaseline
				}
				check := func(ctx context.Context) error {
					if err := ctx.Err(); err != nil {
						return err
					}
					if recheck(ctx) != nil || exactProductionSource(p) != nil || productionScratch(p, false) != nil || (p.CustodyMode == baselineLocalMode && (deps.Provisioned == nil || verifyLocalCorePins(deps.Provisioned.anchor) != nil)) {
						return errProductionBaseline
					}
					return nil
				}
				if err := check(leaseCtx); err != nil {
					return err
				}
				if err := productionScratch(p, true); err != nil {
					return snapshot.ErrBaselineQuota
				}
				if err := run(leaseCtx, check); err != nil {
					return err
				}
				return check(leaseCtx)
			})
		},
		ResolveCodec: func(ctx context.Context, session *nodeclient.Session, p nodeBaselinePolicy) (unwrappedNodeBaselineCodec, error) {
			bad := unwrappedNodeBaselineCodec{}
			if err := current(ctx, session, p); err != nil {
				return bad, err
			}
			tr, err := load(ctx, session, p)
			if err != nil {
				return bad, err
			}
			private, err := productionRecoveryKey(ctx, tr, p, deps)
			if err != nil {
				return bad, errors.New("protected recovery key or custody check failed")
			}
			k := p.Capture.Scope
			scope := snapshotstream.KeyEnvelopeScope{Purpose: "snapshot", KeyScope: snapshotstream.ChunkKeyScope{Workspace: p.Workspace, Dataset: k.Dataset, Sender: k.Sender, Receiver: k.Receiver, KeyID: k.KeyID, KeyEpoch: p.Capture.KeyEpoch, RecoveryFingerprint: p.RecoveryFingerprint}, EnvelopeSHA256: p.EnvelopeSHA256}
			transport, err := nodeclient.NewSessionKeyEnvelopeTransport(session)
			if err != nil {
				return bad, err
			}
			if err := pacer.wait(ctx, time.Duration(tr.RequestIntervalMillis)*time.Millisecond); err != nil {
				return bad, err
			}
			if _, err := load(ctx, session, p); err != nil {
				return bad, err
			}
			wrapped, err := transport.Read(ctx, scope)
			if err != nil {
				return bad, errors.New("approved remote recovery envelope read not confirmed")
			}
			defer clear(wrapped)
			handle, err := snapshotstream.OpenSnapshotRecoveryEnvelope(scope, wrapped, private)
			if err != nil {
				return bad, errors.New("approved recovery envelope authentication failed")
			}
			codec, err := snapshotstream.New(handle, p.Capture.MaxPlainBytes)
			if err != nil {
				return bad, err
			}
			return unwrappedNodeBaselineCodec{Codec: codec, Scope: p.Capture.Scope, Generation: p.Capture.Generation, KeyEpoch: p.Capture.KeyEpoch, WrappedKeyRef: p.WrappedKeyRef, RecoveryFingerprint: p.RecoveryFingerprint}, nil
		},
	}
	if deps.Provisioned != nil {
		b.ReadSignedPolicy = func(context.Context, *nodeclient.Session) ([]byte, error) {
			cfg, err := deps.Provisioned.read()
			if err != nil {
				return nil, err
			}
			return bytes.Clone(cfg.bundle.Policy), nil
		}
	}
	return b, nil
}

// Wait is always invoked before proof allocation, never while the enrolled
// sequence lock is held. It serializes all native machine calls of one
// explicit operation without retrying a failed/ambiguous request.
type productionRequestPacer struct {
	mu   sync.Mutex
	last time.Time
}

func (p *productionRequestPacer) wait(ctx context.Context, interval time.Duration) error {
	return p.waitWeighted(ctx, interval, 1)
}

// A compact range debits the same shared admission budget once per member.
// Respect the signed minimum interval per debit, not just per HTTP request.
func (p *productionRequestPacer) waitWeighted(ctx context.Context, interval time.Duration, weight int) error {
	if interval < 4*time.Second || interval > time.Minute || weight < 1 || weight > 4 {
		return errProductionBaseline
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if delay := time.Until(p.last.Add(interval * time.Duration(weight))); delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	p.last = time.Now()
	return nil
}

func readProvisionedProductionPolicy(o nodeOptions, owner *ecdsa.PublicKey, p nodeBaselinePolicy, deps baselineProductionDependencies) error {
	if deps.Provisioned != nil {
		cfg, err := deps.Provisioned.read()
		if err != nil || cfg.policy != p {
			return errProductionBaseline
		}
		return nil
	}
	return readCurrentProductionPolicy(o, owner, p)
}
