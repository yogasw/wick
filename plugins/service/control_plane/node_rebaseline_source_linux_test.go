//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hpke"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yogasw/wick/internal/pqwrap"
	"github.com/yogasw/wick/pkg/sqlitelifecycle"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshot"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/sqlitepages"
	"golang.org/x/sys/unix"
)

type historicalStagedSourceFixture struct {
	manifestSHA    string
	receipt        *snapshotstream.ChunkReceipt
	lookup, writes int
}

func (f *historicalStagedSourceFixture) Lookup(_ context.Context, _ snapshotstream.ChunkManifest, d string) (*snapshotstream.ChunkReceipt, error) {
	f.lookup++
	if d != f.manifestSHA {
		return nil, errors.New("wrong fixture manifest")
	}
	return f.receipt, nil
}
func (f *historicalStagedSourceFixture) Begin(context.Context, snapshotstream.ChunkManifest, string) error {
	f.writes++
	return errors.New("unexpected reupload")
}
func (f *historicalStagedSourceFixture) Ensure(context.Context, snapshotstream.ChunkManifest, string, int, []byte) error {
	f.writes++
	return errors.New("unexpected chunk")
}
func (f *historicalStagedSourceFixture) Commit(context.Context, snapshotstream.ChunkManifest, string) (*snapshotstream.ChunkReceipt, error) {
	f.writes++
	return nil, errors.New("unexpected recommit")
}
func TestStagedRebaselineSourceCustodyAndCapture(t *testing.T) {
	testStagedRebaselineSourceCustodyAndCapture(t, false)
}
func TestStagedRebaselineSchemaTransition(t *testing.T) {
	testStagedRebaselineSourceCustodyAndCapture(t, true)
}
func testStagedRebaselineSourceCustodyAndCapture(t *testing.T, drift bool) {
	scratch := os.Getenv("WICK_REBASELINE_SOURCE_TEST_SCRATCH")
	if scratch == "" {
		t.Skip("explicit isolated protected tmpfs fixture required")
	}
	ctx := t.Context()
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	mkdir := func(n string) string {
		d := filepath.Join(root, n)
		if e := os.Mkdir(d, 0700); e != nil {
			t.Fatal(e)
		}
		return d
	}
	state, sourceDir, spool, restore, recovery := mkdir("state"), mkdir("source"), mkdir("spool"), mkdir("restore"), mkdir("recovery")
	o := nodeOptions{state: state, credential: filepath.Join(root, "credential")}
	dir, lock, err := nodeState(state)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	defer lock.Close()
	key := func() (*ecdsa.PrivateKey, []byte, string) {
		k, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if e != nil {
			t.Fatal(e)
		}
		der, e := x509.MarshalPKIXPublicKey(&k.PublicKey)
		if e != nil {
			t.Fatal(e)
		}
		fp, e := nodeclient.Fingerprint(&k.PublicKey)
		if e != nil {
			t.Fatal(e)
		}
		return k, der, fp
	}
	owner, ownerDER, ownerFP := key()
	receiptKey, receiptDER, receiptFP := key()
	receiptPath := filepath.Join(root, "receipt.der")
	if err = os.WriteFile(receiptPath, receiptDER, 0600); err != nil {
		t.Fatal(err)
	}
	custodyDir := filepath.Join(root, "custody")
	if err = prepareLocalBaselineCustody(o, "ws", "node", custodyDir, io.Discard); err != nil {
		t.Fatal(err)
	}
	custodyPublicRaw, err := os.ReadFile(filepath.Join(custodyDir, localCustodyPublic))
	if err != nil {
		t.Fatal(err)
	}
	custodyPublic, err := x509.ParsePKIXPublicKey(custodyPublicRaw)
	if err != nil {
		t.Fatal(err)
	}
	custodyFP, err := nodeclient.Fingerprint(custodyPublic.(*ecdsa.PublicKey))
	if err != nil {
		t.Fatal(err)
	}
	localPublic, localPrivate := filepath.Join(custodyDir, localRecoveryPublic), filepath.Join(custodyDir, localRecoveryPrivate)
	localPub, err := os.ReadFile(localPublic)
	if err != nil {
		t.Fatal(err)
	}
	localFP := provisioningHash(localPub)
	workspaceKey, err := hpke.MLKEM768X25519().GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	workspacePub := filepath.Join(root, "workspace.pub")
	if err = os.WriteFile(workspacePub, workspaceKey.PublicKey().Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	workspaceFP := provisioningHash(workspaceKey.PublicKey().Bytes())
	pq := filepath.Join(root, "pq")
	protector, err := pqwrap.Ensure(pq)
	if err != nil {
		t.Fatal(err)
	}
	pqPub, err := os.ReadFile(filepath.Join(pq, "public.key"))
	if err != nil {
		t.Fatal(err)
	}
	pqBundle, err := os.ReadFile(filepath.Join(pq, "bundle"))
	if err != nil {
		t.Fatal(err)
	}
	graph := strings.Repeat("a", 64)
	anchor := baselineRootAnchor{Format: productionAnchorFormat, Workspace: "ws", NodeID: "node",
		MachineOrigin: "https://fixture.example", State: o.state, Credential: o.credential, OwnerFingerprint: ownerFP,
		GraphID: graph, CustodySignerFingerprint: custodyFP, CustodyMode: baselineLocalMode, LocalLossAccepted: true,
		LocalCustodyDir: custodyDir, CorePQPrivatePath: filepath.Join(pq, "private.key"), CorePQBundlePath: filepath.Join(pq,
			"bundle"), CorePQPublicFingerprint: provisioningHash(pqPub), CorePQBundleSHA256: provisioningHash(pqBundle)}
	old := o
	old.envelopeKeyID = "original"
	old.envelopeEpoch = 1
	old.recoveryPublic = localPublic
	old.recoveryFingerprint = localFP
	if err = prepareNativeBaselineEnvelope(old, dir, "ws", "node", io.Discard); err != nil {
		t.Fatal(err)
	}
	old.workspaceRecovery = true
	old.recoveryPublic = workspacePub
	old.recoveryFingerprint = workspaceFP
	old.sourceRecoveryPrivate = localPrivate
	if err = prepareNativeBaselineEnvelope(old, dir, "ws", "node", io.Discard); err != nil {
		t.Fatal(err)
	}
	oldEnv, err := readPreparedBaselineEnvelope(state, "ws", "node")
	if err != nil {
		t.Fatal(err)
	}
	defer clear(oldEnv.Ciphertext)
	private, err := readPinnedRecoveryKey(localPrivate, localFP)
	if err != nil {
		t.Fatal(err)
	}
	old.envelopeKeyID = "old-delta"
	oldDelta, err := preparePhysicalKeyInState(old, dir, "ws", "node", oldEnv, protector, private)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(oldDelta.LocalWrapped)
	defer clear(oldDelta.Envelope.Ciphertext)
	source := filepath.Join(sourceDir, "synthetic.sqlite")
	db, err := sql.Open("sqlite", source)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec("PRAGMA journal_mode=WAL; CREATE TABLE fixture(id INTEGER PRIMARY KEY, value TEXT); INSERT INTO fixture VALUES(1,'synthetic')"); err != nil {
		t.Fatal(err)
	}
	schema, err := snapshot.OfflineSchemaDigest(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	var st unix.Stat_t
	var fs unix.Statfs_t
	if unix.Lstat(source, &st) != nil || unix.Statfs(scratch, &fs) != nil {
		t.Fatal("fixture metadata")
	}
	now := time.Now().Unix()
	tr := baselineProductionTrust{Format: baselineTrustFormat, Workspace: "ws", NodeID: "node", OwnerFingerprint: ownerFP,
		GraphID: graph, ReceiptFingerprint: receiptFP, ReceiptPublicPath: receiptPath, RecoveryFingerprint: localFP,
		RecoveryPrivatePath: localPrivate, IssuedAt: now - 1, ExpiresAt: now + 1200, RequestIntervalMillis: 4000,
		CustodyMode: baselineLocalMode, LocalLossAccepted: true}
	oldP := nodeBaselinePolicy{Format: nodeBaselinePolicyVersion, Workspace: "ws", NodeID: "node", Revision: "old",
		IssuedAt: now - 1, ExpiresAt: now + 900, AllowBackup: true, AllowRestore: true,
		Capture: snapshot.FullBaselineRequest{Source: source, Scratch: scratch, SpoolPath: filepath.Join(spool,
			"baseline.spool"), Scope: snapshotstream.Scope{Workspace: "ws", Sender: "node", Receiver: "node",
			SnapshotID: "old-snapshot", Dataset: "all", KeyID: "original"}, Generation: 1, KeyEpoch: 1, GraphID: graph,
			PolicyEpoch: 1, ExpectedSchema: schema, MaxPlainBytes: 8 << 20, SpoolQuotaBytes: 10 << 20,
			ScratchQuotaBytes: int64(fs.Blocks) * int64(fs.Bsize)}, WrappedKeyRef: "old", RecoveryFingerprint: localFP,
		ReceiptFingerprint: receiptFP, TransportEndpoint: anchor.MachineOrigin + "/v1/chunks", RestoreCipherDir: restore,
		RecoveryTarget: filepath.Join(recovery, "detached"), GraphID: graph, RemotePolicyEpoch: 1,
		EnvelopeSHA256: oldEnv.Intent.EnvelopeSHA256, SourceDevice: st.Dev, SourceInode: st.Ino, SourceUID: st.Uid,
		CustodyMode: baselineLocalMode, LocalLossAccepted: true}
	seal := func(domain string, v any) (json.RawMessage, []byte) {
		b, e := json.Marshal(v)
		if e != nil {
			t.Fatal(e)
		}
		sum := sha256.Sum256(append([]byte(domain), b...))
		sig, e := ecdsa.SignASN1(rand.Reader, owner, sum[:])
		if e != nil {
			t.Fatal(e)
		}
		return b, sig
	}
	mustJSON := func(v any) []byte {
		b, e := json.Marshal(v)
		if e != nil {
			t.Fatal(e)
		}
		return b
	}
	pair := func(tr baselineProductionTrust, p nodeBaselinePolicy) localOwnerProposal {
		a, b := seal(baselineTrustDomain, tr)
		c, d := seal(nodeBaselinePolicyDomain, p)
		return localOwnerProposal{Trust: string(mustJSON(signedBaselineProductionTrust{a, b})), Policy: string(mustJSON(signedNodeBaselinePolicy{c, d})), OwnerPublicDER: ownerDER}
	}
	oldPair := pair(tr, oldP)
	oldBundle, err := makeLocalBaselineCustodyBundle(ctx, o, o, anchor, oldPair)
	if err != nil {
		t.Fatal(err)
	}
	if err = nodePublish(dir, productionBundleFile, oldBundle); err != nil {
		t.Fatal(err)
	}
	oldReceipt := strings.Repeat("b", 64)
	oldManifest := strings.Repeat("c", 64)
	chain := nodeclient.PhysicalChain{Workspace: "ws", Sender: "node", Receiver: "node", Dataset: "sqlite-db", KeyID: "old-delta", KeyEpoch: 1, GraphID: graph, RootReceiptSHA256: oldReceipt, PolicyEpoch: 1}
	cfg := loadedPhysical{root: anchor, owner: &owner.PublicKey, receipt: &receiptKey.PublicKey,
		digest: strings.Repeat("d", 64), policy: physicalLocalPolicy{Source: oldP, Remote: physicalRemotePolicy{Chain: chain,
			BaselineManifestSHA256: oldManifest, BaselineKeyID: "original", BaselineKeyEpoch: 1, BaselinePolicyEpoch: 1,
			RecoveryFingerprint: localFP, BaselineEnvelopeSHA256: oldEnv.Intent.EnvelopeSHA256,
			DeltaEnvelopeSHA256: oldDelta.Envelope.Intent.EnvelopeSHA256, ExpiresAt: now + 1800, MaxCipherBytes: 1024},
			LocalWrappedSHA256: provisioningHash(oldDelta.LocalWrapped), MaxChangedBytes: 512, RequestIntervalMillis: 4000}}
	op := strings.Repeat("e", 64)
	targetSchema := schema
	if drift {
		if _, err = db.Exec("CREATE TABLE schema_transition_fixture(id INTEGER PRIMARY KEY, parent INTEGER REFERENCES fixture(id))"); err != nil {
			t.Fatal(err)
		}
		targetSchema, err = snapshot.OfflineSchemaDigest(ctx, db)
		if err != nil || targetSchema == schema {
			t.Fatal("new fixture schema missing", err)
		}
		if err = os.Chmod(source, 0600); err != nil {
			t.Fatal(err)
		}
		if err = sqlitelifecycle.Provision(source); err != nil {
			t.Fatal(err)
		}
		core, err := sqlitelifecycle.AcquireCoreIfProvisioned(ctx, source)
		if err != nil || core == nil {
			t.Fatal(err)
		}
		defer core.Close()
		oldBytes, _ := nodeRead(filepath.Join(state, productionBundleFile), productionBundleLimit)
		// No arbitrary digest, and the same detached image must pass full target
		// integrity/FK verification before typed drift can reach the supervisor.
		if checkRebaselineSourceSchema(ctx, oldP, schema) == nil || checkRebaselineSourceSchema(ctx, oldP, targetSchema) != nil {
			t.Fatal("read-only exact catalog check failed")
		}
		f, cleanup, e := capturePhysicalSource(ctx, oldP, func(context.Context) error { return nil }, strings.Repeat("f", 64))
		if f != nil || errors.Is(e, sqlitepages.ErrVerifiedSchemaDrift) || cleanup == nil {
			t.Fatal("unapproved target became drift evidence", e)
		}
		if e = cleanup(); e != nil {
			t.Fatal(e)
		}
		// Add invalid FK using SQLite's default disabled enforcement; exact new
		// catalog is unchanged but integrity/FK check must prevent trigger.
		if _, err = db.Exec("PRAGMA foreign_keys=OFF; INSERT INTO schema_transition_fixture VALUES(1,999)"); err != nil {
			t.Fatal(err)
		}
		f, cleanup, e = capturePhysicalSource(ctx, oldP, func(context.Context) error { return nil }, targetSchema)
		if f != nil || errors.Is(e, sqlitepages.ErrVerifiedSchemaDrift) || cleanup == nil {
			t.Fatal("broken FK became drift evidence", e)
		}
		if e = cleanup(); e != nil {
			t.Fatal(e)
		}
		if _, err = db.Exec("DELETE FROM schema_transition_fixture"); err != nil {
			t.Fatal(err)
		}
		f, cleanup, e = capturePhysicalSource(ctx, oldP, func(context.Context) error { return nil }, targetSchema)
		var verified *sqlitepages.VerifiedSchemaDriftError
		if f != nil || !errors.As(e, &verified) || verified.TargetSHA256 != targetSchema || cleanup == nil {
			t.Fatal("exact detached target did not trigger", e)
		}
		if e = cleanup(); e != nil || physicalScratchEmpty(oldP) != nil {
			t.Fatal("detached scratch not cleared", e)
		}
		if err = retainRebaselineSchemaSelection(dir, cfg, op, targetSchema); err != nil {
			t.Fatal(err)
		}
		if err = retainRebaselineSchemaSelection(dir, cfg, op, schema); err == nil {
			t.Fatal("old schema retarget accepted")
		}
		if err = verifyRebaselineSchemaSelection(state, cfg, op, targetSchema); err != nil {
			t.Fatal(err)
		}
		currentBytes, _ := nodeRead(filepath.Join(state, productionBundleFile), productionBundleLimit)
		if !bytes.Equal(oldBytes, currentBytes) {
			t.Fatal("old signed policy changed")
		}
	}
	head := nodeclient.PhysicalHead{Generation: 1, ReceiptSHA256: oldReceipt}
	prep, err := prepareRebaselineEnvelopes(ctx, o, dir, cfg, protector, func(context.Context) (nodeclient.PhysicalHead, error) { return head, nil }, op, workspacePub, func() time.Time { return time.Unix(now, 0) })
	if err != nil {
		t.Fatal(err)
	}
	p := rebaselineSourceProposal{Version: 1, SignerAudience: "wick-control-plane-rebaseline-signer-v1", OperationID: op,
		Workspace: "ws", SourceNode: "node", Dataset: "all", Sender: "node", Receiver: "node", GraphID: graph,
		Prior: rebaselineSourcePrior{BaselineManifestSHA256: oldManifest, BaselineRootReceiptSHA256: oldReceipt,
			BaselineCurrentReceiptSHA256: strings.Repeat("1", 64), BaselinePolicySHA256: provisioningHash([]byte(oldPair.Policy)),
			BaselineKeyID: "original", BaselineKeyEpoch: 1, BaselinePolicyEpoch: 1, PhysicalPolicySHA256: cfg.digest,
			PhysicalChain: chain, HeadGeneration: 1, HeadReceiptSHA256: oldReceipt},
		Target: rebaselineSourceTarget{SnapshotID: prep.Preparation.SnapshotID, KeyID: prep.Preparation.KeyID,
			KeyEpoch: prep.Preparation.KeyEpoch, PolicyEpoch: prep.Preparation.PolicyEpoch, Generation: 1,
			EnvelopeSHA256: prep.LocalEnvelopeSHA256, SourceRecoveryFingerprint: localFP,
			WorkspaceEnvelopeSHA256: prep.WorkspaceEnvelopeSHA256, DeltaKeyID: prep.Preparation.DeltaKeyID,
			DeltaKeyEpoch: prep.Preparation.DeltaKeyEpoch, DeltaEnvelopeSHA256: prep.DeltaEnvelopeSHA256,
			DeltaLocalWrappedSHA256: prep.DeltaLocalWrappedSHA256, MaxChangedBytes: 512, MaxCipherBytes: 1024,
			RequestIntervalMillis: 4000, MaxPlainBytes: oldP.Capture.MaxPlainBytes,
			MaxSpoolQuotaBytes: oldP.Capture.SpoolQuotaBytes, MaxScratchQuotaBytes: oldP.Capture.ScratchQuotaBytes},
		Validator: nodeclient.RebaselineValidator{NodeID: "light", ProofFingerprint: receiptFP,
			RecoveryFingerprint: strings.Repeat("8", 64), Mode: "detached-r2-restore-v1"},
		WorkspaceRecoveryFingerprint: workspaceFP, SourcePinSHA256: strings.Repeat("9", 64), SchemaSHA256: targetSchema,
		IssuedAt: prep.Preparation.IssuedAt, ExpiresAt: prep.Preparation.ExpiresAt}
	w := rebaselineSourceWitness{ProposalSHA256: provisioningHash(append([]byte(rebaselineProposalDomain), mustJSON(p)...)), IntentDigest: ownerFP, ChallengeDigest: strings.Repeat("6", 64), NonceDigest: strings.Repeat("7", 64)}
	signBody := mustJSON(struct {
		Proposal rebaselineSourceProposal `json:"proposal"`
		Witness  rebaselineSourceWitness  `json:"witness"`
	}{p, w})
	hash := sha256.Sum256(append([]byte(rebaselineApprovalDomain), signBody...))
	r, s, err := ecdsa.Sign(rand.Reader, owner, hash[:])
	if err != nil {
		t.Fatal(err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	a := signedRebaselineSourceApproval{p, w, base64.RawURLEncoding.EncodeToString(sig)}
	rawApproval := mustJSON(a)
	newP := expectedRebaselineSourcePolicy(oldP, p)
	if newP.Capture.ExpectedSchema != targetSchema || oldP.Capture.ExpectedSchema != schema {
		t.Fatal("wrong exact staged schema")
	}
	tr.IssuedAt = p.IssuedAt
	tr.ExpiresAt = p.ExpiresAt
	newPair := pair(tr, newP)
	active := false
	current := func(_ context.Context, _ *nodeclient.Session, got signedRebaselineSourceApproval) error {
		if !active || got != a {
			return errors.New("fixture revoked")
		}
		return nil
	}
	childPath := filepath.Join(state, "rebaseline-"+op)
	if _, err = stagedLocalRebaselineSource(ctx, o, nil, cfg, rawApproval, newPair, current); err == nil {
		t.Fatal("unapproved stage")
	}
	if _, err = os.Stat(filepath.Join(childPath, productionBundleFile)); !os.IsNotExist(err) {
		t.Fatal("unapproved custody wrote")
	}
	active = true
	if _, err = stagedLocalRebaselineSource(ctx, o, nil, cfg, rawApproval, oldPair, current); err == nil {
		t.Fatal("old signed policy replay")
	}
	bundle, err := stagedLocalRebaselineSource(ctx, o, nil, cfg, rawApproval, newPair, current)
	if err != nil {
		t.Fatal("fresh custody", err)
	}
	retry, err := stagedLocalRebaselineSource(ctx, o, nil, cfg, rawApproval, newPair, current)
	if err != nil || !bytes.Equal(bundle, retry) {
		t.Fatal("retained exact custody retry", err)
	}
	verified, err := verifyBaselineProvisioning(o, anchor, bundle)
	if err != nil {
		t.Fatal(err)
	}
	oldVerified, err := verifyBaselineProvisioning(o, anchor, oldBundle)
	if err != nil || verified.custody.PolicySHA256 == oldVerified.custody.PolicySHA256 || verified.custody.CoreRecoveryProofSHA256 == oldVerified.custody.CoreRecoveryProofSHA256 {
		t.Fatal("old custody reused")
	}
	if err = ensureRebaselineSourceDirs(newP, oldP); err != nil {
		t.Fatal(err)
	}
	if err = stagedSourceDiskReady(newP); err != nil {
		t.Fatal("staged disk budget", err)
	}
	child, err := verifiedRebaselineSourceChild(o, p, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer child.Close()
	j, err := baselineJournal(child, newP)
	if err != nil {
		t.Fatal(err)
	}
	b, err := stagedRebaselineBindings(newP, cfg, child, verified, func(c context.Context, s *nodeclient.Session, q nodeBaselinePolicy) error { return current(c, s, a) }, func(c context.Context, s *nodeclient.Session, q nodeBaselinePolicy) error {
		if q != newP {
			return errRebaselineSource
		}
		return c.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(source, 0600); err != nil {
		t.Fatal(err)
	}
	if !drift {
		if err = sqlitelifecycle.Provision(source); err != nil {
			t.Fatal(err)
		}
		core, err := sqlitelifecycle.AcquireCoreIfProvisioned(ctx, source)
		if err != nil || core == nil {
			t.Fatal(err)
		}
		defer core.Close()
	}
	active = false
	if _, err = b.ResolveCodec(ctx, nil, newP); err == nil {
		t.Fatal("revoked codec")
	}
	active = true
	deps := snapshot.FullBaselineDependencies{
		Authorize: func(c context.Context, r snapshot.FullBaselineRequest) error {
			if r != newP.Capture {
				return errRebaselineSource
			}
			return b.VerifyCurrent(c, nil, newP)
		},
		WithSourceFence: func(c context.Context, r snapshot.FullBaselineRequest, run func(context.Context, func(context.Context) error) error) error {
			return b.WithSourceFence(c, nil, newP, run)
		},
		ResolveCodec: func(c context.Context, r snapshot.FullBaselineRequest) (*snapshotstream.Codec, error) {
			v, e := b.ResolveCodec(c, nil, newP)
			return v.Codec, e
		},
		RecordIntent: func(_ context.Context, _ snapshot.FullBaselineRequest, i snapshotstream.BaselineIntent) error {
			if !baselineIntentAllowed(newP, i) {
				return errRebaselineSource
			}
			return j.record("intent", i)
		},
		RecordPrepared: func(_ context.Context, _ snapshot.FullBaselineRequest, r snapshot.PreparedFullBaseline) error {
			if !preparedBaselineAllowed(newP, r.Intent, r) {
				return errRebaselineSource
			}
			return j.record("prepared", r)
		},
	}
	prepared, err := snapshot.PrepareAuthorizedFullSQLiteBaseline(ctx, newP.Capture, deps)
	if err != nil {
		t.Fatal("actual capture", err)
	}
	// Authenticate actual encrypted staged spool under an independent synthetic receipt signer.
	m := prepared.Manifest
	claims := mustJSON([]any{"wick-chunk-receipt-v1", prepared.ManifestSHA256, m.Workspace, m.Dataset, m.Sender, m.Receiver, m.SnapshotID, m.KeyID, m.KeyEpoch, m.Generation, m.Generation - 1, m.PlainBytes, m.CipherBytes, m.CipherSHA256, now, now + 60})
	sum := sha256.Sum256(append([]byte("wick/snapshot-chunk-receipt/v1\x00"), claims...))
	rsig, err := ecdsa.SignASN1(rand.Reader, receiptKey, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	receipt := snapshotstream.ChunkReceipt{Signature: rsig}
	if err = json.Unmarshal(claims, &receipt.Claims); err != nil {
		t.Fatal(err)
	}
	c, err := b.ResolveCodec(ctx, nil, newP)
	if err != nil {
		t.Fatal(err)
	}
	err = c.Codec.WithVerifiedHistoricalChunkSpool(ctx, newP.Capture.SpoolPath, scratch, prepared.Intent, m, prepared.ManifestSHA256, provisioningHash(mustJSON(receipt)), &receipt, &receiptKey.PublicKey, func(context.Context) error { return nil }, func(c context.Context, path string) error {
		return snapshot.VerifyDetachedSQLiteImage(c, path, m.PlainBytes, targetSchema)
	})
	if err != nil {
		t.Fatal("authenticated decrypt and SQLite integrity", err)
	}
	entries, err := os.ReadDir(scratch)
	if err != nil || len(entries) != 0 {
		t.Fatal("plaintext scratch leak", err)
	}
	oldAgain, err := nodeRead(filepath.Join(state, productionBundleFile), productionBundleLimit)
	if err != nil || !bytes.Equal(oldBundle, oldAgain) {
		t.Fatal("active bundle changed")
	}
	var value string
	if err = db.QueryRow("SELECT value FROM fixture WHERE id=1").Scan(&value); err != nil || value != "synthetic" {
		t.Fatal("live synthetic DB changed", err)
	}
	// Exact staged receipt becomes the new physical root, never a renamed
	// old manifest or a forged source-only result.
	fixture := &historicalStagedSourceFixture{manifestSHA: prepared.ManifestSHA256, receipt: &receipt}
	shifted := func() time.Time { return time.Unix(now+1000, 0) }
	if b.StagedReceiptWindow == nil {
		t.Fatal("missing exact staged native window")
	}
	recovered, e := snapshotstream.SendStagedBaselineWithRetry(ctx, newP.Capture.SpoolPath, prepared.Intent, func(c context.Context, i snapshotstream.BaselineIntent) error {
		if i != prepared.Intent || !active {
			return errRebaselineSource
		}
		return b.VerifyCurrent(c, nil, newP)
	}, fixture, &receiptKey.PublicKey, shifted, *b.StagedReceiptWindow)
	if e != nil || recovered == nil || fixture.lookup != 1 || fixture.writes != 0 || !bytes.Equal(mustJSON(receipt), mustJSON(recovered)) {
		t.Fatal("historical lost ACK did not recover original exact receipt", e)
	}
	if err = j.record("receipt", nodeBaselineAck{prepared.ManifestSHA256, *recovered}); err != nil {
		t.Fatal(err)
	}
	receiptSHA := provisioningHash(mustJSON(receipt))
	targetChain := nodeclient.PhysicalChain{Workspace: p.Workspace, Sender: p.SourceNode, Receiver: p.SourceNode, Dataset: "sqlite-db", KeyID: p.Target.DeltaKeyID, KeyEpoch: p.Target.DeltaKeyEpoch, GraphID: p.GraphID, RootReceiptSHA256: receiptSHA, PolicyEpoch: p.Target.PolicyEpoch}
	remotePolicy := physicalRemotePolicy{Chain: targetChain, BaselineManifestSHA256: prepared.ManifestSHA256,
		BaselineKeyID: p.Target.KeyID, BaselineKeyEpoch: p.Target.KeyEpoch, BaselinePolicyEpoch: p.Target.PolicyEpoch,
		RecoveryFingerprint: localFP, BaselineEnvelopeSHA256: p.Target.EnvelopeSHA256,
		DeltaEnvelopeSHA256: p.Target.DeltaEnvelopeSHA256, MaxCipherBytes: p.Target.MaxCipherBytes, IssuedAt: p.IssuedAt,
		ExpiresAt: cfg.policy.Remote.ExpiresAt}
	signRaw := func(key *ecdsa.PrivateKey, domain string, v any) string {
		h := sha256.Sum256(append([]byte(domain), mustJSON(v)...))
		r, s, e := ecdsa.Sign(rand.Reader, key, h[:])
		if e != nil {
			t.Fatal(e)
		}
		sig := make([]byte, 64)
		r.FillBytes(sig[:32])
		s.FillBytes(sig[32:])
		return base64.RawURLEncoding.EncodeToString(sig)
	}
	localPolicy := physicalLocalPolicy{Format: physicalLocalFormat, Remote: remotePolicy, RemoteSignature: signRaw(owner,
		physicalRemoteDomain, remotePolicy), Source: newP, ReceiptPublicPath: receiptPath,
		LocalWrappedSHA256: p.Target.DeltaLocalWrappedSHA256, JournalDir: filepath.Join(childPath, "physical-chain"),
		MaxChangedBytes: p.Target.MaxChangedBytes, RequestIntervalMillis: p.Target.RequestIntervalMillis}
	localRaw, localSig := seal(physicalLocalDomain, localPolicy)
	provisioning := mustJSON(signedPhysicalLocal{ownerDER, localRaw, localSig})
	body := rebaselineActiveBody{Version: 1, Audience: "wick-control-plane-rebaseline-activation-v1", OperationID: op,
		ProposalSHA256: w.ProposalSHA256, Workspace: p.Workspace, SourceNode: p.SourceNode, GraphID: p.GraphID,
		Decision: "commit", FreezeSHA256: strings.Repeat("a", 64), Prior: p.Prior,
		Target: rebaselineActiveTarget{prepared.ManifestSHA256, receiptSHA, provisioningHash(provisioning), targetChain,
			strings.Repeat("b", 64)}, DecidedAt: time.Now().Unix()}
	selection := nodeclient.RebaselineSourceActivation{Approval: rawApproval, Activation: mustJSON(signedRebaselineActive{body, signRaw(receiptKey, rebaselineActivationDomain, body)}), Provisioning: string(provisioning), Finalized: true}
	activeCfg, e := verifyActiveRebaselineSource(o, cfg, selection)
	if e != nil {
		t.Fatal("new exact active selector", e)
	}
	// Active historical verification must rely on the signed target and
	// retained selection, not require the mutable operator anchor afterwards.
	if drift {
		if _, e = readRebaselineSourceAnchor(o, cfg, filepath.Join(root, "absent-operator-anchor.json")); e == nil {
			t.Fatal("absent target configuration accepted")
		}
		if _, e = verifyActiveRebaselineSource(o, cfg, selection); e != nil {
			t.Fatal("finalized target lost after config removal", e)
		}
		targetPreview := nodeclient.SignedJoinRestorePermit{SchemaDigest: targetSchema, Preview: &nodeclient.JoinRestorePreview{SchemaDigest: targetSchema}}
		if !sourceSuccessorSchemaMatches(activeCfg, targetPreview) {
			t.Fatal("active target successor schema denied")
		}
		targetPreview.SchemaDigest = schema
		targetPreview.Preview.SchemaDigest = schema
		if sourceSuccessorSchemaMatches(activeCfg, targetPreview) {
			t.Fatal("historical schema substituted in successor")
		}
	}

	decision := nodeclient.JoinDecision{Workspace: p.Workspace, SourceNode: p.SourceNode, GraphID: p.GraphID, Dataset: "all", Strategy: "logical-merge", ManifestDigest: prepared.ManifestSHA256, ReceiptDigest: receiptSHA, Generation: 1, KeyEpoch: p.Target.KeyEpoch}
	if !sourceJoinDecisionMatchesPhysical(decision, activeCfg) {
		t.Fatal("exact finalized successor source rejected")
	}
	decision.ManifestDigest = oldManifest
	decision.ReceiptDigest = oldReceipt
	decision.KeyEpoch = p.Prior.BaselineKeyEpoch
	if sourceJoinDecisionMatchesPhysical(decision, activeCfg) {
		t.Fatal("old source decision accepted after activation")
	}

	bad := selection
	bad.Finalized = false
	if _, err = verifyActiveRebaselineSource(o, cfg, bad); err == nil {
		t.Fatal("unsettled activation accepted")
	}
	bad = selection
	bad.Activation = mustJSON(signedRebaselineActive{body, signRaw(owner, rebaselineActivationDomain, body)})
	if _, err = verifyActiveRebaselineSource(o, cfg, bad); err == nil {
		t.Fatal("owner impersonated independent receipt signer")
	}
	wrongBody := body
	wrongBody.Target.BaselineReceiptSHA256 = oldReceipt
	bad = selection
	bad.Activation = mustJSON(signedRebaselineActive{wrongBody, signRaw(receiptKey, rebaselineActivationDomain, wrongBody)})
	if _, err = verifyActiveRebaselineSource(o, cfg, bad); err == nil {
		t.Fatal("old receipt substituted")
	}
	if _, err = os.Stat(filepath.Join(state, rebaselineActiveFile)); !os.IsNotExist(err) {
		t.Fatal("verification alone activated")
	}
	selectorBytes := mustJSON(selection)
	// Simulate a finalized remote decision and a response interruption
	// before local write. A stale head or changed decision must never
	// make the protected local selector authoritative.
	headOK := func(context.Context) (nodeclient.PhysicalHead, error) {
		return nodeclient.PhysicalHead{Generation: 1, ReceiptSHA256: receiptSHA}, nil
	}
	readOK := func(context.Context) (nodeclient.RebaselineSourceActivation, error) { return selection, nil }
	if err = finalizeNativeRebaselineSelector(ctx, dir, selectorBytes, receiptSHA, func(context.Context) (nodeclient.PhysicalHead, error) {
		return nodeclient.PhysicalHead{Generation: 1, ReceiptSHA256: oldReceipt}, nil
	}, readOK); err == nil {
		t.Fatal("stale remote head accepted")
	}
	if err = finalizeNativeRebaselineSelector(ctx, dir, selectorBytes, receiptSHA, headOK, func(context.Context) (nodeclient.RebaselineSourceActivation, error) {
		return nodeclient.RebaselineSourceActivation{}, errors.New("lost response")
	}); err == nil {
		t.Fatal("lost finalized response accepted")
	}
	if err = finalizeNativeRebaselineSelector(ctx, dir, selectorBytes, receiptSHA, headOK, func(context.Context) (nodeclient.RebaselineSourceActivation, error) { return bad, nil }); err == nil {
		t.Fatal("changed decision accepted")
	}
	if _, err = os.Stat(filepath.Join(state, rebaselineActiveFile)); !os.IsNotExist(err) {
		t.Fatal("interrupted activation persisted selector")
	}
	if err = finalizeNativeRebaselineSelector(ctx, dir, selectorBytes, receiptSHA, headOK, readOK); err != nil {
		t.Fatal("exact activation resume", err)
	}
	if err = retainVerifiedRebaselineSelector(dir, selectorBytes); err != nil {
		t.Fatal("exact retained retry failed", err)
	}
	if err = retainVerifiedRebaselineSelector(dir, mustJSON(bad)); err == nil {
		t.Fatal("selector replacement accepted")
	}
	saved, err := nodeRead(filepath.Join(state, rebaselineActiveFile), rebaselineActiveLimit)
	if err != nil || !bytes.Equal(saved, selectorBytes) {
		t.Fatal("selector altered")
	}
	if current, err := verifyActiveRebaselineSource(o, cfg, selection); err != nil || current.state != childPath {
		t.Fatal("retained child verify", err)
	}
	oldAgain, err = nodeRead(filepath.Join(state, productionBundleFile), productionBundleLimit)
	if err != nil || !bytes.Equal(oldBundle, oldAgain) {
		t.Fatal("activation changed old provisioning")
	}
	// Corruption must fail before reading any old root fallback.
	if err = os.WriteFile(filepath.Join(state, rebaselineActiveFile), []byte("{corrupted"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = loadPhysicalProvision(o, dir, nodePinned{}, "node"); err == nil {
		t.Fatal("corrupt selector fell back")
	}

}
