//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/hpke"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	tinkkeyset "github.com/tink-crypto/tink-go/v2/keyset"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshot"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
	"golang.org/x/sys/unix"
)

var errJoinR2Native = errors.New("R2 Join native restore unavailable")

type r2JoinTrust struct {
	Workspace           string `json:"workspace"`
	Graph               string `json:"graph"`
	Node                string `json:"node"`
	RecoveryFingerprint string `json:"recoveryFingerprint"`
	RecoveryPrivatePath string `json:"recoveryPrivatePath"`
	PermitDirectory     string `json:"permitDirectory"`
	ReceiptPublicPath   string `json:"receiptPublicPath"`
	// Same-node rebaseline validation (auto + same-node-local): the source
	// node runs only the detached validation tick with a dedicated validation
	// recovery key; it never enters the Join restore/import flow.
	SameNodeValidationOnly bool `json:"sameNodeValidationOnly,omitempty"`
}

func readR2JoinTrust() (r2JoinTrust, *ecdsa.PublicKey, error) {
	home, e := os.UserHomeDir()
	if e != nil {
		return r2JoinTrust{}, nil, errJoinR2Native
	}
	return readR2JoinTrustAt(home)
}

func readR2JoinTrustAt(home string) (r2JoinTrust, *ecdsa.PublicKey, error) {
	if !canonicalNodePath(home) {
		return r2JoinTrust{}, nil, errJoinR2Native
	}
	return readR2TrustFile(configuredReplicaTrustFile(home))
}

var errSameNodeValidationTrust = errors.New("same_node_validation_trust_invalid")

// readSameNodeValidationTrustAt loads the dedicated same-node validation trust
// (validation-trust.json). It accepts only a sameNodeValidationOnly manifest,
// so a Join trust copied there never drives the validator. The Join trust
// path is not read.
func readSameNodeValidationTrustAt(home string) (r2JoinTrust, *ecdsa.PublicKey, error) {
	if !canonicalNodePath(home) {
		return r2JoinTrust{}, nil, fmt.Errorf("%w: HOME is not a canonical absolute path", errSameNodeValidationTrust)
	}
	path := configuredValidationTrustFile(home)
	if path == "" {
		return r2JoinTrust{}, nil, fmt.Errorf("%w: WICK_VALIDATION_TRUST_FILE must be a clean absolute path", errSameNodeValidationTrust)
	}
	if join := configuredReplicaTrustFile(home); join != "" && join == path {
		return r2JoinTrust{}, nil, fmt.Errorf("%w: %s is also the Join trust path; same-node validation needs its own file", errSameNodeValidationTrust, path)
	}
	t, pin, e := readR2TrustFile(path)
	if e != nil {
		return t, nil, fmt.Errorf("%w: %s or its permit dir/join.der fail the loader: %v", errSameNodeValidationTrust, path, e)
	}
	if !t.SameNodeValidationOnly {
		return t, nil, fmt.Errorf("%w: %s is not a sameNodeValidationOnly trust", errSameNodeValidationTrust, path)
	}
	return t, pin, nil
}

// sameNodeValidationTrustPresent reports whether the dedicated validation
// trust file exists (valid or not), i.e. same-node validation is configured.
func sameNodeValidationTrustPresent(home string) bool {
	path := configuredValidationTrustFile(home)
	if path == "" {
		return os.Getenv("WICK_VALIDATION_TRUST_FILE") != ""
	}
	_, e := os.Lstat(path)
	return !errors.Is(e, os.ErrNotExist)
}

func joinTrustAbsent(home string) bool {
	path := configuredReplicaTrustFile(home)
	if path == "" {
		return false
	}
	_, e := os.Lstat(path)
	return errors.Is(e, os.ErrNotExist)
}

// readRebaselineValidatorTrust picks the trust for a staged validation
// assignment: the dedicated same-node validation trust when it exists,
// otherwise the Join trust (a recipient validator, or a legacy same-node
// trust written at the Join path).
func readRebaselineValidatorTrust() (r2JoinTrust, *ecdsa.PublicKey, error) {
	home, e := os.UserHomeDir()
	if e != nil {
		return r2JoinTrust{}, nil, fmt.Errorf("%w: HOME unavailable", errSameNodeValidationTrust)
	}
	if sameNodeValidationTrustPresent(home) {
		return readSameNodeValidationTrustAt(home)
	}
	return readR2JoinTrustAt(home)
}

func readR2TrustFile(trustPath string) (r2JoinTrust, *ecdsa.PublicKey, error) {
	var t r2JoinTrust
	if !canonicalNodePath(trustPath) {
		return t, nil, errJoinR2Native
	}
	raw, e := nodeRead(trustPath, 16384)
	if e != nil || json.Unmarshal(raw, &t) != nil || !canonicalNodePath(t.PermitDirectory) || !canonicalNodePath(t.RecoveryPrivatePath) || !canonicalNodePath(t.ReceiptPublicPath) {
		return t, nil, errJoinR2Native
	}
	dir, e := openNodeStateDirectory(t.PermitDirectory)
	if e != nil {
		return t, nil, e
	}
	dir.Close()
	raw, e = nodeRead(filepath.Join(t.PermitDirectory, "join.der"), 4096)
	if e != nil {
		return t, nil, e
	}
	p, e := x509.ParsePKIXPublicKey(raw)
	if e != nil {
		return t, nil, e
	}
	pin, ok := p.(*ecdsa.PublicKey)
	if !ok {
		return t, nil, errJoinR2Native
	}
	return t, pin, nil
}
func r2JoinRecovery(t r2JoinTrust) (hpke.PrivateKey, error) {
	return readPinnedRecoveryKey(t.RecoveryPrivatePath, t.RecoveryFingerprint)
}
func readPinnedRecoveryKey(path, fingerprint string) (hpke.PrivateKey, error) {
	raw, e := nodeRead(path, 4096)
	if e != nil {
		return nil, e
	}
	defer clear(raw)
	key, e := hpke.MLKEM768X25519().NewPrivateKey(raw)
	if e != nil {
		return nil, e
	}
	h := sha256.Sum256(key.PublicKey().Bytes())
	if hex.EncodeToString(h[:]) != fingerprint {
		return nil, errJoinR2Native
	}
	return key, nil
}
func r2JoinSourceDecision(p nodeclient.SignedJoinRestorePermit) nodeclient.JoinDecision {
	i := p.Intent
	return nodeclient.JoinDecision{Workspace: i.Workspace, GraphID: i.GraphID, TicketHash: i.TicketHash, SourceNode: i.SourceNode, Dataset: i.Dataset, Strategy: "logical-merge", ManifestDigest: i.ManifestDigest, ReceiptDigest: i.ReceiptDigest, Generation: i.Generation, KeyEpoch: i.KeyEpoch}
}

