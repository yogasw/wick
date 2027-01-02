//go:build linux && !android

package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshot"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
)

// provisioningFixture is a synthetic, authentically signed root bundle whose
// trust/policy/custody windows are all [issued, expires].
type provisioningFixture struct {
	o      nodeOptions
	anchor baselineRootAnchor
	owner  *ecdsa.PrivateKey
	// mutate, when set, edits the policy after it is signed (tampering).
	raw func(mutatePolicy func(*nodeBaselinePolicy), badCustodySig bool) []byte
	exp int64
}

func newProvisioningFixture(t *testing.T, issued, expires int64) provisioningFixture {
	t.Helper()
	root := t.TempDir()
	dir := func(n string) string {
		p := filepath.Join(root, n)
		if err := os.Mkdir(p, 0o700); err != nil {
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
	tr := baselineProductionTrust{Format: baselineTrustFormat, Workspace: a.Workspace, NodeID: a.NodeID, OwnerFingerprint: ownerFP, GraphID: graph, ReceiptFingerprint: receiptFP, ReceiptPublicPath: filepath.Join(state, "receipt.der"), RecoveryFingerprint: recovery, RecoveryPrivatePath: filepath.Join(recoveryDir, "offline.key"), IssuedAt: issued, ExpiresAt: expires, RequestIntervalMillis: 4000}
	p := nodeBaselinePolicy{Format: nodeBaselinePolicyVersion, Workspace: a.Workspace, NodeID: a.NodeID, Revision: "fixture", IssuedAt: issued, ExpiresAt: expires, AllowBackup: true, Capture: snapshot.FullBaselineRequest{Source: filepath.Join(sourceDir, "synthetic.sqlite"), Scratch: scratch, SpoolPath: filepath.Join(spool, "cipher.spool"), Scope: snapshotstream.Scope{Workspace: a.Workspace, Sender: a.NodeID, Receiver: a.NodeID, Dataset: "all", SnapshotID: "first", KeyID: "fixture"}, Generation: 1, KeyEpoch: 1, GraphID: graph, PolicyEpoch: 1, ExpectedSchema: strings.Repeat("c", 64), MaxPlainBytes: 8 << 20, ScratchQuotaBytes: 16 << 20, SpoolQuotaBytes: 10 << 20}, WrappedKeyRef: "fixture", RecoveryFingerprint: recovery, ReceiptFingerprint: receiptFP, TransportEndpoint: a.MachineOrigin + "/v1/chunks", GraphID: graph, RemotePolicyEpoch: 1, EnvelopeSHA256: strings.Repeat("d", 64), SourceDevice: 1, SourceInode: 2}
	mustJSON := func(v any) json.RawMessage {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	sign := func(k *ecdsa.PrivateKey, domain string, raw []byte) []byte {
		h := sha256.Sum256(append([]byte(domain), raw...))
		sig, err := ecdsa.SignASN1(rand.Reader, k, h[:])
		if err != nil {
			t.Fatal(err)
		}
		return sig
	}
	build := func(mutatePolicy func(*nodeBaselinePolicy), badCustodySig bool) []byte {
		tRaw := mustJSON(tr)
		pRaw := mustJSON(p)
		pSig := sign(owner, nodeBaselinePolicyDomain, pRaw)
		if mutatePolicy != nil {
			q := p
			mutatePolicy(&q)
			pRaw = mustJSON(q)
		}
		c := baselineRecoveryCustody{Format: productionCustodyFormat, Workspace: a.Workspace, NodeID: a.NodeID, GraphID: graph, RecoveryFingerprint: recovery, RecoveryPrivatePath: tr.RecoveryPrivatePath, Mode: baselineOfflineMode, OfflineCustodyRef: "offline-fix", SyntheticRecoveryProofSHA256: strings.Repeat("e", 64), CoreCustodyRef: "core-fix", CoreRecoveryProofSHA256: strings.Repeat("f", 64), TrustSHA256: provisioningHash(tRaw), PolicySHA256: provisioningHash(pRaw), IssuedAt: issued, ExpiresAt: expires}
		cRaw := mustJSON(c)
		cSig := sign(custody, productionCustodyDomain, cRaw)
		if badCustodySig {
			cSig = sign(owner, productionCustodyDomain, cRaw)
		}
		return mustJSON(baselineProvisioningBundle{Format: productionBundleFormat, OwnerPublicDER: ownerDER, CustodyPublicDER: custodyDER,
			Trust:   mustJSON(signedBaselineProductionTrust{Trust: tRaw, Signature: sign(owner, baselineTrustDomain, tRaw)}),
			Policy:  mustJSON(signedNodeBaselinePolicy{Policy: pRaw, Signature: pSig}),
			Custody: mustJSON(signedBaselineRecoveryCustody{Custody: cRaw, Signature: cSig})})
	}
	return provisioningFixture{o: o, anchor: a, owner: owner, raw: build, exp: expires}
}

func TestExpiredAuthenticBundleFactsOnly(t *testing.T) {
	now := time.Now().Unix()
	// Setup 48h ago with the usual 24h window: expired 24h ago.
	f := newProvisioningFixture(t, now-48*3600, now-24*3600)
	raw := f.raw(nil, false)

	_, err := verifyBaselineProvisioning(f.o, f.anchor, raw)
	if err == nil {
		t.Fatal("strict path accepted an expired bundle")
	}
	want := "expired at " + time.Unix(f.exp, 0).UTC().Format(time.RFC3339)
	if !errors.Is(err, errProductionProvisioning) || !errors.Is(err, errProvisioningExpired) || !strings.Contains(err.Error(), want) {
		t.Fatalf("strict error not a distinguishable expiry: %v", err)
	}
	if r := provisioningReason(err); !strings.HasPrefix(r, "trust expired at ") {
		t.Fatalf("reason %q", r)
	}

	v, err := verifyBaselineProvisioningFacts(f.o, f.anchor, raw)
	if err != nil {
		t.Fatalf("facts path rejected an authentic expired bundle: %v", err)
	}
	if v.trust.Workspace != "lab" || v.trust.NodeID != "node" || v.trust.GraphID != f.anchor.GraphID || v.trust.RecoveryFingerprint != strings.Repeat("b", 64) || v.expiresAt() != f.exp {
		t.Fatalf("facts mismatch: %+v", v.trust)
	}

	// The owner pair alone (used by setup/rebaseline) stays strict.
	var b baselineProvisioningBundle
	if !decodeCanonicalBaseline(raw, &b) {
		t.Fatal("decode")
	}
	if _, _, _, _, _, err := verifyBaselineOwnerPair(f.o, f.anchor, b.OwnerPublicDER, b.Trust, b.Policy); !errors.Is(err, errProvisioningExpired) {
		t.Fatalf("strict owner pair: %v", err)
	}
}

func TestFreshBundleAcceptedByBothPaths(t *testing.T) {
	now := time.Now().Unix()
	f := newProvisioningFixture(t, now-60, now+600)
	raw := f.raw(nil, false)
	if _, err := verifyBaselineProvisioning(f.o, f.anchor, raw); err != nil {
		t.Fatalf("strict: %v", err)
	}
	if _, err := verifyBaselineProvisioningFacts(f.o, f.anchor, raw); err != nil {
		t.Fatalf("facts: %v", err)
	}
	// Issued in the future: strict rejects (not as expiry).
	g := newProvisioningFixture(t, now+3600, now+7200)
	if _, err := verifyBaselineProvisioning(g.o, g.anchor, g.raw(nil, false)); err == nil || errors.Is(err, errProvisioningExpired) || !strings.Contains(err.Error(), "issued in the future") {
		t.Fatalf("future issued: %v", err)
	}
}

func TestTamperedBundleRejectedByBothPaths(t *testing.T) {
	now := time.Now().Unix()
	for _, tc := range []struct {
		name    string
		expired bool
	}{{"fresh", false}, {"expired", true}} {
		issued, expires := now-60, now+600
		if tc.expired {
			issued, expires = now-48*3600, now-24*3600
		}
		f := newProvisioningFixture(t, issued, expires)
		wrongAnchor := f.anchor
		wrongAnchor.GraphID = strings.Repeat("9", 64)
		wrongOwner := f.anchor
		_, _, other := func() (*ecdsa.PrivateKey, []byte, string) {
			k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			fp, _ := nodeclient.Fingerprint(&k.PublicKey)
			return k, nil, fp
		}()
		wrongOwner.OwnerFingerprint = other
		cases := []struct {
			what   string
			anchor baselineRootAnchor
			raw    []byte
			reason string
		}{
			{"policy edited after signing", f.anchor, f.raw(func(q *nodeBaselinePolicy) { q.AllowRestore = true }, false), "policy signature mismatch"},
			{"custody signed by the wrong key", f.anchor, f.raw(nil, true), "custody signature mismatch"},
			{"anchor graph differs", wrongAnchor, f.raw(nil, false), "anchor mismatch"},
			{"owner pin differs", wrongOwner, f.raw(nil, false), "owner public key does not match the anchor pin"},
			{"truncated", f.anchor, f.raw(nil, false)[:40], "bundle is not canonical"},
		}
		for _, c := range cases {
			for name, verify := range map[string]func(nodeOptions, baselineRootAnchor, []byte) (verifiedBaselineProvisioning, error){
				"strict": verifyBaselineProvisioning, "facts": verifyBaselineProvisioningFacts,
			} {
				_, err := verify(f.o, c.anchor, c.raw)
				if err == nil {
					t.Fatalf("%s/%s: %s accepted", tc.name, c.what, name)
				}
				if !errors.Is(err, errProductionProvisioning) || errors.Is(err, errProvisioningExpired) || !strings.Contains(err.Error(), c.reason) {
					t.Fatalf("%s/%s: %s error %v, want reason %q", tc.name, c.what, name, err, c.reason)
				}
			}
		}
	}
}

func TestRebaselineStatusShowsRootProvisioningExpiry(t *testing.T) {
	c, out := testRebaselineCLI(t)
	past := time.Now().Add(-24 * time.Hour).Unix()
	c.source = func() (validationSource, error) {
		return validationSource{Workspace: "lab", Node: "node", ProvisioningExpiresAt: past}, nil
	}
	if e := c.status(nil); e != nil {
		t.Fatal(e)
	}
	want := "root provisioning: expires " + time.Unix(past, 0).UTC().Format(time.RFC3339) + ", EXPIRED"
	if !strings.Contains(out.String(), want) || strings.Contains(out.String(), "blocking: root") {
		t.Fatalf("status output:\n%s", out)
	}
	out.Reset()
	future := time.Now().Add(time.Hour).Unix()
	c.source = func() (validationSource, error) { return validationSource{ProvisioningExpiresAt: future}, nil }
	if e := c.status(nil); e != nil || !strings.Contains(out.String(), ", valid\n") {
		t.Fatalf("valid status: %v\n%s", e, out)
	}
	out.Reset()
	c.source = func() (validationSource, error) {
		return validationSource{}, errors.New("validation_setup_source_unprovisioned: source provisioning bundle does not verify: custody signature mismatch (custody signer key)")
	}
	if e := c.status(nil); e != nil || !strings.Contains(out.String(), "root provisioning: unavailable (validation_setup_source_unprovisioned: source provisioning bundle does not verify: custody signature mismatch") {
		t.Fatalf("unavailable status: %v\n%s", e, out)
	}
}
