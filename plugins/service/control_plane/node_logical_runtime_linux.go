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
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"time"

	wickhost "github.com/yogasw/wick/pkg/plugin/host"
	"github.com/yogasw/wick/pkg/replica"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/logicalmerge"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"golang.org/x/sys/unix"
)

const cfgLogicalRuntime = "logical_sync_runtime"
const cfgLogicalMatch = "logical_match_runtime"

var errLogicalRuntime = errors.New("reviewed logical runtime unavailable")

type runtimeTrust struct {
	Workspace             string `json:"workspace"`
	Graph                 string `json:"graph"`
	Node                  string `json:"node"`
	RecoveryFingerprint   string `json:"recoveryFingerprint"`
	Epoch                 uint64 `json:"epoch"`
	GrantPublicPath       string `json:"grantPublicPath"`
	ReceiptPublicPath     string `json:"receiptPublicPath"`
	RemoteApplyPublicPath string `json:"remoteApplyPublicPath"`
	RecoveryPrivatePath   string `json:"recoveryPrivatePath"`
	OwnerPolicyPublicPath string `json:"ownerPolicyPublicPath"`
}
type logicalLocalTrust struct {
	proposal        replica.MappingOwnerProposal
	receipt, remote *ecdsa.PublicKey
	recovery        hpke.PrivateKey
	check           func() error
}

func loadLogicalLocalTrust(p mappingSetupProfile) (logicalLocalTrust, error) {
	var out logicalLocalTrust
	proposal, e := readPublicMappingProposal(p.Proposal)
	if e != nil {
		return out, e
	}
	type filePin struct {
		path   string
		limit  int64
		digest [32]byte
	}
	files := []filePin{}
	read := func(path string, limit int64) ([]byte, error) {
		if !canonicalNodePath(path) {
			return nil, errLogicalRuntime
		}
		b, e := nodeRead(path, limit)
		if e != nil {
			return nil, e
		}
		files = append(files, filePin{path, limit, sha256.Sum256(b)})
		return b, nil
	}
	trustRaw, e := read(p.Trust, 16384)
	if e != nil {
		return out, e
	}
	var t runtimeTrust
	// Trust contains additional private file selectors for core; never read
	// the mapping draft, grant signing key or local owner/CAS plaintext here.
	if json.Unmarshal(trustRaw, &t) != nil {
		return out, errLogicalRuntime
	}
	a := proposal.Approval
	if t.Workspace != a.Workspace || t.Graph != a.Graph || t.Node != a.Node || t.Epoch != a.Epoch || t.RecoveryFingerprint != a.RecoveryFingerprint {
		return out, errLogicalRuntime
	}
	pin := func(path, expected string) (*ecdsa.PublicKey, error) {
		b, e := read(path, 4096)
		if e != nil {
			return nil, e
		}
		if expected != "" && replica.Fingerprint(b) != expected {
			return nil, errLogicalRuntime
		}
		k, e := x509.ParsePKIXPublicKey(b)
		q, ok := k.(*ecdsa.PublicKey)
		if e != nil || !ok {
			return nil, errLogicalRuntime
		}
		return q, nil
	}
	owner, e := pin(t.OwnerPolicyPublicPath, "")
	if e != nil {
		return out, e
	}
	receipt, e := pin(t.ReceiptPublicPath, a.ReceiptFingerprint)
	if e != nil {
		return out, e
	}
	remote, e := pin(t.RemoteApplyPublicPath, a.RemoteFingerprint)
	if e != nil {
		return out, e
	}
	approvedRaw, e := read(p.Approval, 65536)
	if e != nil {
		return out, e
	}
	var approved replica.SignedMappingApproval
	if json.Unmarshal(approvedRaw, &approved) != nil || replica.VerifyMappingApproval(approved, proposal, owner) != nil {
		return out, errLogicalRuntime
	}
	pub, e := read(t.GrantPublicPath, 4096)
	if e != nil || replica.Fingerprint(pub) != a.GrantFingerprint {
		return out, errLogicalRuntime
	}
	// Pin the public proposal as well. A changed configuration aborts the tick.
	b, e := read(p.Proposal, 65536)
	if e != nil {
		return out, e
	}
	expected, _ := json.Marshal(proposal)
	if !bytes.Equal(b, expected) {
		return out, errLogicalRuntime
	}
	raw, e := read(t.RecoveryPrivatePath, 4096)
	if e != nil {
		return out, e
	}
	defer clear(raw)
	recovery, e := hpke.MLKEM768X25519().NewPrivateKey(raw)
	if e != nil || replica.Fingerprint(recovery.PublicKey().Bytes()) != a.RecoveryFingerprint {
		return out, errLogicalRuntime
	}
	check := func() error {
		for _, f := range files {
			if !canonicalNodePath(f.path) {
				return errLogicalRuntime
			}
			b, e := nodeRead(f.path, f.limit)
			same := e == nil && sha256.Sum256(b) == f.digest
			clear(b)
			if !same {
				return errLogicalRuntime
			}
		}
		return nil
	}
	return logicalLocalTrust{proposal: proposal, receipt: receipt, remote: remote, recovery: recovery, check: check}, nil
}