// Source rewraps only the existing independently owner-pinned snapshot key
// to the exact signed recipient. The original database and immutable
// ciphertext are never read or resealed here. No local keys are exported.
func prepareR2JoinSourceEnvelope(ctx context.Context, s pairingStatus, stateDir *os.File, session *nodeclient.Session, raw nodeclient.SignedJoinRestorePermit, t r2JoinTrust, pin *ecdsa.PublicKey) (string, error) {
	i := raw.Intent
	if t.Node != s.NodeID || i.SourceNode != s.NodeID || i.Workspace != t.Workspace || i.GraphID != t.Graph || filepath.Base(t.PermitDirectory) != "source-join-"+i.TicketHash {
		return "Waiting for exact source Join trust", errJoinR2Native
	}
	d := r2JoinSourceDecision(raw)
	permit, e := nodeclient.VerifyJoinRestorePermit(raw, pin, d, s.NodeID, t.RecoveryFingerprint, time.Now())
	if e != nil {
		return "Restore approval not verified", e
	}
	// Once a successor root is locally finalized, the historical source
	// recovery envelope is never a fallback. Active lineage recipient
	// recovery is performed only by the exact workspace-custody grant.
	if _, e := os.Lstat(filepath.Join(s.State, rebaselineActiveFile)); !os.IsNotExist(e) {
		return "Active source requires exact successor workspace recovery", errJoinR2Native
	}
	if i.WorkspaceRecoveryFingerprint != "" {
		return "Workspace custodian prepares recipient recovery; source not needed", nil
	}
	o := nodeOptions{state: s.State, credential: s.Credential}
	a, e := readBaselineRootAnchor(o)
	if e != nil {
		return "Source anchor unavailable", e
	}
	v, e := (&baselineProvisionedSource{o: o, anchor: a}).read()
	if e != nil || v.policy.RecoveryFingerprint != t.RecoveryFingerprint || v.trust.RecoveryPrivatePath != t.RecoveryPrivatePath || v.policy.GraphID != i.GraphID || v.policy.RemotePolicyEpoch != i.PolicyEpoch {
		return "Source backup policy unavailable", errJoinR2Native
	}
	if e = sourceJoinEvidence(o, stateDir, d); e != nil {
		return "Source backup receipt unavailable", e
	}
	// Scope must match the exact retained source recovery envelope and key.
	original, e := readPreparedBaselineEnvelope(s.State, s.Workspace, s.NodeID)
	if e != nil {
		return "Source key envelope unavailable", e
	}
	defer clear(original.Ciphertext)
	oldScope := original.scope()
	if oldScope.KeyScope.KeyEpoch != i.KeyEpoch || oldScope.KeyScope.RecoveryFingerprint != i.SourceRecoveryFingerprint || oldScope.KeyScope.Dataset != i.Dataset || oldScope.KeyScope.KeyID != v.policy.Capture.Scope.KeyID || oldScope.EnvelopeSHA256 != v.policy.EnvelopeSHA256 {
		return "Source key scope mismatch", errJoinR2Native
	}
	dir, e := openNodeStateDirectory(t.PermitDirectory)
	if e != nil {
		return "Source Join storage unavailable", e
	}
	defer dir.Close()
	name := "r2-restore-" + i.ManifestDigest + ".envelope"
	path := filepath.Join(t.PermitDirectory, name)
	body, e := nodeRead(path, 16<<10)
	if errors.Is(e, os.ErrNotExist) {
		if permit.EnvelopeDigest() != "" {
			return "Retained recipient envelope unavailable", errJoinR2Native
		}
		private, e := r2JoinRecovery(t)
		if e != nil {
			return "Source recovery unavailable", e
		}
		h, e := snapshotstream.OpenSnapshotRecoveryEnvelope(oldScope, original.Ciphertext, private)
		if e != nil {
			return "Source key unwrap rejected", e
		}
		pub, e := permit.RecipientPublic()
		if e != nil {
			return "Recipient key unavailable", e
		}
		newScope := oldScope.KeyScope
		newScope.Receiver = i.RecipientNode
		newScope.RecoveryFingerprint = i.RecipientRecoveryFingerprint
		_, body, e = snapshotstream.PrepareSnapshotRecoveryEnvelope(newScope, pub, h)
		if e != nil {
			return "Recipient key envelope failed", e
		}
		if e = nodePublish(dir, name, body); e != nil {
			clear(body)
			return "Cannot persist recipient envelope", e
		}
	} else if e != nil {
		return "Recipient envelope unreadable", e
	}
	defer clear(body)
	digest := sha256.Sum256(body)
	if permit.EnvelopeDigest() != "" && permit.EnvelopeDigest() != hex.EncodeToString(digest[:]) {
		return "Recipient envelope digest mismatch", errJoinR2Native
	}
	if permit.EnvelopeReady() {
		return "R2 recovery envelope ready", nil
	}
	if e = ctx.Err(); e != nil {
		return "Source restore cancelled", e
	}
	if e = sourceJoinEvidence(o, stateDir, d); e != nil {
		return "Source backup receipt changed", e
	}
	if e = session.PublishJoinR2Envelope(ctx, permit, body, v.policy.Capture.ExpectedSchema); e != nil {
		return "Recipient envelope awaiting acknowledgement", e
	}
	return "R2 recovery envelope published", nil
}

