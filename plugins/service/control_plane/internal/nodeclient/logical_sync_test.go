package nodeclient

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/hpke"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	_ "github.com/glebarez/go-sqlite"
	"github.com/yogasw/wick/pkg/replica"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/logicalmerge"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestLogicalSyncProofHTTPAndRecipientReceipt(t *testing.T) {
	actor := newKey(t)
	authority := newKey(t)
	recovery, err := hpke.MLKEM768X25519().GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	grant := logicalmerge.Recipient{Node: "node", RecoveryFingerprint: logicalHash(string(recovery.PublicKey().Bytes())), GrantEpoch: 1}
	graph := strings.Repeat("a", 64)
	draft := logicalmerge.Revision{Workspace: testWorkspace, Key: logicalmerge.Key{Dataset: "connector", ID: "test-connector"}, Actor: "node", Seq: 1, Epoch: 1}
	meta := logicalmerge.Metadata{Kind: "fixture", Label: "fixture config"}
	approve := func(_ context.Context, _ logicalmerge.Event, r logicalmerge.Recipient) error {
		if r != grant {
			return errLogicalSync
		}
		return nil
	}
	sealed, err := logicalmerge.SealMetadataRevision(t.Context(), draft, meta, []logicalmerge.RecipientPublic{{Grant: grant, Public: recovery.PublicKey().Bytes()}}, approve)
	if err != nil {
		t.Fatal(err)
	}
	out, err := logicalmerge.PrepareLogicalPublication(graph, sealed)
	if err != nil {
		t.Fatal(err)
	}
	p, err := logicalmerge.ValidateOutgoingLogical(out, graph, testWorkspace, "node")
	if err != nil {
		t.Fatal(err)
	}
	r := p.Recipients[0]
	d := logicalmerge.LogicalDelivery{Cursor: 1, GraphID: graph, Revision: p.Revision, RevisionID: p.RevisionID, ManifestSHA256: logicalHash(out.Manifest), CipherBytes: p.CipherBytes, Recipient: r}
	body, _ := json.Marshal([]any{"wick-logical-delivery-v1", d.ManifestSHA256, d.RevisionID, d.GraphID, testWorkspace, "node", r.Node, r.RecoveryFingerprint, r.GrantEpoch, r.EnvelopeSHA256, p.Revision.BlobSHA, p.CipherBytes, r.EnvelopeBytes, d.Cursor})
	h := sha256.Sum256(append([]byte("wick/logical-delivery-receipt/v1\x00"), body...))
	x, y, e := ecdsa.Sign(rand.Reader, authority, h[:])
	if e != nil {
		t.Fatal(e)
	}
	sig := make([]byte, 64)
	x.FillBytes(sig[:32])
	y.FillBytes(sig[32:])
	d.Receipt = logicalmerge.LogicalReceipt{Body: string(body), Signature: base64.RawURLEncoding.EncodeToString(sig)}
	token := tokenOfByte(8)
	seq := uint64(0)
	mode := "ok"
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		raw, _ := base64.RawURLEncoding.DecodeString(req.Header.Get("Wick-Logical-Intent"))
		credRaw, _ := base64.RawURLEncoding.DecodeString(req.Header.Get("Wick-Logical-Credential"))
		var i logicalIntent
		var c struct {
			NodeID   string `json:"nodeId"`
			Token    string `json:"token"`
			Sequence uint64 `json:"sequence"`
			Proof    string `json:"proof"`
		}
		if json.Unmarshal(raw, &i) != nil || json.Unmarshal(credRaw, &c) != nil || i.Workspace != testWorkspace || i.ActorNode != "node" || c.NodeID != "node" || c.Token != token || c.Sequence != seq+1 || req.Method != "POST" || req.URL.Path != "/v1/logical-sync/"+strings.TrimPrefix(i.Action, "logical_") {
			t.Error("wrong machine request")
			w.WriteHeader(403)
			return
		}
		canonical, _ := json.Marshal(i)
		input := deviceProofInput(testWorkspace, "node", syncProofPath, token, c.Sequence, raw)
		sum := sha256.Sum256(input)
		proof, _ := base64.RawURLEncoding.DecodeString(c.Proof)
		if len(proof) != 64 || !bytes.Equal(canonical, raw) || !ecdsa.Verify(&actor.PublicKey, sum[:], new(big.Int).SetBytes(proof[:32]), new(big.Int).SetBytes(proof[32:])) {
			t.Error("wrong enrolled proof")
			w.WriteHeader(403)
			return
		}
		seq = c.Sequence
		w.Header().Set("Content-Type", "application/json")
		actual := d
		if mode == "bad-receipt" {
			actual.Receipt.Signature = strings.Repeat("A", 86)
		}
		switch i.Action {
		case "logical_publish":
			var request struct {
				Manifest, Content string
				Envelopes         []string
			}
			b, _ := io.ReadAll(req.Body)
			if json.Unmarshal(b, &request) != nil || request.Manifest != out.Manifest || i.Reference != logicalHash(out.Manifest) || request.Content != base64.RawURLEncoding.EncodeToString(out.Content) || len(request.Envelopes) != 1 || request.Envelopes[0] != base64.RawURLEncoding.EncodeToString(out.Envelopes[0]) {
				t.Error("wrong outgoing package")
				w.WriteHeader(403)
				return
			}
			if mode == "lost-ack" {
				w.WriteHeader(503)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"receipts": []LogicalPublishReceipt{{Node: "node", Cursor: 1, Receipt: actual.Receipt}}})
		case "logical_pull":
			if i.Reference == "1" && req.ContentLength == 0 {
				json.NewEncoder(w).Encode(map[string]any{"delivery": nil})
				return
			}
			if i.Reference != "0" || req.ContentLength != 0 {
				t.Error("wrong cursor")
				w.WriteHeader(403)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"delivery": actual})
		case "logical_download":
			attested := strings.HasPrefix(i.Reference, "1:apply:")
			if attested {
				body, _ := io.ReadAll(req.Body)
				var att replica.MappingAttestation
				if i.Reference != "1:apply:"+logicalHash(string(body)) || json.Unmarshal(body, &att) != nil || att.Claims.RevisionID != d.RevisionID || att.Claims.Node != "node" || att.Signature != strings.Repeat("A", 86) {
					t.Error("invalid exact commitment proof")
					w.WriteHeader(403)
					return
				}
			} else if (i.Reference != "1" && i.Reference != "1:apply") || req.ContentLength != 0 {
				t.Error("wrong cursor")
				w.WriteHeader(403)
				return
			}
			blob := out.Content
			if mode == "tamper" {
				blob = bytes.Repeat([]byte{7}, len(blob))
			}
			reply := map[string]any{"content": base64.RawURLEncoding.EncodeToString(blob), "envelope": base64.RawURLEncoding.EncodeToString(out.Envelopes[0])}
			if mode == "remote-authorized" && attested {
				reply["remotePermit"] = map[string]any{"permit": "exact-test-proof", "signature": "synthetic"}
			}
			json.NewEncoder(w).Encode(reply)
		default:
			w.WriteHeader(403)
		}
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client, err := NewWithDeviceProof(server.URL, testWorkspace, roots, actor)
	if err != nil {
		t.Fatal(err)
	}
	session := &Session{client: client, nodeID: "node", token: token, fingerprint: client.device.fingerprint, seq: new(fakeSequence), gate: make(chan struct{}, 1)}
	policy := func(context.Context, logicalmerge.LogicalDelivery) (logicalmerge.Recipient, error) { return grant, nil }
	if _, err = session.PublishLogical(t.Context(), out, graph, &authority.PublicKey); err != nil {
		t.Fatal(err)
	}
	got, err := session.PullLogical(t.Context(), 0, graph, &authority.PublicKey, policy)
	if err != nil || got == nil {
		t.Fatal(err)
	}
	c, w, err := session.DownloadLogical(t.Context(), *got, graph, &authority.PublicKey, policy)
	if err != nil {
		t.Fatal(err)
	}
	opened, err := logicalmerge.OpenMetadataRevision(t.Context(), sealed.Event, c, logicalmerge.RecipientEnvelope{Grant: grant, Wrapped: w}, grant, recovery, approve)
	if err != nil || opened.Label != meta.Label {
		t.Fatal("recipient couldn't open publication")
	}
	mode = "bad-receipt"
	if _, err = session.PublishLogical(t.Context(), out, graph, &authority.PublicKey); err == nil {
		t.Fatal("bad publish receipt accepted")
	}
	if _, err = session.PullLogical(t.Context(), 0, graph, &authority.PublicKey, policy); err == nil {
		t.Fatal("bad pull receipt accepted")
	}
	mode = "tamper"
	if _, _, err = session.DownloadLogical(t.Context(), *got, graph, &authority.PublicKey, policy); err == nil {
		t.Fatal("tampered blob accepted")
	}
	if seq != 6 {
		t.Fatal("proof sequence not durable")
	}
	// Exercise native outbox/inbox + detached replay through this proof-bound
	// HTTPS fixture, with lost publication response and journal reopen.
	dir := t.TempDir()
	open := func(name string) *sql.DB {
		db, err := sql.Open("sqlite", filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		db.SetMaxOpenConns(1)
		t.Cleanup(func() { db.Close() })
		return db
	}
	jdb, ldb := open("journal.db"), open("ledger.db")
	journal, err := logicalmerge.OpenLogicalJournal(t.Context(), jdb, graph, testWorkspace, "node")
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := logicalmerge.OpenDetachedLedger(t.Context(), ldb, testWorkspace)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = journal.Enqueue(t.Context(), out); err != nil {
		t.Fatal(err)
	}
	runner := &LogicalRunner{Session: session, Journal: journal, Ledger: ledger, Graph: graph, AuthorityPin: &authority.PublicKey, Policy: policy, Recovery: recovery, AuthorizeEnvelope: approve}
	mode = "lost-ack"
	if _, err = runner.Tick(t.Context()); err == nil {
		t.Fatal("lost ACK accepted")
	}
	pending, err := journal.Pending(t.Context())
	if err != nil || pending == nil || pending.Data.Manifest != out.Manifest {
		t.Fatal("exact pending bytes lost")
	}
	jdb.Close()
	jdb = open("journal.db")
	journal, err = logicalmerge.OpenLogicalJournal(t.Context(), jdb, graph, testWorkspace, "node")
	if err != nil {
		t.Fatal(err)
	}
	runner.Journal = journal
	mode = "ok"
	if _, e := runner.Tick(t.Context()); e == nil {
		t.Fatal("outbox retry bypassed cooling window")
	}
	expireGateBackoffForTest(t, session.client)
	coreCalls := 0
	runner.CoreApply = func(_ context.Context, p replica.ApplyRequest) (replica.ApplyResult, error) {
		coreCalls++
		if p.Delivery.RevisionID != d.RevisionID || !bytes.Equal(p.Content, out.Content) || !bytes.Equal(p.Envelope, out.Envelopes[0]) {
			t.Fatal("core did not receive exact signed ciphertext")
		}
		if coreCalls == 1 {
			return replica.ApplyResult{}, errLogicalSync
		}
		return replica.ApplyResult{RevisionID: d.RevisionID, Status: "applied"}, nil
	}
	if first, err := runner.Tick(t.Context()); err == nil || !first.Published || first.Received || first.Cursor != 0 {
		t.Fatal("failed core apply advanced cursor", err)
	}
	tick, err := runner.Tick(t.Context())
	if err != nil || tick.Published || !tick.Received || tick.Cursor != 1 || tick.CoreStatus != "applied" || coreCalls != 2 || len(tick.Heads) != 1 || tick.Heads[0].Metadata.Label != meta.Label {
		t.Fatalf("native durable tick failed: %+v %v", tick, err)
	}
	again, err := runner.Tick(t.Context())
	if err != nil || again.Published || again.Received || again.Cursor != 1 {
		t.Fatal("replay duplicated work", err)
	}
	if pending, err := journal.Pending(t.Context()); err != nil || pending != nil {
		t.Fatal("receipt not committed")
	}

	// Remote profile drains and persists detached receipt history even if the
	// mapping authority is not ready; it does not silently mark core applied.
	remoteJDB, remoteLDB := open("remote-journal.db"), open("remote-ledger.db")
	remoteJournal, e := logicalmerge.OpenLogicalJournal(t.Context(), remoteJDB, graph, testWorkspace, "node")
	if e != nil {
		t.Fatal(e)
	}
	remoteLedger, e := logicalmerge.OpenDetachedLedger(t.Context(), remoteLDB, testWorkspace)
	if e != nil {
		t.Fatal(e)
	}
	remoteRunner := &LogicalRunner{Session: session, Journal: remoteJournal, Ledger: remoteLedger, Graph: graph, AuthorityPin: &authority.PublicKey, Policy: policy, Recovery: recovery, AuthorizeEnvelope: approve, RemoteApply: true}
	remoteRunner.CorePrepare = func(_ context.Context, delivery replica.LogicalDelivery) (replica.MappingAttestation, error) {
		return replica.MappingAttestation{Claims: replica.MappingCommitmentClaims{RevisionID: delivery.RevisionID, Node: delivery.Recipient.Node, Graph: graph}, Signature: strings.Repeat("A", 86)}, nil
	}
	remoteCalls := 0
	remoteRunner.CoreApply = func(_ context.Context, p replica.ApplyRequest) (replica.ApplyResult, error) {
		remoteCalls++
		if p.Delivery.RevisionID != d.RevisionID || !bytes.Equal(p.Content, out.Content) || !bytes.Equal(p.Envelope, out.Envelopes[0]) || !bytes.Contains(p.RemotePermit, []byte("exact-test-proof")) {
			t.Fatal("missing exact gate assertion")
		}
		if remoteCalls == 1 {
			return replica.ApplyResult{}, errLogicalSync
		}
		return replica.ApplyResult{RevisionID: d.RevisionID, Status: "applied"}, nil
	}
	mode = "ok"
	staged, e := remoteRunner.Tick(t.Context())
	if e != nil || !staged.Received || staged.Cursor != 1 || staged.CoreStatus != "staged" || remoteCalls != 0 {
		t.Fatalf("detached stage: %+v %v", staged, e)
	}
	wait, e := remoteRunner.Tick(t.Context())
	if e != nil || wait.CoreStatus != "awaiting_authority" || remoteCalls != 0 {
		t.Fatalf("missing permit applied: %+v %v", wait, e)
	}
	mode = "remote-authorized"
	if _, e = remoteRunner.Tick(t.Context()); e == nil || remoteCalls != 1 {
		t.Fatal("failed core apply was accepted")
	}
	// Crash/restart after failure: exact staged state still resumes.
	remoteJDB.Close()
	remoteJDB = open("remote-journal.db")
	remoteRunner.Journal, e = logicalmerge.OpenLogicalJournal(t.Context(), remoteJDB, graph, testWorkspace, "node")
	if e != nil {
		t.Fatal(e)
	}
	applied, e := remoteRunner.Tick(t.Context())
	if e != nil || applied.CoreStatus != "applied" || remoteCalls != 2 {
		t.Fatalf("apply retry: %+v %v", applied, e)
	}
	remoteJDB.Close()
	remoteJDB = open("remote-journal.db")
	remoteRunner.Journal, e = logicalmerge.OpenLogicalJournal(t.Context(), remoteJDB, graph, testWorkspace, "node")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = remoteRunner.Tick(t.Context()); e != nil || remoteCalls != 2 {
		t.Fatal("acknowledged core mutation retried after restart", e)
	}

	// Actual supervisor captures only approved changed metadata after the
	// detached inbox and core ack are caught up. Identical values are no-op.
	peerKey, e := hpke.MLKEM768X25519().GenerateKey()
	if e != nil {
		t.Fatal(e)
	}
	peer := replica.Recipient{Node: "peer", RecoveryFingerprint: replica.Fingerprint(peerKey.PublicKey().Bytes()), GrantEpoch: 1}
	localMeta := meta
	profileOK := true
	sup := &LogicalSupervisor{Runner: remoteRunner, Keys: []replica.Key{draft.Key}, Recipients: []replica.RecipientPublic{{Grant: grant, Public: recovery.PublicKey().Bytes()}, {Grant: peer, Public: peerKey.PublicKey().Bytes()}}, Capture: func(ctx context.Context, k replica.Key) (replica.CaptureResult, error) {
		return replica.CaptureResult{Key: k, Metadata: localMeta}, nil
	}, Authorize: func(_ context.Context, e replica.Event, r replica.Recipient) error {
		if r != grant && r != peer {
			return errLogicalSync
		}
		return nil
	}, VerifyProfile: func(context.Context) error {
		if !profileOK {
			return errLogicalSync
		}
		return nil
	}}
	unchanged, e := sup.Tick(t.Context())
	if e != nil || unchanged.Captured {
		t.Fatal("unchanged metadata recaptured", e)
	}
	localMeta.Label = "Changed locally"
	profileOK = false
	if _, e = sup.Tick(t.Context()); e == nil {
		t.Fatal("revoked profile captured")
	}
	profileOK = true
	captured, e := sup.Tick(t.Context())
	if e != nil || !captured.Captured {
		t.Fatal("local edit not queued", e)
	}
	pending, e = remoteRunner.Journal.Pending(t.Context())
	if e != nil || pending == nil {
		t.Fatal("no durable source capture")
	}
	pub, e := logicalmerge.ValidateOutgoingLogical(pending.Data, graph, testWorkspace, "node")
	if e != nil || pub.Revision.Seq != 2 || len(pub.Revision.Parents) != 1 || pub.Revision.Parents[0] != d.RevisionID || len(pub.Recipients) != 2 {
		t.Fatal("wrong exact next causal capture", e)
	}

}
