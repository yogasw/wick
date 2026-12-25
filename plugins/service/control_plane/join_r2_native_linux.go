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
	"io"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/yogasw/wick/pkg/replica"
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
}

func readR2JoinTrust() (r2JoinTrust, *ecdsa.PublicKey, error) {
	var t r2JoinTrust
	home, e := os.UserHomeDir()
	if e != nil || !canonicalNodePath(home) {
		return t, nil, errJoinR2Native
	}
	trustPath := replica.ConfiguredTrustFile(home)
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
func r2JoinScratch(configured string, plain int64) (string, func(), error) {
	if configured == "" {
		configured = "/dev/shm"
	}
	if !canonicalNodePath(configured) {
		return "", func() {}, errJoinR2Native
	}
	// Do not allow plaintext to spill into unverified swap. Prefer a
	// dedicated tmpfs mounted noswap (Linux >=6.4). Verify its exact mount
	// point/options from the kernel, not a config boolean. On a host with
	// no active swap a trusted tmpfs can also be used.
	swaps, e := os.ReadFile("/proc/swaps")
	if e != nil {
		return "", func() {}, errJoinR2Native
	}
	if len(strings.Split(strings.TrimSpace(string(swaps)), "\n")) != 1 {
		mounts, e := os.ReadFile("/proc/self/mountinfo")
		if e != nil || !r2NoswapMount(string(mounts), configured) {
			return "", func() {}, errJoinR2Native
		}
	}
	var fs unix.Statfs_t
	if unix.Statfs(configured, &fs) != nil || fs.Type != unix.TMPFS_MAGIC || fs.Flags&(unix.ST_NOSUID|unix.ST_NODEV|unix.ST_NOEXEC) != (unix.ST_NOSUID|unix.ST_NODEV|unix.ST_NOEXEC) || int64(fs.Bavail)*fs.Bsize < plain+(8<<20) {
		return "", func() {}, errJoinR2Native
	}
	dir, e := os.MkdirTemp(configured, "wick-r2-join-")
	if e != nil {
		return "", func() {}, e
	}
	if e = os.Chmod(dir, 0700); e != nil {
		os.RemoveAll(dir)
		return "", func() {}, e
	}
	return dir, func() { os.RemoveAll(dir) }, nil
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
func (c *pairingController) r2JoinRecipientTick(ctx context.Context, s pairingStatus, session *nodeclient.Session, raw nodeclient.SignedJoinRestorePermit, t r2JoinTrust, pin *ecdsa.PublicKey) (string, error) {
	if t.Node != s.NodeID || raw.Intent.RecipientNode != s.NodeID || raw.Intent.Workspace != t.Workspace || raw.Intent.GraphID != t.Graph {
		return "Restore target identity mismatch", errJoinR2Native
	}
	localRaw, e := nodeRead(filepath.Join(s.State, joinBootstrapFile), 8192)
	if e != nil {
		return "Existing Join enrollment unavailable", e
	}
	var b localJoinBootstrap
	if json.Unmarshal(localRaw, &b) != nil || b.Workspace != t.Workspace || b.RecoveryPrivatePath != t.RecoveryPrivatePath {
		return "Existing Join scope unavailable", errJoinR2Native
	}
	permit, e := nodeclient.VerifyJoinRestorePermit(raw, pin, b.Token.Decision, s.NodeID, t.RecoveryFingerprint, time.Now())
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
	plain, cleanup, e := r2JoinScratch(c.cfg(cfgJoinR2Scratch), m.PlainBytes)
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
	keyset, e := snapshotstream.OpenSnapshotRecoveryEnvelope(scope, envelope, private)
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
func (c *pairingController) joinR2ServiceTick(ctx context.Context, s pairingStatus) (string, error) {
	if !s.Enrolled || c.cfg(cfgJoinR2Runtime) != "true" {
		return "R2 Join restore disabled", nil
	}
	if c.r2ImportReady() {
		return "R2 snapshot verified · preparing approved portable sync", nil
	}
	t, pin, e := readR2JoinTrust()
	if e != nil {
		return "Waiting for verified Join recovery trust", e
	}
	dir, lock, e := nodeState(s.State)
	if e != nil {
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
		return c.r2JoinRecipientTick(ctx, s, session, *permit, t, pin)
	}
	return "Restore device identity mismatch", errJoinR2Native
}

// The durable marker is an independently signed historical observation that
// the recipient validated the exact baseline. It is NEVER a live read permit.
// Existing logical runtime still independently requires owner-approved
// mapping and a current verified cohort before it can publish or apply.
func (c *pairingController) r2ImportReady() bool {
	if c.cfg(cfgJoinR2Runtime) != "true" {
		return false
	}
	t, pin, e := readR2JoinTrust()
	if e != nil {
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