// Verified R2 snapshot preview is intentionally not an import receipt.
// It records aggregate eligible tables after exact ciphertext, source schema,
// SQLite integrity and foreign-key verification; it never reads or returns
// field values, sessions, credentials, or raw data from the backup.
type r2JoinPreview struct {
	ManifestDigest        string `json:"manifestDigest"`
	ReceiptDigest         string `json:"receiptDigest"`
	SchemaDigest          string `json:"schemaDigest"`
	ConnectorCount        int64  `json:"connectorCount"`
	CustomDefinitionCount int64  `json:"customDefinitionCount"`
	VerifiedAt            int64  `json:"verifiedAt"`
}

func r2JoinIntent(m snapshotstream.ChunkManifest) snapshotstream.BaselineIntent {
	return snapshotstream.BaselineIntent{Scope: snapshotstream.Scope{Workspace: m.Workspace, Sender: m.Sender, Receiver: m.Receiver, Dataset: m.Dataset, SnapshotID: m.SnapshotID, KeyID: m.KeyID, PlainBytes: m.PlainBytes}, Generation: m.Generation, KeyEpoch: m.KeyEpoch, GraphID: m.GraphID, PolicyEpoch: m.PolicyEpoch}
}

// Own limit for the validator report, independent of the tick budget.
var rebaselineValidatorReportLimit = 90 * time.Second

const cfgJoinR2Runtime = "join_r2_restore_runtime"
const cfgJoinR2Scratch = "join_r2_plain_scratch"

func r2NoswapMount(mountinfo, path string) bool {
	for _, line := range strings.Split(mountinfo, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 10 || fields[4] != path {
			continue
		}
		sep := 0
		for j, v := range fields {
			if v == "-" {
				sep = j
				break
			}
		}
		if sep < 6 || sep+3 >= len(fields) || fields[sep+1] != "tmpfs" {
			return false
		}
		for _, option := range strings.Split(fields[sep+3], ",") {
			if option == "noswap" {
				return true
			}
		}
	}
	return false
}
func r2JoinScratchChecked(configured string, plain int64) (string, func() error, error) {
	if configured == "" {
		configured = "/dev/shm"
	}
	if !canonicalNodePath(configured) || plain <= 0 || plain > 512<<20 {
		return "", func() error { return nil }, errJoinR2Native
	}
	// Do not allow plaintext to spill into unverified swap. Prefer a
	// dedicated tmpfs mounted noswap (Linux >=6.4). Verify its exact mount
	// point/options from the kernel, not a config boolean. On a host with
	// no active swap a trusted tmpfs can also be used.
	swap, e := r2SwapActive()
	if e != nil {
		return "", func() error { return nil }, errJoinR2Native
	}
	if swap {
		mounts, e := os.ReadFile("/proc/self/mountinfo")
		if e != nil || !r2NoswapMount(string(mounts), configured) {
			return "", func() error { return nil }, errJoinR2Native
		}
	}
	root, e := os.Lstat(configured)
	if e != nil || !root.IsDir() || root.Mode()&os.ModeSymlink != 0 {
		return "", func() error { return nil }, errJoinR2Native
	}
	var fs unix.Statfs_t
	if unix.Statfs(configured, &fs) != nil || fs.Type != unix.TMPFS_MAGIC || fs.Flags&(unix.ST_NOSUID|unix.ST_NODEV|unix.ST_NOEXEC) != (unix.ST_NOSUID|unix.ST_NODEV|unix.ST_NOEXEC) || int64(fs.Bavail)*fs.Bsize < plain+(8<<20) {
		return "", func() error { return nil }, errJoinR2Native
	}
	dir, e := os.MkdirTemp(configured, "wick-r2-join-")
	if e != nil {
		return "", func() error { return nil }, e
	}
	if e = os.Chmod(dir, 0700); e != nil {
		os.RemoveAll(dir)
		return "", func() error { return nil }, e
	}
	created, e := os.Lstat(dir)
	if e != nil || !created.IsDir() || created.Mode().Perm() != 0700 {
		_ = os.RemoveAll(dir)
		return "", func() error { return nil }, errJoinR2Native
	}
	return dir, func() error {
		currentRoot, e := os.Lstat(configured)
		if e != nil || !os.SameFile(root, currentRoot) {
			return errJoinR2Native
		}
		current, e := os.Lstat(dir)
		if e != nil || !os.SameFile(created, current) || current.Mode().Perm() != 0700 {
			return errJoinR2Native
		}
		if e := os.RemoveAll(dir); e != nil {
			return e
		}
		if _, e := os.Lstat(dir); !errors.Is(e, os.ErrNotExist) {
			return errJoinR2Native
		}
		currentRoot, e = os.Lstat(configured)
		if e != nil || !os.SameFile(root, currentRoot) {
			return errJoinR2Native
		}
		return nil
	}, nil
}

