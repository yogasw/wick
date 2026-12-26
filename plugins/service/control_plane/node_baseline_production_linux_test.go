//go:build linux && !android

package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hpke"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshot"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
	"golang.org/x/sys/unix"
)

func TestProductionBaselineProtectedTrustAndSourceIdentity(t *testing.T) {
	root := t.TempDir()
	dir := func(n string) string {
		p := filepath.Join(root, n)
		if err := os.Mkdir(p, 0700); err != nil {
			t.Fatal(err)
		}
		return p
	}
	state, sourceDir, spool, scratch, recoveryDir := dir("state"), dir("source"), dir("spool"), dir("scratch"), dir("key-store")
	write := func(path string, body []byte) {
		if err := os.WriteFile(path, body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	credential := filepath.Join(root, "credential")
	write(credential, make([]byte, 32))
	source := filepath.Join(sourceDir, "synthetic.sqlite")
	write(source, make([]byte, 256))
	var st unix.Stat_t
	if err := unix.Lstat(source, &st); err != nil {
		t.Fatal(err)
	}
	owner, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ownerFP, err := nodeclient.Fingerprint(&owner.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	receiptFP, err := nodeclient.Fingerprint(&receipt.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	ownerDER, err := x509.MarshalPKIXPublicKey(&owner.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	receiptDER, err := x509.MarshalPKIXPublicKey(&receipt.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(state, baselineOwnerPublicFile), ownerDER)
	receiptPath := filepath.Join(state, "receipt-public.der")
	write(receiptPath, receiptDER)
	recovery, err := hpke.MLKEM768X25519().GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	recoveryFP := sha256.Sum256(recovery.PublicKey().Bytes())
	recoveryRaw, err := recovery.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	defer clear(recoveryRaw)
	recoveryPath := filepath.Join(recoveryDir, "recovery-private.bin")
	write(recoveryPath, recoveryRaw)
	graph := strings.Repeat("a", 64)
	now := time.Now().Unix()
	tr := baselineProductionTrust{Format: baselineTrustFormat, Workspace: "lab", NodeID: "node", OwnerFingerprint: ownerFP, GraphID: graph, ReceiptFingerprint: receiptFP, ReceiptPublicPath: receiptPath, RecoveryFingerprint: hex.EncodeToString(recoveryFP[:]), RecoveryPrivatePath: recoveryPath, IssuedAt: now - 1, ExpiresAt: now + 600, RequestIntervalMillis: 4000}
	seal := func(domain string, v any) (json.RawMessage, []byte) {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256(append([]byte(domain), b...))
		sig, err := ecdsa.SignASN1(rand.Reader, owner, digest[:])
		if err != nil {
			t.Fatal(err)
		}
		return b, sig
	}
	raw, sig := seal(baselineTrustDomain, tr)
	b, err := json.Marshal(signedBaselineProductionTrust{Trust: raw, Signature: sig})
	if err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(state, baselineTrustFile), b)
	o := nodeOptions{state: state, credential: credential}
	p := nodeBaselinePolicy{Format: nodeBaselinePolicyVersion, Workspace: "lab", NodeID: "node", Revision: "fixture", IssuedAt: now - 1, ExpiresAt: now + 600, AllowBackup: true, AllowRestore: true, WrappedKeyRef: "fixture", RecoveryFingerprint: tr.RecoveryFingerprint, ReceiptFingerprint: receiptFP, GraphID: graph, RemotePolicyEpoch: 1, EnvelopeSHA256: strings.Repeat("b", 64), SourceDevice: st.Dev, SourceInode: st.Ino, SourceUID: st.Uid, TransportEndpoint: "https://fixture.example/v1/chunks", Capture: snapshot.FullBaselineRequest{Source: source, Scratch: scratch, SpoolPath: filepath.Join(spool, "fixture.spool"), Scope: snapshotstream.Scope{Workspace: "lab", Sender: "node", Receiver: "node", Dataset: "all", SnapshotID: "fixture", KeyID: "key"}, Generation: 1, KeyEpoch: 1, GraphID: graph, PolicyEpoch: 1, MaxPlainBytes: 8 << 20, ExpectedSchema: strings.Repeat("c", 64), ScratchQuotaBytes: 16 << 20, SpoolQuotaBytes: 10 << 20}}
	signPolicy := func(p nodeBaselinePolicy) {
		raw, sig := seal(nodeBaselinePolicyDomain, p)
		b, err := json.Marshal(signedNodeBaselinePolicy{Policy: raw, Signature: sig})
		if err != nil {
			t.Fatal(err)
		}
		write(filepath.Join(state, nodeBaselinePolicyFile), b)
	}
	signPolicy(p)
	deps := baselineProductionDependencies{OwnerFingerprint: ownerFP, GraphID: graph}
	if _, err := newProductionBaselineBindings(o, "backup-baseline", deps); err == nil {
		t.Fatal("missing core/recovery dependencies accepted")
	}
	deps.VerifyRecoveryStorage = func(context.Context, nodeBaselinePolicy, string) error { return nil }

	bindings, err := newProductionBaselineBindings(o, "backup-baseline", deps)
	if err != nil || !bindings.complete() {
		t.Fatalf("binding seam: %v", err)
	}
	if _, err := bindings.PolicyAuthority(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	got, key, err := loadBaselineTrust(o, deps)
	if err != nil || got != tr || !key.Equal(&owner.PublicKey) {
		t.Fatalf("protected trust: %v", err)
	}
	if err := readCurrentProductionPolicy(o, key, p); err != nil {
		t.Fatal(err)
	}
	if !productionPolicyTrustMatches(o, tr, p, "backup") {
		t.Fatal("valid trust rejected")
	}
	changed := p
	changed.RemotePolicyEpoch = 0
	if productionPolicyTrustMatches(o, tr, changed, "backup") {
		t.Fatal("missing epoch accepted")
	}
	changed = p
	changed.GraphID = strings.Repeat("d", 64)
	if productionPolicyTrustMatches(o, tr, changed, "backup") {
		t.Fatal("different graph accepted")
	}
	changed = p
	changed.Revision = "replacement"
	signPolicy(changed)
	if err := readCurrentProductionPolicy(o, key, p); err == nil {
		t.Fatal("old local revision accepted")
	}
	signPolicy(p)
	altered := deps
	altered.OwnerFingerprint = receiptFP
	if _, _, err := loadBaselineTrust(o, altered); err == nil {
		t.Fatal("wrong pinned owner accepted")
	}
	if err := exactProductionSource(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(source, source+".old"); err != nil {
		t.Fatal(err)
	}
	write(source, make([]byte, 256))
	if err := exactProductionSource(p); err == nil {
		t.Fatal("replaced inode accepted")
	}
	if err := productionScratch(p, true); err == nil {
		t.Fatal("non-dedicated tmpfs accepted")
	}
	if _, err := productionRecoveryKey(t.Context(), tr, p, deps); err == nil {
		t.Fatal("recovery on source filesystem accepted")
	}
	// Test isolated helper with a distinct pinned synthetic source device;
	// actual capture still requires exact source identity and real core lease.
	other := p
	other.SourceDevice++
	if _, err := productionRecoveryKey(t.Context(), tr, other, deps); err != nil {
		t.Fatalf("protected key helper: %v", err)
	}
	tr.RecoveryFingerprint = strings.Repeat("d", 64)
	if _, err := productionRecoveryKey(t.Context(), tr, other, deps); err == nil {
		t.Fatal("wrong recovery fingerprint accepted")
	}
}
func TestProductionRequestPacerCancellation(t *testing.T) {
	p := &productionRequestPacer{}
	if err := p.wait(t.Context(), time.Second); err == nil {
		t.Fatal("unsafe rate accepted")
	}
	if err := p.wait(t.Context(), 4*time.Second); err != nil {
		t.Fatal(err)
	}
	last := p.last
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if err := p.wait(ctx, 4*time.Second); err == nil || !p.last.Equal(last) {
		t.Fatal("cancelled pace allocated request")
	}
}

func TestProductionScratchBudgetDoesNotReserveTwice(t *testing.T) {
	const block = 4096
	capture := snapshot.FullBaselineRequest{MaxPlainBytes: 256 << 20, ScratchQuotaBytes: 320 << 20}
	fs := unix.Statfs_t{Bsize: block, Blocks: (320 << 20) / block, Bavail: (320 << 20) / block}
	if err := productionScratchBudget(capture, fs, true); err != nil {
		t.Fatal("empty dedicated mount rejected", err)
	}
	// The 159 MiB snapshot must not invalidate its own lifecycle fence.
	fs.Bavail -= (159 << 20) / block
	if err := productionScratchBudget(capture, fs, false); err != nil {
		t.Fatal("capture invalidated its own fence", err)
	}
	if err := productionScratchBudget(capture, fs, true); err == nil {
		t.Fatal("insufficient space accepted for a new capture")
	}
	fs.Blocks++
	if err := productionScratchBudget(capture, fs, false); err == nil {
		t.Fatal("oversized mount accepted during capture")
	}
	fs.Blocks = (200 << 20) / block
	if err := productionScratchBudget(capture, fs, false); err == nil {
		t.Fatal("undersized mount accepted during capture")
	}
}

func TestProductionRequestPacerChargesRangeMembers(t *testing.T) {
	p := &productionRequestPacer{last: time.Now().Add(-8 * time.Second)}
	last := p.last
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if err := p.waitWeighted(ctx, 4*time.Second, 4); err == nil || !p.last.Equal(last) {
		t.Fatal("range bypassed per-member pacing")
	}
	if err := p.waitWeighted(t.Context(), 4*time.Second, 5); err == nil {
		t.Fatal("oversized pacing weight accepted")
	}
}