// Journal and detached projection are private, distinct from Wick's actual
// database. An exclusive marker prevents silently recreating lost history.
func openLogicalRuntimeDBs(ctx context.Context, parent, scope string) (*sql.DB, *sql.DB, error) {
	if !replica.Digest(scope) {
		return nil, nil, errLogicalRuntime
	}
	dir, e := openNodeStateDirectory(parent)
	if e != nil {
		return nil, nil, e
	}
	defer dir.Close()
	marker := filepath.Join(parent, ".logical-runtime-"+scope+".initialized")
	journal := filepath.Join(parent, "logical-journal-"+scope+".db")
	ledger := filepath.Join(parent, "logical-ledger-"+scope+".db")
	create := func(path string) error {
		f, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return e
		}
		e = f.Sync()
		return errors.Join(e, f.Close())
	}
	if absent(marker) {
		if !absent(journal) || !absent(ledger) {
			return nil, nil, errLogicalRuntime
		}
		if e = create(marker); e != nil {
			return nil, nil, e
		}
		if e = create(journal); e != nil {
			return nil, nil, e
		}
		if e = create(ledger); e != nil {
			return nil, nil, e
		}
		if e = dir.Sync(); e != nil {
			return nil, nil, e
		}
	} else {
		if _, e = nodeRead(marker, 16); e != nil || absent(journal) || absent(ledger) {
			return nil, nil, errLogicalRuntime
		}
	}
	open := func(path string) (*sql.DB, error) {
		if !canonicalNodePath(path) {
			return nil, errLogicalRuntime
		}
		// Check mode without reading the SQLite database (large protected files).
		f, e := os.Open(path)
		if e != nil {
			return nil, e
		}
		var st unix.Stat_t
		e = unix.Fstat(int(f.Fd()), &st)
		f.Close()
		if e != nil || !nodePrivateFile(st) {
			return nil, errLogicalRuntime
		}
		u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=rw"}
		db, e := sql.Open("sqlite", u.String())
		if e != nil {
			return nil, e
		}
		db.SetMaxOpenConns(1)
		if e = db.PingContext(ctx); e != nil {
			db.Close()
			return nil, e
		}
		return db, nil
	}
	j, e := open(journal)
	if e != nil {
		return nil, nil, e
	}
	l, e := open(ledger)
	if e != nil {
		j.Close()
		return nil, nil, e
	}
	return j, l, nil
}