// The old preview path retains its existing cleanup signature. Detached
// rebaseline proof uses the checked cleanup and refuses to attest on failure.
func r2JoinScratch(configured string, plain int64) (string, func(), error) {
	dir, cleanup, err := r2JoinScratchChecked(configured, plain)
	return dir, func() { _ = cleanup() }, err
}
func r2JoinPreviewSQLite(ctx context.Context, path string, i nodeclient.JoinRestoreIntent, schema string) (r2JoinPreview, error) {
	result := r2JoinPreview{ManifestDigest: i.ManifestDigest, ReceiptDigest: i.ReceiptDigest, SchemaDigest: schema, VerifiedAt: time.Now().UnixMilli()}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: "mode=ro&immutable=1&_pragma=trusted_schema(0)&_pragma=query_only(1)&_pragma=temp_store(2)"}
	db, e := sql.Open("sqlite", u.String())
	if e != nil {
		return result, errJoinR2Native
	}
	defer db.Close()
	if e = db.QueryRowContext(ctx, "SELECT count(*) FROM main.connectors").Scan(&result.ConnectorCount); e != nil || result.ConnectorCount < 0 {
		return result, errJoinR2Native
	}
	if e = db.QueryRowContext(ctx, "SELECT count(*) FROM main.custom_connectors").Scan(&result.CustomDefinitionCount); e != nil || result.CustomDefinitionCount < 0 {
		return result, errJoinR2Native
	}
	return result, nil
}
func (c *pairingController) r2JoinRecipientTick(ctx context.Context, s pairingStatus, session *nodeclient.Session, raw nodeclient.SignedJoinRestorePermit, t r2JoinTrust, pin *ecdsa.PublicKey, decision nodeclient.JoinDecision) (string, error) {
	if t.Node != s.NodeID || raw.Intent.RecipientNode != s.NodeID || raw.Intent.Workspace != t.Workspace || raw.Intent.GraphID != t.Graph {
		return "Restore target identity mismatch", errJoinR2Native
	}
	permit, e := nodeclient.VerifyJoinRestorePermit(raw, pin, decision, s.NodeID, t.RecoveryFingerprint, time.Now())
	if e != nil {
		return "Restore approval not verified", e
	}
	if !permit.EnvelopeReady() {
		return "Waiting for recipient recovery envelope", nil
	}
	i := permit.Intent()
	previewPath := filepath.Join(t.PermitDirectory, "r2-restore-"+i.ManifestDigest+".verified-preview.json")
	if old, e := nodeRead(previewPath, 4096); e == nil {
		var p r2JoinPreview
		if json.Unmarshal(old, &p) != nil || p.ManifestDigest != i.ManifestDigest || p.ReceiptDigest != i.ReceiptDigest || p.SchemaDigest != permit.SchemaDigest() || p.ConnectorCount < 0 || p.CustomDefinitionCount < 0 || p.VerifiedAt <= 0 {
			return "R2 preview journal mismatch", errJoinR2Native
		}
		if e = session.ReportJoinR2Preview(ctx, permit, old); e != nil {
			return "R2 snapshot verified · Gate acknowledgement pending", e
		}
		return fmt.Sprintf("R2 snapshot verified · %d connector records · awaiting approved import", p.ConnectorCount), nil
	} else if !errors.Is(e, os.ErrNotExist) {
		return "R2 preview journal unreadable", e
	}
	remote, e := session.ReadJoinR2Manifest(ctx, permit)
	if e != nil {
		return "Waiting for verified R2 manifest", e
	}
	m := remote.Manifest
	intent := r2JoinIntent(m)
	if m.Workspace != i.Workspace || m.Sender != i.SourceNode || m.Receiver != i.SourceNode || m.Dataset != i.Dataset || m.GraphID != i.GraphID || m.Generation != i.Generation || m.KeyEpoch != i.KeyEpoch || m.PolicyEpoch != i.PolicyEpoch {
		return "R2 manifest scope mismatch", errJoinR2Native
	}
	rawKey, e := nodeRead(t.ReceiptPublicPath, 4096)
	if e != nil {
		return "Receipt authority unavailable", e
	}
	parsed, e := x509.ParsePKIXPublicKey(rawKey)
	if e != nil {
		return "Receipt authority invalid", e
	}
	receiptPin, ok := parsed.(*ecdsa.PublicKey)
	if !ok || snapshotstream.VerifyHistoricalChunkReceipt(receiptPin, intent, m, i.ManifestDigest, &remote.Receipt) != nil {
		return "Source receipt verification failed", errJoinR2Native
	}
	home, e := os.UserHomeDir()
	if e != nil {
		return "R2 cache unavailable", e
	}
	cachePath := filepath.Join(home, ".local", "share", "wick-control-plane", "join-r2", i.TicketHash)
	if !nodePathsDisjoint(cachePath, s.State) || !nodePathsDisjoint(cachePath, s.Credential) || !nodePathsDisjoint(cachePath, t.PermitDirectory) {
		return "R2 cache path invalid", errJoinR2Native
	}
	cacheDir, e := privatePairParent(home, cachePath)
	if e != nil {
		return "R2 cache unavailable", e
	}
	defer cacheDir.Close()
	cache, e := snapshotstream.NewJoinChunkCache(cachePath, intent, m, i.ManifestDigest)
	if e != nil {
		return "R2 cache unavailable", e
	}
	count, verified, missing, e := cache.Scan(ctx)
	if e != nil {
		return "R2 cache integrity failed", e
	}
	var disk unix.Statfs_t
	if unix.Fstatfs(int(cacheDir.Fd()), &disk) != nil || int64(disk.Bavail)*disk.Bsize < m.CipherBytes+(m.CipherBytes-verified)+(64<<20) {
		return "Waiting for private R2 restore disk space", errJoinR2Native
	}
	authorize := func(ctx context.Context) error {
		if ctx.Err() != nil || i.ExpiresAt <= time.Now().UnixMilli() {
			return errJoinR2Native
		}
		return nil
	}
	// Chunk transport itself consumes a fresh exact machine proof and the
	// authority rechecks revocation at storage read. No repeated source upload.
	open := func(ctx context.Context, e snapshotstream.ImmutableChunkRequest) (io.ReadCloser, error) {
		data, err := session.ReadJoinR2Chunk(ctx, permit, e)
		if err != nil {
			return nil, err
		}
		return io.NopCloser(bytes.NewReader(data)), nil
	}
	progress := func() string {
		return fmt.Sprintf("R2 download · %d/%d verified chunks · %d/%d bytes", count, len(m.ChunkSHA256s), verified, m.CipherBytes)
	}
	if len(missing) > 0 {
		// Give downloads their own budget. The bounded restore context still
		// governs every request and the final reconstruction.
		downloadCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		const maxChunksPerTick = 24
		for _, k := range missing[:min(len(missing), maxChunksPerTick)] {
			if _, err := cache.Step(downloadCtx, k, authorize, open); err != nil {
				if errors.Is(downloadCtx.Err(), context.DeadlineExceeded) {
					return progress(), err
				}
				return "R2 download awaiting retry", err
			}
			// A successful step has verified the exact bytes, whether the
			// chunk was already retained or was just published atomically.
			count++
			verified += min(int64(snapshotstream.ChunkBytes), m.CipherBytes-int64(k)*snapshotstream.ChunkBytes)
		}
		cancel()
	}
	if count != len(m.ChunkSHA256s) {
		return progress(), nil
	}
	// Final reconstruction checks the retained chunks again through cache.Open.
	scratchRoot, e := c.r2ScratchRoot()
	if e != nil {
		return "R2 downloaded · protected scratch refused", e
	}
	plain, cleanup, e := r2JoinScratch(scratchRoot, m.PlainBytes)
	if e != nil {
		return "R2 downloaded · waiting for protected memory scratch", e
	}
	defer cleanup()
	envelope, e := session.ReadJoinR2Envelope(ctx, permit)
	if e != nil {
		return "R2 recovery envelope unavailable", e
	}
	defer clear(envelope)
	private, e := r2JoinRecovery(t)
	if e != nil {
		return "Recipient recovery key unavailable", e
	}
	scope := snapshotstream.KeyEnvelopeScope{Purpose: "snapshot", EnvelopeSHA256: permit.EnvelopeDigest(), KeyScope: snapshotstream.ChunkKeyScope{Workspace: i.Workspace, Dataset: i.Dataset, Sender: i.SourceNode, Receiver: i.RecipientNode, KeyID: m.KeyID, KeyEpoch: i.KeyEpoch, RecoveryFingerprint: i.RecipientRecoveryFingerprint}}
	// Shared workspace key: keep the released key (best effort; an older
	// Worker that does not release it leaves the rewrap path unchanged).
	if i.WorkspaceRecoveryFingerprint != "" {
		retainReleasedWorkspaceKey(ctx, session, permit, private, t, i.Workspace, i.RecipientNode, i.RecipientRecoveryFingerprint, i.WorkspaceRecoveryFingerprint)
	}
	keyset, e := snapshotstream.OpenSnapshotRecoveryEnvelope(scope, envelope, private)
	if e != nil && i.WorkspaceRecoveryFingerprint != "" {
		// Later baselines: the Gate hands the original workspace-recovery
		// envelope; open it with the retained shared workspace key.
		keyset, e = openWithSharedWorkspaceKey(i.Workspace, i.Dataset, i.SourceNode, i.WorkspaceRecoveryKeyID, i.KeyEpoch, i.WorkspaceRecoveryFingerprint, envelope)
	}
	if e != nil {
		return "Recipient snapshot key rejected", e
	}
	codec, e := snapshotstream.New(keyset, m.PlainBytes)
	if e != nil {
		return "Snapshot codec unavailable", e
	}
	// The trusted local checks apply to already verified ciphertext. Before
	// publishing preview evidence, request the current original manifest once
	// more, consuming a fresh proof and checking live authorization at Gate.
	req := snapshotstream.ChunkRestoreRequest{Intent: intent, CipherDir: cachePath, PlainScratch: plain}
	e = snapshot.WithVerifiedJoinSQLite(ctx, codec, req, m, &remote.Receipt, receiptPin, time.Now, permit.SchemaDigest(), i.ReceiptDigest, func(ctx context.Context, _ snapshotstream.ChunkRestoreRequest, d string) error {
		if d != i.ManifestDigest {
			return errJoinR2Native
		}
		return authorize(ctx)
	}, cache.Open, func(ctx context.Context, path, digest string, recheck func() error) error {
		if digest != i.ManifestDigest || recheck() != nil {
			return errJoinR2Native
		}
		current, err := session.ReadJoinR2Manifest(ctx, permit)
		if err != nil || !reflect.DeepEqual(current, remote) {
			return errJoinR2Native
		}
		preview, err := r2JoinPreviewSQLite(ctx, path, i, permit.SchemaDigest())
		if err != nil {
			return err
		}
		dir, err := openNodeStateDirectory(t.PermitDirectory)
		if err != nil {
			return err
		}
		defer dir.Close()
		data, err := json.Marshal(preview)
		if err != nil || recheck() != nil {
			return errJoinR2Native
		}
		return nodePublish(dir, filepath.Base(previewPath), data)
	})
	if e != nil {
		return "R2 SQLite integrity or preview verification pending", e
	}
	preview, e := nodeRead(previewPath, 4096)
	if e != nil {
		return "R2 snapshot preview unavailable", e
	}
	if e = session.ReportJoinR2Preview(ctx, permit, preview); e != nil {
		return "R2 snapshot verified · Gate acknowledgement pending", e
	}
	return "R2 snapshot verified · awaiting approved import", nil
}

