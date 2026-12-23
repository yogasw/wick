//go:build linux && !android

package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshot"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBaselineProvisioningExactIndependentPins(t *testing.T) {
	root := t.TempDir()
	dir := func(n string) string {
		p := filepath.Join(root, n)
		if err := os.Mkdir(p, 0700); err != nil {
			t.Fatal(err)
		}
		return p
	}
	state, sourceDir, scratch, spool, recoveryDir := dir("state"), dir("source"), dir("scratch"), dir("spool"), dir("offline-custody")
	o := nodeOptions{state: state, credential: filepath.Join(root, "credential")}
	makeKey := func() (*ecdsa.PrivateKey, []byte, string) {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		der, err := x509.MarshalPKIXPublicKey(&k.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		fp, err := nodeclient.Fingerprint(&k.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		return k, der, fp
	}
	owner, ownerDER, ownerFP := makeKey()
	custody, custodyDER, custodyFP := makeKey()
	_, _, receiptFP := makeKey()
	graph, recovery := strings.Repeat("a", 64), strings.Repeat("b", 64)
	a := baselineRootAnchor{Format: productionAnchorFormat, Workspace: "lab", NodeID: "node", MachineOrigin: "https://fixture.example", State: o.state, Credential: o.credential, OwnerFingerprint: ownerFP, GraphID: graph, CustodySignerFingerprint: custodyFP}
	now := time.Now().Unix()
	tr := baselineProductionTrust{Format: baselineTrustFormat, Workspace: a.Workspace, NodeID: a.NodeID, OwnerFingerprint: ownerFP, GraphID: graph, ReceiptFingerprint: receiptFP, ReceiptPublicPath: filepath.Join(state, "receipt.der"), RecoveryFingerprint: recovery, RecoveryPrivatePath: filepath.Join(recoveryDir, "offline.key"), IssuedAt: now - 1, ExpiresAt: now + 1200, RequestIntervalMillis: 4000}
	p := nodeBaselinePolicy{Format: nodeBaselinePolicyVersion, Workspace: a.Workspace, NodeID: a.NodeID, Revision: "fixture", IssuedAt: now - 1, ExpiresAt: now + 600, AllowBackup: true, Capture: snapshot.FullBaselineRequest{Source: filepath.Join(sourceDir, "synthetic.sqlite"), Scratch: scratch, SpoolPath: filepath.Join(spool, "cipher.spool"), Scope: snapshotstream.Scope{Workspace: a.Workspace, Sender: a.NodeID, Receiver: a.NodeID, Dataset: "all", SnapshotID: "first", KeyID: "fixture"}, Generation: 1, KeyEpoch: 1, GraphID: graph, PolicyEpoch: 1, ExpectedSchema: strings.Repeat("c", 64), MaxPlainBytes: 8 << 20, ScratchQuotaBytes: 16 << 20, SpoolQuotaBytes: 10 << 20}, WrappedKeyRef: "fixture", RecoveryFingerprint: recovery, ReceiptFingerprint: receiptFP, TransportEndpoint: a.MachineOrigin + "/v1/chunks", GraphID: graph, RemotePolicyEpoch: 1, EnvelopeSHA256: strings.Repeat("d", 64), SourceDevice: 1, SourceInode: 2}
	seal := func(k *ecdsa.PrivateKey, domain string, v any) (json.RawMessage, []byte) {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		h := sha256.Sum256(append([]byte(domain), raw...))
		sig, err := ecdsa.SignASN1(rand.Reader, k, h[:])
		if err != nil {
			t.Fatal(err)
		}
		return raw, sig
	}
	mustJSON := func(v any) json.RawMessage {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	tRaw, tSig := seal(owner, baselineTrustDomain, tr)
	pRaw, pSig := seal(owner, nodeBaselinePolicyDomain, p)
	c := baselineRecoveryCustody{Format: productionCustodyFormat, Workspace: a.Workspace, NodeID: a.NodeID, GraphID: graph, RecoveryFingerprint: recovery, RecoveryPrivatePath: tr.RecoveryPrivatePath, Mode: "temporary-offline-custody", OfflineCustodyRef: "offline-fix", SyntheticRecoveryProofSHA256: strings.Repeat("e", 64), CoreCustodyRef: "core-fix", CoreRecoveryProofSHA256: strings.Repeat("f", 64), TrustSHA256: provisioningHash(tRaw), PolicySHA256: provisioningHash(pRaw), IssuedAt: now - 1, ExpiresAt: now + 500}
	cRaw, cSig := seal(custody, productionCustodyDomain, c)
	bundle := baselineProvisioningBundle{Format: productionBundleFormat, OwnerPublicDER: ownerDER, CustodyPublicDER: custodyDER, Trust: mustJSON(signedBaselineProductionTrust{Trust: tRaw, Signature: tSig}), Policy: mustJSON(signedNodeBaselinePolicy{Policy: pRaw, Signature: pSig}), Custody: mustJSON(signedBaselineRecoveryCustody{Custody: cRaw, Signature: cSig})}
	raw := mustJSON(bundle)
	if _, err := verifyBaselineProvisioning(o, a, raw); err != nil {
		t.Fatalf("synthetic verified bundle: %v", err)
	}
	fakeRaw, fakeSig := seal(owner, productionCustodyDomain, c)
	fake := bundle
	fake.Custody = mustJSON(signedBaselineRecoveryCustody{Custody: fakeRaw, Signature: fakeSig})
	if _, err := verifyBaselineProvisioning(o, a, mustJSON(fake)); err == nil {
		t.Fatal("owner policy signer impersonated custody signer")
	}
	changed := p
	changed.Revision = "other"
	r, sig := seal(owner, nodeBaselinePolicyDomain, changed)
	fake = bundle
	fake.Policy = mustJSON(signedNodeBaselinePolicy{Policy: r, Signature: sig})
	if _, err := verifyBaselineProvisioning(o, a, mustJSON(fake)); err == nil {
		t.Fatal("custody evidence replayed across policy revision")
	}
	wrong := a
	wrong.GraphID = strings.Repeat("0", 64)
	if _, err := verifyBaselineProvisioning(o, wrong, raw); err == nil {
		t.Fatal("unapproved graph admitted")
	}
	wrong = a
	wrong.CustodySignerFingerprint = wrong.OwnerFingerprint
	if _, err := verifyBaselineProvisioning(o, wrong, raw); err == nil {
		t.Fatal("self-custody anchor accepted")
	}
	f, err := os.Open(state)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := nodePublish(f, productionBundleFile, raw); err != nil {
		t.Fatal(err)
	}
	if err := nodePublish(f, productionBundleFile, mustJSON(fake)); err == nil {
		t.Fatal("one-time install overwritten")
	}
}
