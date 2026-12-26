//go:build linux && !android && replica_core_fixture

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
	"encoding/base64"
	"encoding/json"
	"github.com/yogasw/wick/internal/configs"
	"github.com/yogasw/wick/internal/connectors"
	"github.com/yogasw/wick/internal/replication"
	"github.com/yogasw/wick/pkg/replica"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSuccessorReplicaChildCoreGrant(t *testing.T) {
	ctx := t.Context()
	now := time.Now()
	home := t.TempDir()
	if e := os.Chmod(home, 0700); e != nil {
		t.Fatal(e)
	}
	t.Setenv("HOME", home)
	state := filepath.Join(home, "state")
	oldDir := filepath.Join(home, "join-old")
	for _, p := range []string{state, oldDir} {
		if e := os.Mkdir(p, 0700); e != nil {
			t.Fatal(e)
		}
	}
	dir, e := openNodeStateDirectory(state)
	if e != nil {
		t.Fatal(e)
	}
	defer dir.Close()
	signer, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	der, e := x509.MarshalPKIXPublicKey(&signer.PublicKey)
	if e != nil {
		t.Fatal(e)
	}
	sig := func(raw []byte) string {
		sum := sha256.Sum256(raw)
		r, s, e := ecdsa.Sign(rand.Reader, signer, sum[:])
		if e != nil {
			t.Fatal(e)
		}
		w := make([]byte, 64)
		r.FillBytes(w[:32])
		s.FillBytes(w[32:])
		return base64.RawURLEncoding.EncodeToString(w)
	}
	decisionSign := func(d nodeclient.JoinDecision) nodeclient.JoinDecision {
		raw, _ := json.Marshal([]any{"wick-database-join-v1", d.Workspace, d.SourceNode, d.Dataset, d.Strategy, d.GraphID, d.TicketHash, d.ExpiresAt, d.ManifestDigest, d.ReceiptDigest, d.Generation, d.KeyEpoch})
		d.Signature = sig(raw)
		return d
	}
	hash := func(v byte) string { return base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{v}, 32)) }
	h := func(v string) string { return strings.Repeat(v, 64) }
	old := decisionSign(nodeclient.JoinDecision{Workspace: "lab", SourceNode: "source", Dataset: "all", Strategy: "logical-merge", ManifestDigest: h("a"), ReceiptDigest: h("b"), GraphID: h("c"), Generation: 1, KeyEpoch: 1, TicketHash: hash(1), ExpiresAt: now.Add(-time.Hour).UnixMilli()})
	d := old
	d.TicketHash = hash(2)
	d.ManifestDigest = h("d")
	d.ReceiptDigest = h("e")
	d.KeyEpoch = 2
	d.ExpiresAt = now.Add(4 * time.Minute).UnixMilli()
	d = decisionSign(d)
	recovery, e := hpke.MLKEM768X25519().GenerateKey()
	if e != nil {
		t.Fatal(e)
	}
	private, e := recovery.Bytes()
	if e != nil {
		t.Fatal(e)
	}
	defer clear(private)
	rpath := filepath.Join(oldDir, "recovery-private.bin")
	if e = os.WriteFile(rpath, private, 0600); e != nil {
		t.Fatal(e)
	}
	recoveryFP := provisioningHash(recovery.PublicKey().Bytes())
	s := pairingStatus{State: state, Credential: filepath.Join(home, "credential"), Origin: "https://gate.example.test", Workspace: "lab", NodeID: "recipient", Fingerprint: hash(3), Enrolled: true}
	freshPin := func() string {
		k, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if e != nil {
			t.Fatal(e)
		}
		raw, e := x509.MarshalPKIXPublicKey(&k.PublicKey)
		if e != nil {
			t.Fatal(e)
		}
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	pins := joinBootstrapPins{JoinPublicDER: base64.RawURLEncoding.EncodeToString(der), OwnerPublicDER: freshPin(), ReceiptPublicDER: freshPin(), RemotePublicDER: freshPin()}
	b := localJoinBootstrap{Origin: s.Origin, Workspace: s.Workspace, Token: joinBootstrapToken{Decision: old, Pins: pins}, RecoveryPrivatePath: rpath}
	oldRaw, _ := json.Marshal(b)
	if e = nodePublish(dir, joinBootstrapFile, oldRaw); e != nil {
		t.Fatal(e)
	}
	oldMarker := filepath.Join(oldDir, "r2-import-ready.json")
	if e = os.WriteFile(oldMarker, []byte("old-history"), 0600); e != nil {
		t.Fatal(e)
	}
	trust := r2JoinTrust{Workspace: s.Workspace, Graph: old.GraphID, Node: s.NodeID, RecoveryFingerprint: recoveryFP, RecoveryPrivatePath: rpath, PermitDirectory: oldDir}
	sourceRecovery, e := hpke.MLKEM768X25519().GenerateKey()
	if e != nil {
		t.Fatal(e)
	}
	sourceRecoveryFP := provisioningHash(sourceRecovery.PublicKey().Bytes())
	body := nodeclient.JoinSuccessorBody{Version: 1,
		Audience:                        "wick-control-plane-join-successor-v1",
		Workspace:                       s.Workspace,
		GraphID:                         old.GraphID,
		SourceNode:                      old.SourceNode,
		RecipientNode:                   s.NodeID,
		RecipientFingerprint:            s.Fingerprint,
		RecoveryFingerprint:             recoveryFP,
		OldTicketHash:                   old.TicketHash,
		OldDecisionSignature:            old.Signature,
		Decision:                        d,
		PolicyEpoch:                     2,
		SourceRecoveryFingerprint:       sourceRecoveryFP,
		WorkspaceRecoveryFingerprint:    h("2"),
		WorkspaceRecoveryEnvelopeSHA256: h("3"),
		WorkspaceRecoveryKeyID:          "rb-data-" + h("4"),
		RestoreExpiresAt:                now.Add(4*time.Hour - time.Minute).UnixMilli(),
		IssuedAt:                        now.UnixMilli(),
		ExpiresAt:                       now.Add(30 * time.Minute).UnixMilli(),
	}
	raw, _ := json.Marshal(body)
	p := nodeclient.SignedJoinSuccessor{Body: body, Signature: sig(append([]byte("wick/control-plane/join-successor/v1\x00"), raw...))}
	hint := nodeclient.JoinSuccessorHint{OldTicketHash: old.TicketHash, NewTicketHash: d.TicketHash}
	bad := s
	bad.Fingerprint = hash(4)
	if _, e = retainJoinSuccessor(ctx, bad, dir, trust, &signer.PublicKey, hint, p, now); e == nil {
		t.Fatal("wrong proof accepted")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, e = retainJoinSuccessor(cancelled, s, dir, trust, &signer.PublicKey, hint, p, now); e == nil {
		t.Fatal("cancelled handoff accepted")
	}
	if _, e = os.Stat(filepath.Join(state, joinSuccessorFile)); !os.IsNotExist(e) {
		t.Fatal("unapproved selector written")
	}
	first, e := retainJoinSuccessor(ctx, s, dir, trust, &signer.PublicKey, hint, p, now)
	if e != nil {
		t.Fatal(e)
	}
	retry, e := retainJoinSuccessor(ctx, s, dir, trust, &signer.PublicKey, hint, p, now.Add(time.Minute))
	if e != nil || *retry != *first {
		t.Fatal("exact lost ACK resume failed", e)
	}
	altered := p
	altered.Body.Decision.TicketHash = hash(5)
	if _, e = retainJoinSuccessor(ctx, s, dir, trust, &signer.PublicKey, hint, altered, now); e == nil {
		t.Fatal("changed successor accepted")
	}
	child, e := successorJoinTrust(s, trust, first)
	if e != nil || child.PermitDirectory == trust.PermitDirectory {
		t.Fatal("successor directory did not isolate", e)
	}
	if _, e = os.Stat(filepath.Join(child.PermitDirectory, "r2-import-ready.json")); !os.IsNotExist(e) {
		t.Fatal("old marker copied")
	}
	got, e := os.ReadFile(oldMarker)
	if e != nil || string(got) != "old-history" {
		t.Fatal("old marker altered")
	}
	got, e = os.ReadFile(filepath.Join(state, joinBootstrapFile))
	if e != nil || !bytes.Equal(oldRaw, got) {
		t.Fatal("old bootstrap altered")
	}
	current, e := readRetainedJoinSuccessor(s, trust, &signer.PublicKey)
	if e != nil || *current != *first {
		t.Fatal("retained exact read rejected", e)
	}
	// Exact new signed R2 artifact + preview, never old marker,
	// drives the new independently selected epoch2 trust on both devices.
	i := nodeclient.JoinRestoreIntent{Kind: "r2-existing-baseline",
		Workspace:                       s.Workspace,
		GraphID:                         d.GraphID,
		TicketHash:                      d.TicketHash,
		SourceNode:                      d.SourceNode,
		RecipientNode:                   s.NodeID,
		SourceRecoveryFingerprint:       body.SourceRecoveryFingerprint,
		RecipientFingerprint:            s.Fingerprint,
		RecipientRecoveryFingerprint:    recoveryFP,
		Dataset:                         d.Dataset,
		ManifestDigest:                  d.ManifestDigest,
		ReceiptDigest:                   d.ReceiptDigest,
		Generation:                      d.Generation,
		KeyEpoch:                        d.KeyEpoch,
		PolicyEpoch:                     body.PolicyEpoch,
		ExpiresAt:                       body.RestoreExpiresAt,
		WorkspaceRecoveryFingerprint:    body.WorkspaceRecoveryFingerprint,
		WorkspaceRecoveryEnvelopeSHA256: body.WorkspaceRecoveryEnvelopeSHA256,
		WorkspaceRecoveryKeyID:          body.WorkspaceRecoveryKeyID,
	}
	signed := func(v any) string {
		raw, e := json.Marshal(v)
		if e != nil {
			t.Fatal(e)
		}
		return sig(raw)
	}
	permit := nodeclient.SignedJoinRestorePermit{Intent: i, RecipientPublic: base64.RawURLEncoding.EncodeToString(recovery.PublicKey().Bytes()), EnvelopeDigest: h("7"), EnvelopeCommitted: true, SchemaDigest: h("8")}
	permit.Signature = signed([]any{"wick-join-r2-restore-v1",
		i.Workspace,
		i.GraphID,
		i.TicketHash,
		i.SourceNode,
		i.RecipientNode,
		i.SourceRecoveryFingerprint,
		i.RecipientFingerprint,
		i.RecipientRecoveryFingerprint,
		i.Dataset,
		i.ManifestDigest,
		i.ReceiptDigest,
		i.Generation,
		i.KeyEpoch,
		i.PolicyEpoch,
		i.ExpiresAt, "workspace-recovery",
		i.WorkspaceRecoveryFingerprint,
		i.WorkspaceRecoveryEnvelopeSHA256,
		i.WorkspaceRecoveryKeyID})
	permit.ArtifactSignature = signed([]any{"wick-join-r2-artifact-v1", i.Workspace, i.GraphID, i.TicketHash, i.ManifestDigest, i.ReceiptDigest, i.RecipientNode, i.RecipientRecoveryFingerprint, permit.EnvelopeDigest, permit.SchemaDigest})
	preview := nodeclient.JoinRestorePreview{ManifestDigest: i.ManifestDigest, ReceiptDigest: i.ReceiptDigest, SchemaDigest: permit.SchemaDigest, ConnectorCount: 2, CustomDefinitionCount: 0, VerifiedAt: now.UnixMilli()}
	permit.Preview = &preview
	permit.PreviewSignature = signed([]any{"wick-join-r2-preview-v1", i.Workspace, i.GraphID, i.TicketHash, i.SourceNode, i.RecipientNode, i.ManifestDigest, i.ReceiptDigest, preview.SchemaDigest, preview.ConnectorCount, preview.CustomDefinitionCount, preview.VerifiedAt})
	if !first.Successor.MatchesRestoreIntent(permit.Intent) {
		t.Fatal("not exact successor permit")
	}
	// Existing old unapproved grant+draft/proposal remain immutable.
	oldDesc := successorReplicaDescriptor(trust)
	oldDesc.Epoch = 1
	oldHandle, e := openNodeStateDirectory(oldDir)
	if e != nil {
		t.Fatal(e)
	}
	defer oldHandle.Close()
	for _, pair := range []struct{ name, v string }{{"join.der", pins.JoinPublicDER}, {"owner.der", pins.OwnerPublicDER}, {"receipt.der", pins.ReceiptPublicDER}, {"remote.der", pins.RemotePublicDER}} {
		_, raw, e := parseJoinPin(pair.v)
		if e != nil || exactSuccessorFile(oldHandle, pair.name, raw) != nil {
			t.Fatal("old pins")
		}
	}
	oldTrustPath := filepath.Join(oldDir, successorReplicaTrustFile)
	raw, _ = json.Marshal(oldDesc)
	if e = exactSuccessorFile(oldHandle, successorReplicaTrustFile, raw); e != nil {
		t.Fatal(e)
	}
	draftFor := func(desc successorReplicaTrust) []byte {
		raw, e := json.Marshal(replication.LocalPolicy{Workspace: desc.Workspace,
			Graph: desc.Graph, Node: desc.Node,
			RecoveryFingerprint: desc.RecoveryFingerprint, Epoch: desc.Epoch,
			Records: []replication.LocalRecordPolicy{{Key: replica.Key{Dataset: "connector", ID: "stable-fixture"}, Capture: true, Apply: true}}})
		if e != nil {
			t.Fatal(e)
		}
		return raw
	}
	oldDraft, oldProposal := filepath.Join(oldDir, "automatic-draft.json"), filepath.Join(oldDir, "automatic-proposal.json")
	oldDraftRaw := draftFor(oldDesc)
	if e = os.WriteFile(oldDraft, oldDraftRaw, 0600); e != nil {
		t.Fatal(e)
	}
	if e = replication.PrepareCoreProposal(oldTrustPath, oldDraft, oldProposal); e != nil {
		t.Fatal("old fixture core proposal", e)
	}
	oldProposalRaw, e := os.ReadFile(oldProposal)
	if e != nil {
		t.Fatal(e)
	}
	var oldPP replica.MappingOwnerProposal
	if e = json.Unmarshal(oldProposalRaw, &oldPP); e != nil {
		t.Fatal(e)
	}
	denied := permit
	denied.Preview = nil
	if e = prepareSuccessorReplicaTrust(s, child, &signer.PublicKey, d, denied, pins, oldDir); e == nil {
		t.Fatal("unsigned preview created child trust")
	}
	if _, e = os.Stat(filepath.Join(child.PermitDirectory, successorReplicaTrustFile)); !os.IsNotExist(e) {
		t.Fatal("child trust created before verified preview")
	}
	if e = os.WriteFile(filepath.Join(oldDir, "automatic-approval.json"), []byte("unexpected approval"), 0600); e != nil {
		t.Fatal(e)
	}
	if e = prepareSuccessorReplicaTrust(s, child, &signer.PublicKey, d, permit, pins, oldDir); e == nil {
		t.Fatal("old approved authority migrated")
	}
	if e = os.Remove(filepath.Join(oldDir, "automatic-approval.json")); e != nil {
		t.Fatal(e)
	}
	if e = prepareSuccessorReplicaTrust(s, child, &signer.PublicKey, d, permit, pins, oldDir); e != nil {
		t.Fatal("new exact trust", e)
	}
	childPath := filepath.Join(child.PermitDirectory, successorReplicaTrustFile)
	t.Setenv("WICK_REPLICA_TRUST_FILE", oldTrustPath)
	if selectedSuccessorReplicaTrust(s, child, &signer.PublicKey, d, pins, func(p nodeclient.SignedJoinRestorePermit) bool { return first.Successor.MatchesRestoreIntent(p.Intent) }) {
		t.Fatal("old selector accepted")
	}
	t.Setenv("WICK_REPLICA_TRUST_FILE", childPath)
	if !selectedSuccessorReplicaTrust(s, child, &signer.PublicKey, d, pins, func(p nodeclient.SignedJoinRestorePermit) bool { return first.Successor.MatchesRestoreIntent(p.Intent) }) {
		t.Fatal("exact protected child selection denied")
	}
	desc := successorReplicaDescriptor(child)
	newDraft, newProposal := filepath.Join(child.PermitDirectory, "automatic-draft.json"), filepath.Join(child.PermitDirectory, "automatic-proposal.json")
	if e = os.WriteFile(newDraft, draftFor(desc), 0600); e != nil {
		t.Fatal(e)
	}
	if e = replication.PrepareCoreProposal(oldTrustPath, newDraft, newProposal); e == nil {
		t.Fatal("old epoch1 trust authorized new epoch2 draft")
	}
	if e = replication.PrepareCoreProposal(childPath, newDraft, newProposal); e != nil {
		t.Fatal("new core grant proposal", e)
	}
	newRaw, e := os.ReadFile(newProposal)
	if e != nil {
		t.Fatal(e)
	}
	var pp replica.MappingOwnerProposal
	if json.Unmarshal(newRaw, &pp) != nil || pp.Approval.Epoch != 2 || pp.Approval.GrantFingerprint == oldPP.Approval.GrantFingerprint {
		t.Fatal("fresh epoch2 grant not generated")
	}
	if _, e = replication.LoadCoreResolver(childPath); e == nil {
		t.Fatal("unapproved new child unexpectedly permits live apply")
	}
	unchanged, e := os.ReadFile(oldProposal)
	if e != nil || !bytes.Equal(unchanged, oldProposalRaw) {
		t.Fatal("old proposal overwritten")
	}
	unchanged, e = os.ReadFile(oldDraft)
	if e != nil || !bytes.Equal(unchanged, oldDraftRaw) {
		t.Fatal("old draft overwritten")
	}
	// Source role uses same signed preview and distinct protected recovery key.
	sourceState := filepath.Join(home, "source-state")
	sourceOldDir := filepath.Join(home, "source-old")
	sourceChildDir := filepath.Join(home, "source-child")
	for _, path := range []string{sourceState, sourceOldDir, sourceChildDir} {
		if e = os.Mkdir(path, 0700); e != nil {
			t.Fatal(e)
		}
	}
	sourcePrivate, e := sourceRecovery.Bytes()
	if e != nil {
		t.Fatal(e)
	}
	defer clear(sourcePrivate)
	sourceKeyPath := filepath.Join(sourceOldDir, "recovery-private.bin")
	if e = os.WriteFile(sourceKeyPath, sourcePrivate, 0600); e != nil {
		t.Fatal(e)
	}
	sourceOldHandle, e := openNodeStateDirectory(sourceOldDir)
	if e != nil {
		t.Fatal(e)
	}
	defer sourceOldHandle.Close()
	for _, pair := range []struct{ name, v string }{{"join.der", pins.JoinPublicDER}, {"owner.der", pins.OwnerPublicDER}, {"receipt.der", pins.ReceiptPublicDER}, {"remote.der", pins.RemotePublicDER}} {
		_, raw, e := parseJoinPin(pair.v)
		if e != nil || exactSuccessorFile(sourceOldHandle, pair.name, raw) != nil {
			t.Fatal("source old independent pins")
		}
	}
	sourceS := pairingStatus{State: sourceState, Credential: filepath.Join(home, "source-credential"), Origin: s.Origin, Workspace: s.Workspace, NodeID: old.SourceNode, Enrolled: true}
	sourceT := r2JoinTrust{Workspace: s.Workspace, Graph: d.GraphID, Node: old.SourceNode, RecoveryFingerprint: sourceRecoveryFP, RecoveryPrivatePath: sourceKeyPath, PermitDirectory: sourceChildDir}
	if e = prepareSuccessorReplicaTrust(sourceS, sourceT, &signer.PublicKey, d, permit, pins, sourceOldDir); e != nil {
		t.Fatal("source exact verified preview", e)
	}
	sourceDesc := successorReplicaDescriptor(sourceT)
	sourceDraft, sourceProposal := filepath.Join(sourceChildDir, "automatic-draft.json"), filepath.Join(sourceChildDir, "automatic-proposal.json")
	if e = os.WriteFile(sourceDraft, draftFor(sourceDesc), 0600); e != nil {
		t.Fatal(e)
	}
	sourcePath := filepath.Join(sourceChildDir, successorReplicaTrustFile)
	if e = replication.PrepareCoreProposal(sourcePath, sourceDraft, sourceProposal); e != nil {
		t.Fatal("source new core grant", e)
	}
	sourceRaw, e := os.ReadFile(sourceProposal)
	if e != nil {
		t.Fatal(e)
	}
	var sp replica.MappingOwnerProposal
	if json.Unmarshal(sourceRaw, &sp) != nil || sp.Approval.Epoch != 2 || sp.Approval.GrantFingerprint == pp.Approval.GrantFingerprint {
		t.Fatal("distinct source/recipient grant keys not generated")
	}
	if e = replication.PrepareCoreProposal(childPath, newDraft, newProposal); e != nil {
		t.Fatal("same exact child grant retry", e)
	}
	newAgain, e := os.ReadFile(newProposal)
	if e != nil || !bytes.Equal(newAgain, newRaw) {
		t.Fatal("exact new proposal retry changed grant")
	}
	for _, path := range []string{oldTrustPath, childPath, sourcePath} {
		deferred := &replication.DeferredMetadataService{TrustPath: path, Connectors: &connectors.Service{}, Configs: &configs.Service{}}
		if _, e = deferred.Capture(ctx, replica.CaptureRequest{Key: replica.Key{Dataset: "connector", ID: "stable-fixture"}}); e == nil {
			t.Fatal("unapproved DeferredMetadataService accepted capture")
		}
	}
	if _, e = replication.LoadCoreResolver(oldTrustPath); e == nil {
		t.Fatal("old unapproved selector unexpectedly permits live apply")
	}
	symlink := filepath.Join(home, "foreign-trust")
	if e = os.Symlink(childPath, symlink); e != nil {
		t.Fatal(e)
	}
	if _, e = replication.LoadCoreResolver(symlink); e == nil {
		t.Fatal("symlink child selector accepted")
	}
	if _, e = replication.LoadCoreResolver(sourcePath); e == nil {
		t.Fatal("unapproved source child unexpectedly permits live apply")
	}
	if e = os.WriteFile(filepath.Join(state, joinSuccessorFile), []byte("bad"), 0600); e != nil {
		t.Fatal(e)
	}
	if x, e := readRetainedJoinSuccessor(s, trust, &signer.PublicKey); e == nil || x != nil {
		t.Fatal("corrupt selector fell back")
	}
}