// One native supervised tick. It uses the existing enrollment, state lock
// and monotonic proof sequence. The R2 restore flag is deliberately separate
// from logical apply; this tick cannot write the live Wick database.
// The assignment is only an authenticated discovery hint, not a grant.
func (c *pairingController) rebaselineValidationFor(s pairingStatus) (*nodeclient.RebaselineValidationAssignment, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !s.Enrolled || !c.joinR2RuntimeEnabled() || c.rebaselineAssignmentScope != pairScope(s) || c.rebaselineAssignment == nil || !c.rebaselineAssignment.Valid() {
		return nil, false
	}
	assignment := *c.rebaselineAssignment
	return &assignment, c.rebaselineCompleted != nil && assignment == *c.rebaselineCompleted
}
func (c *pairingController) joinR2ServiceTick(ctx context.Context, s pairingStatus) (string, error) {
	if !s.Enrolled || !c.joinR2RuntimeEnabled() {
		return "R2 Join restore disabled", nil
	}
	assignment, completed := c.rebaselineValidationFor(s)
	if completed {
		return "Detached staged validation acknowledged", nil
	}
	if assignment == nil && !c.successorJoinFence() && c.r2ImportReady() {
		return "R2 snapshot verified · preparing approved portable sync", nil
	}
	var t r2JoinTrust
	var pin *ecdsa.PublicKey
	var e error
	if assignment != nil {
		// Same-node validation reads its own trust file; the Join trust is
		// used only when none exists (recipient validator / legacy layout).
		if t, pin, e = readRebaselineValidatorTrust(); e != nil {
			return "Waiting for verified rebaseline validation trust", fmt.Errorf("rebaseline_validator_trust_unavailable: %w", e)
		}
	} else {
		t, pin, e = readR2JoinTrust()
		if e != nil {
			// No Join trust at all on a same-node validator: idle, not an error.
			// A Join trust that exists but fails keeps its own error.
			if home, he := os.UserHomeDir(); he == nil && sameNodeValidationTrustPresent(home) && joinTrustAbsent(home) {
				return "Same-node validator idle · waiting for staged validation assignment", nil
			}
			return "Waiting for verified Join recovery trust", e
		}
		if t.SameNodeValidationOnly {
			return "Same-node validator idle · waiting for staged validation assignment", nil
		}
	}
	dir, lock, e := nodeState(s.State)
	if e != nil {
		if assignment != nil {
			e = fmt.Errorf("rebaseline_validator_device_lock: %w", e)
		}
		return "Waiting for protected device", e
	}
	defer dir.Close()
	defer lock.Close()
	keys, e := nodeKeys(s.Credential, s.State)
	if e != nil {
		return "Device custody unavailable", e
	}
	defer keys.clear()
	meta, device, e := loadNode(s.State, keys)
	if e != nil {
		return "Device enrollment unavailable", e
	}
	if meta.Workspace != t.Workspace || s.NodeID != t.Node {
		return "Restore device scope mismatch", errJoinR2Native
	}
	client, e := nodeclient.New(meta.Origin, meta.Workspace, c.roots, device)
	if e != nil {
		return "Gate connection unavailable", e
	}
	var enrolled protectedEnrollment
	if nodeReadJSON(filepath.Join(s.State, sessionFile), &enrolled) != nil || enrolled.NodeID != t.Node {
		return "Device session unavailable", errJoinR2Native
	}
	db, seq, e := nodeSequences(ctx, s.State, false)
	if e != nil {
		return "Device sequence unavailable", e
	}
	defer db.Close()
	session, e := client.ResumeSession(keys.session, enrolled.Envelope, nodeclient.SessionIdentity{NodeID: enrolled.NodeID, Platform: meta.Platform, Device: &device.PublicKey}, seq)
	if e != nil {
		return "Enrollment unavailable", e
	}
	if assignment != nil {
		raw, err := session.PollRebaselineValidation(ctx, assignment.OperationID)
		if err != nil {
			return "Waiting for exact staged validation permit", fmt.Errorf("rebaseline_validator_poll_failed: %w", err)
		}
		if raw == nil {
			return "Waiting for exact staged validation permit", nil
		}
		if raw.Body.ProposalSHA256 != assignment.ProposalSHA256 {
			return "Staged validation assignment changed", fmt.Errorf("rebaseline_validator_assignment_changed: permit proposal %s, assigned %s: %w", raw.Body.ProposalSHA256, assignment.ProposalSHA256, errJoinR2Native)
		}
		permit, err := nodeclient.VerifyRebaselineValidationPermit(*raw, pin, t.Workspace, t.Graph, t.Node, s.Fingerprint, t.RecoveryFingerprint, time.Now())
		if err != nil {
			return "Independent staged validation permit rejected", fmt.Errorf("rebaseline_validator_permit_rejected: %s: %w", rebaselinePermitMismatch(*raw, pin, t, s.Fingerprint, time.Now()), err)
		}
		scratchRoot, err := c.r2ScratchRoot()
		if err != nil {
			return "Staged validation scratch refused", fmt.Errorf("rebaseline_validator_scratch_refused: %w", err)
		}
		result, status, err := validateRebaselineDetachedTick(ctx, s, t, permit, session, session, scratchRoot)
		if err != nil {
			return status, fmt.Errorf("rebaseline_validator_failed: %s: %w", status, err)
		}
		if result == nil {
			return status, nil
		}
		// The verification pass can use up the tick budget; the report gets
		// its own bounded limit (tick 3 min + 90 s stays under the 5-minute
		// heartbeat window). The retained result is resent each tick until
		// acknowledged, and the authority accepts an identical resend.
		reportCtx, reportCancel := context.WithTimeout(context.WithoutCancel(ctx), rebaselineValidatorReportLimit)
		err = session.ReportRebaselineValidation(reportCtx, permit, *result)
		reportCancel()
		if err != nil {
			return "Detached verification complete · acknowledgement pending", fmt.Errorf("rebaseline_validator_report_failed: %w", err)
		}
		c.mu.Lock()
		c.rebaselineCompleted = assignment
		c.mu.Unlock()
		return "Detached staged validation acknowledged", nil
	}
	// Resolve only an independently verified retained successor ticket, never
	// old bootstrap or import marker after selection.
	successor, e := readRetainedJoinSuccessor(s, t, pin)
	if e != nil {
		return "Successor trust unavailable; old Join fenced", e
	}
	if successor != nil {
		t, e = successorJoinTrust(s, t, successor)
		if e != nil {
			return "Successor protected cache unavailable", e
		}
		if successorPreviewReady(s, t, pin, successor) {
			old, e := readOriginalJoinBootstrap(s)
			if e != nil {
				return "Successor pinned trust unavailable", e
			}
			raw, e := nodeRead(filepath.Join(t.PermitDirectory, "r2-import-ready.json"), 16384)
			var p nodeclient.SignedJoinRestorePermit
			if e != nil || json.Unmarshal(raw, &p) != nil || !successor.Successor.MatchesRestoreIntent(p.Intent) {
				return "Successor verified preview unavailable", errJoinR2Native
			}
			if e = prepareSuccessorReplicaTrust(s, t, pin, successor.Successor.Body.Decision, p, old.Token.Pins, filepath.Dir(old.RecoveryPrivatePath)); e != nil {
				return "Successor replica trust preparation unavailable", e
			}
			return "Successor R2 snapshot verified · select protected epoch 2 mapping trust", nil
		}
		permit, e := session.PollJoinR2RestoreForTicket(ctx, successor.Successor.Body.Decision.TicketHash)
		if e != nil {
			return "Waiting for exact successor R2 restore", e
		}
		if permit == nil {
			return "Waiting for successor possession and exact R2 approval", nil
		}
		if !successor.Successor.MatchesRestoreIntent(permit.Intent) {
			return "Successor restore scope mismatch", errJoinR2Native
		}
		if permit.Preview != nil {
			if e = retainSuccessorPreview(t, pin, s, successor, *permit); e != nil {
				return "Successor preview acknowledgement rejected", e
			}
			old, e := readOriginalJoinBootstrap(s)
			if e != nil {
				return "Successor pinned trust unavailable", e
			}
			if e = prepareSuccessorReplicaTrust(s, t, pin, successor.Successor.Body.Decision, *permit, old.Token.Pins, filepath.Dir(old.RecoveryPrivatePath)); e != nil {
				return "Successor replica trust preparation unavailable", e
			}
			return "Successor R2 snapshot verified · select protected epoch 2 mapping trust", nil
		}
		return c.r2JoinRecipientTick(ctx, s, session, *permit, t, pin, successor.Successor.Body.Decision)
	}
	if c.successorJoinFence() {
		q, sourcePin, e := readSourceSuccessor(s, dir)
		if e != nil || q == nil || !sourcePin.Equal(pin) {
			return "Waiting for exact approved source successor", errJoinR2Native
		}
		previousDir := t.PermitDirectory
		t, e = sourceSuccessorChild(s, t, *q)
		if e != nil {
			return "Source successor child unavailable", e
		}
		if raw, e := nodeRead(filepath.Join(t.PermitDirectory, "r2-import-ready.json"), 16384); e == nil {
			var p nodeclient.SignedJoinRestorePermit
			if json.Unmarshal(raw, &p) != nil || !currentSourceSuccessorIntent(s, dir, *q, p) {
				return "Source successor preview invalid", errJoinR2Native
			}
			if e = prepareSuccessorReplicaTrust(s, t, pin, q.Trust.Claims.Decision, p, q.Trust.Claims.Pins, previousDir); e != nil {
				return "Source successor replica trust preparation unavailable", e
			}
			return "Successor R2 preview verified · select protected epoch 2 mapping trust", nil
		} else if !os.IsNotExist(e) {
			return "Source successor preview unavailable", e
		}
		p, e := session.PollJoinR2RestoreForTicket(ctx, q.Trust.Claims.Decision.TicketHash)
		if e != nil {
			return "Waiting for exact source successor R2 preview", e
		}
		if p == nil || p.Preview == nil {
			return "Waiting for recipient verified successor R2 preview", nil
		}
		if !currentSourceSuccessorIntent(s, dir, *q, *p) {
			return "Source successor scope mismatch", errJoinR2Native
		}
		if e = prepareSuccessorReplicaTrust(s, t, pin, q.Trust.Claims.Decision, *p, q.Trust.Claims.Pins, previousDir); e != nil {
			return "Source successor replica trust preparation unavailable", e
		}
		return "Successor R2 preview verified · select protected epoch 2 mapping trust", nil
	}
	// A source may have multiple historical Join recipients. Bind discovery
	// to this protected trust profile, never guess from the newest permit.
	ticket := strings.TrimPrefix(filepath.Base(t.PermitDirectory), "source-join-")
	if ticket == filepath.Base(t.PermitDirectory) {
		var b localJoinBootstrap
		if nodeReadJSON(filepath.Join(s.State, joinBootstrapFile), &b) != nil {
			return "Restore invitation unavailable", errJoinR2Native
		}
		ticket = b.Token.Decision.TicketHash
	}
	permit, e := session.PollJoinR2RestoreForTicket(ctx, ticket)
	if e != nil {
		return "Waiting for authorized R2 restore", e
	}
	if permit == nil {
		return "Waiting for owner R2 restore approval", nil
	}
	if permit.Preview != nil {
		if e = c.retainR2ImportReady(s, t, pin, *permit); e != nil {
			return "Verified restore acknowledgement rejected", e
		}
		return "R2 snapshot verified · preparing approved portable sync", nil
	}
	if permit.Intent.SourceNode == s.NodeID {
		return prepareR2JoinSourceEnvelope(ctx, s, dir, session, *permit, t, pin)
	}
	if permit.Intent.RecipientNode == s.NodeID {
		b, e := readOriginalJoinBootstrap(s)
		if e != nil || b.Workspace != t.Workspace || b.RecoveryPrivatePath != t.RecoveryPrivatePath {
			return "Existing Join scope unavailable", errJoinR2Native
		}
		return c.r2JoinRecipientTick(ctx, s, session, *permit, t, pin, b.Token.Decision)
	}
	return "Restore device identity mismatch", errJoinR2Native
}

