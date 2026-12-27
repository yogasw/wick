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
	"encoding/base64"
	"encoding/json"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRetainedJoinSuccessorPreservesProtectedOldHistory(t *testing.T) {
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
	b := localJoinBootstrap{Origin: s.Origin, Workspace: s.Workspace, Token: joinBootstrapToken{Decision: old, Pins: joinBootstrapPins{JoinPublicDER: base64.RawURLEncoding.EncodeToString(der)}}, RecoveryPrivatePath: rpath}
	oldRaw, _ := json.Marshal(b)
	if e = nodePublish(dir, joinBootstrapFile, oldRaw); e != nil {
		t.Fatal(e)
	}
	oldMarker := filepath.Join(oldDir, "r2-import-ready.json")
	if e = os.WriteFile(oldMarker, []byte("old-history"), 0600); e != nil {
		t.Fatal(e)
	}
	trust := r2JoinTrust{Workspace: s.Workspace, Graph: old.GraphID, Node: s.NodeID, RecoveryFingerprint: recoveryFP, RecoveryPrivatePath: rpath, PermitDirectory: oldDir}
	body := nodeclient.JoinSuccessorBody{Version: 1, Audience: "wick-control-plane-join-successor-v1",
		Workspace: s.Workspace, GraphID: old.GraphID, SourceNode: old.SourceNode, RecipientNode: s.NodeID,
		RecipientFingerprint: s.Fingerprint, RecoveryFingerprint: recoveryFP, OldTicketHash: old.TicketHash,
		OldDecisionSignature: old.Signature, Decision: d, PolicyEpoch: 2, SourceRecoveryFingerprint: h("1"),
		WorkspaceRecoveryFingerprint: h("2"), WorkspaceRecoveryEnvelopeSHA256: h("3"),
		WorkspaceRecoveryKeyID: "rb-data-" + h("4"), RestoreExpiresAt: now.Add(4*time.Hour - time.Minute).UnixMilli(),
		IssuedAt: now.UnixMilli(), ExpiresAt: now.Add(30 * time.Minute).UnixMilli()}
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
	if e = os.WriteFile(filepath.Join(state, joinSuccessorFile), []byte("bad"), 0600); e != nil {
		t.Fatal(e)
	}
	if x, e := readRetainedJoinSuccessor(s, trust, &signer.PublicKey); e == nil || x != nil {
		t.Fatal("corrupt selector fell back")
	}
}