// Actual service-owned native logical tick. A fresh signed cohort is read
// over the same enrolled proof session. No hardcoded device, no source DB
// path, no plugin-local credential access, and no silent snapshot fallback.
func (c *pairingController) logicalServiceTick(ctx context.Context, profile string) (string, error) {
	p, e := readMappingSetup(profile)
	if e != nil {
		return "Logical setup profile unavailable", e
	}
	trust, e := loadLogicalLocalTrust(p)
	if e != nil {
		return "Waiting for owner-approved local trust", e
	}
	state, credential, _ := c.pairPaths()
	dir, lock, e := nodeState(state)
	if e != nil {
		return "Waiting for protected device", e
	}
	defer dir.Close()
	defer lock.Close()
	keys, e := nodeKeys(credential, state)
	if e != nil {
		return "Device custody unavailable", e
	}
	defer keys.clear()
	meta, device, e := loadNode(state, keys)
	if e != nil {
		return "Pair device first", e
	}
	client, e := nodeclient.New(meta.Origin, meta.Workspace, c.roots, device)
	if e != nil {
		return "Gate connection unavailable", e
	}
	var enrolled protectedEnrollment
	if nodeReadJSON(filepath.Join(state, sessionFile), &enrolled) != nil {
		return "Pair device first", errLogicalRuntime
	}
	selectedSuccessor := false
	if c.successorJoinFence() {
		fp, e := nodeclient.Fingerprint(&device.PublicKey)
		ss := pairingStatus{State: state, Credential: credential, Origin: meta.Origin, Workspace: meta.Workspace, NodeID: enrolled.NodeID, Fingerprint: fp, Enrolled: true}
		if e != nil || profile != automaticMappingProfile || trust.proposal.Approval.Epoch != successorReplicaEpoch || !c.successorReplicaSelected(ss) {
			return "Old mapping authority fenced; verify new epoch 2 approval", errSuccessorReplicaSelection
		}
		selectedSuccessor = true
	}

	db, seq, e := nodeSequences(ctx, state, false)
	if e != nil {
		return "Device sequence unavailable", e
	}
	defer db.Close()
	session, e := client.ResumeSession(keys.session, enrolled.Envelope, nodeclient.SessionIdentity{NodeID: enrolled.NodeID, Platform: meta.Platform, Device: &device.PublicKey}, seq)
	if e != nil {
		return "Enrollment unavailable", e
	}
	cohort, recipients, e := session.ReadCohort(ctx, trust.proposal, trust.remote)
	if e != nil {
		return "Waiting for approved peer cohort", e
	}
	claims := cohort.Claims
	jdb, ldb, e := openLogicalRuntimeDBs(ctx, filepath.Dir(p.Proposal), trust.proposal.Approval.PolicySHA256)
	if e != nil {
		return "Protected logical journal unavailable", e
	}
	defer jdb.Close()
	defer ldb.Close()
	journal, e := logicalmerge.OpenLogicalJournal(ctx, jdb, claims.Graph, claims.Workspace, claims.Node)
	if e != nil {
		return "Logical journal needs reconciliation", e
	}
	ledger, e := logicalmerge.OpenDetachedLedger(ctx, ldb, claims.Workspace)
	if e != nil {
		return "Detached logical ledger unavailable", e
	}
	host, e := wickhost.FromEnv()
	if e != nil {
		return "Scoped core Host API unavailable", e
	}
	bridge := nodeclient.ReplicaHost{Host: host}
	profileCurrent := func(ctx context.Context) error {
		if ctx.Err() != nil || trust.check() != nil {
			return errLogicalRuntime
		}
		_, e := replica.VerifyCohort(cohort, trust.proposal, trust.remote, time.Now())
		return e
	}
	allowed := map[replica.Key]bool{}
	for _, k := range claims.Records {
		allowed[k] = true
	}
	byNode := map[string]replica.Recipient{}
	for _, r := range recipients {
		byNode[r.Grant.Node] = r.Grant
	}
	permit := func(ctx context.Context, event replica.Event, r replica.Recipient) error {
		rev := event.Revision
		if ctx.Err() != nil || time.Now().UnixMilli() >= claims.ExpiresAt || rev.Workspace != claims.Workspace || rev.Epoch != claims.Epoch || !allowed[rev.Key] || byNode[rev.Actor].Node == "" || byNode[r.Node] != r {
			return errLogicalRuntime
		}
		return nil
	}
	policy := func(ctx context.Context, d replica.LogicalDelivery) (replica.Recipient, error) {
		r := byNode[claims.Node]
		if d.GraphID != claims.Graph || d.Recipient.Node != claims.Node || permit(ctx, replica.Event{ID: d.RevisionID, Revision: d.Revision}, r) != nil {
			return replica.Recipient{}, errLogicalRuntime
		}
		return r, nil
	}
	runner := &nodeclient.LogicalRunner{Session: session, Journal: journal, Ledger: ledger, Graph: claims.Graph, AuthorityPin: trust.receipt, Policy: policy, Recovery: trust.recovery, AuthorizeEnvelope: permit, CoreApply: bridge.Apply, CorePrepare: bridge.PrepareCommitment, RemoteApply: true}
	runner.SetRotation(c.logicalApplyRotation)
	supervisor := &nodeclient.LogicalSupervisor{Runner: runner, Keys: claims.Records, Recipients: recipients, Authorize: permit, VerifyProfile: profileCurrent, Capture: bridge.Capture, SealSettings: func(c context.Context, d replica.Revision) (replica.SealSettingsResult, error) {
		return bridge.SealSettings(c, replica.SealSettingsRequest{Draft: d, Cohort: cohort})
	}}
	supervisor.SetRotation(c.logicalCaptureRotation)
	tick, e := supervisor.Tick(ctx)
	c.logicalCaptureRotation = supervisor.Rotation()
	c.logicalApplyRotation = runner.Rotation()
	if e != nil {
		if c.cfg(cfgLogicalMatch) == "true" || c.r2ImportReady() || selectedSuccessor {
			c.logicalMatchStatus = "Current match check deferred; sync retry pending"
		}
		return "Sync paused; authorized retry pending", e
	}
	// Attest only after the successful sync cycle so the evidence reflects
	// the newly applied or captured heads. Reporting is read-only. A
	// disabled/older Gate or an incomplete core approval must not stop delivery.
	if (c.cfg(cfgLogicalMatch) == "true" || c.r2ImportReady() || selectedSuccessor) && !time.Now().Before(c.logicalMatchNext) {
		c.logicalMatchNext = time.Now().Add(time.Minute)
		if evidence, err := bridge.AttestMatch(ctx, cohort); err == nil {
			if err = session.SubmitMatchEvidence(ctx, evidence); err == nil {
				c.logicalMatchStatus = "Current component heads attested"
			} else {
				c.logicalMatchStatus = "Waiting for Gate match verification"
			}
		} else {
			c.logicalMatchStatus = "Waiting for core current-head verification"
		}
	}
	c.logicalCursor = tick.Delivery.Cursor
	if tick.Captured {
		return "Encrypted local change queued", nil
	}
	if tick.Delivery.Published {
		return "Change receipt verified", nil
	}
	if tick.Delivery.CoreStatus == "conflicted" || tick.Delivery.CoreStatus == "quarantined" {
		return "Conflict requires review", nil
	}
	if tick.Delivery.CoreStatus == "awaiting_authority" {
		return "Waiting for current-head authorization", nil
	}
	if tick.Delivery.CoreStatus == "applied" {
		return "Change applied", nil
	}
	if tick.Delivery.Received {
		return "Encrypted change staged", nil
	}
	return "Cohort verified; checking changes", nil
}