// The durable marker is an independently signed historical observation that
// the recipient validated the exact baseline. It is NEVER a live read permit.
// Existing logical runtime still independently requires owner-approved
// mapping and a current verified cohort before it can publish or apply.
func (c *pairingController) r2ImportReady() bool {
	if !c.joinR2RuntimeEnabled() || c.successorJoinFence() {
		return false
	}
	t, pin, e := readR2JoinTrust()
	if e != nil || t.SameNodeValidationOnly {
		return false
	}
	raw, e := nodeRead(filepath.Join(t.PermitDirectory, "r2-import-ready.json"), 16384)
	if e != nil {
		return false
	}
	var p nodeclient.SignedJoinRestorePermit
	if json.Unmarshal(raw, &p) != nil || p.Preview == nil || p.Preview.VerifiedAt > time.Now().UnixMilli() {
		return false
	}
	var d nodeclient.JoinDecision
	if t.Node == p.Intent.SourceNode {
		if filepath.Base(t.PermitDirectory) != "source-join-"+p.Intent.TicketHash {
			return false
		}
		d = r2JoinSourceDecision(p)
	} else {
		state, _, _ := c.pairPaths()
		braw, e := nodeRead(filepath.Join(state, joinBootstrapFile), 8192)
		if e != nil {
			return false
		}
		var b localJoinBootstrap
		if json.Unmarshal(braw, &b) != nil {
			return false
		}
		d = b.Token.Decision
	}
	return nodeclient.VerifyHistoricalJoinRestorePreview(p, pin, d, t.Node, t.RecoveryFingerprint, time.Now()) == nil
}
func (c *pairingController) retainR2ImportReady(s pairingStatus, t r2JoinTrust, pin *ecdsa.PublicKey, p nodeclient.SignedJoinRestorePermit) error {
	if p.Preview == nil {
		return nil
	}
	var d nodeclient.JoinDecision
	if s.NodeID == p.Intent.SourceNode {
		if filepath.Base(t.PermitDirectory) != "source-join-"+p.Intent.TicketHash {
			return errJoinR2Native
		}
		d = r2JoinSourceDecision(p)
	} else {
		braw, e := nodeRead(filepath.Join(s.State, joinBootstrapFile), 8192)
		if e != nil {
			return e
		}
		var b localJoinBootstrap
		if json.Unmarshal(braw, &b) != nil {
			return errJoinR2Native
		}
		d = b.Token.Decision
	}
	if e := nodeclient.VerifyHistoricalJoinRestorePreview(p, pin, d, t.Node, t.RecoveryFingerprint, time.Now()); e != nil {
		return errJoinR2Native
	}
	name := "r2-import-ready.json"
	old, e := nodeRead(filepath.Join(t.PermitDirectory, name), 16384)
	if e == nil {
		var prior nodeclient.SignedJoinRestorePermit
		if json.Unmarshal(old, &prior) != nil || !reflect.DeepEqual(prior, p) {
			return errJoinR2Native
		}
		return nil
	}
	if !errors.Is(e, os.ErrNotExist) {
		return e
	}
	dir, e := openNodeStateDirectory(t.PermitDirectory)
	if e != nil {
		return e
	}
	defer dir.Close()
	raw, e := json.Marshal(p)
	if e != nil {
		return e
	}
	return nodePublish(dir, name, raw)
}

func retainReleasedWorkspaceKey(ctx context.Context, session *nodeclient.Session, permit nodeclient.VerifiedJoinRestorePermit, recipient hpke.PrivateKey, t r2JoinTrust, workspace, node, recipientFP, workspaceFP string) {
	epoch, sealed, e := session.ReadJoinR2WorkspaceKey(ctx, permit)
	if e != nil {
		return
	}
	_, seed, e := openReleasedWorkspaceKey(sealed, recipient, workspaceKeyBinding{workspace, node, recipientFP, workspaceFP, epoch})
	if e != nil {
		return
	}
	defer clear(seed)
	if cacheWorkspaceKey(epoch, workspaceFP, seed) == nil {
		removeLegacyWorkspaceKeyFile(t.PermitDirectory)
	}
}

func openWithSharedWorkspaceKey(workspace, dataset, source, keyID string, keyEpoch uint32, workspaceFP string, envelope []byte) (*tinkkeyset.Handle, error) {
	private, _, e := workspaceRecoveryPrivate()
	if e != nil {
		return nil, e
	}
	return snapshotstream.OpenChunkKeyForRecipient(snapshotstream.ChunkKeyScope{Workspace: workspace, Dataset: dataset, Sender: source,
		Receiver: workspaceRecoveryReceiver, KeyID: keyID, KeyEpoch: keyEpoch, RecoveryFingerprint: workspaceFP}, envelope, private)
}
