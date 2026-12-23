//go:build linux && !android

package main

import (
	"github.com/yogasw/wick/internal/pqwrap"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSameNodeLocalCustodyModeDoesNotWeakenOffline(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "custody")
	a := baselineRootAnchor{CustodyMode: baselineLocalMode, LocalLossAccepted: true, LocalCustodyDir: dir, CorePQPublicFingerprint: strings.Repeat("a", 64), CorePQBundleSHA256: strings.Repeat("b", 64)}
	tr := baselineProductionTrust{CustodyMode: baselineLocalMode, LocalLossAccepted: true, RecoveryPrivatePath: filepath.Join(dir, localRecoveryPrivate)}
	p := nodeBaselinePolicy{CustodyMode: baselineLocalMode, LocalLossAccepted: true}
	c := baselineRecoveryCustody{Mode: baselineLocalMode, LocalLossAccepted: true, LocalCustodyRef: provisioningHash([]byte(dir)), CoreCustodyRef: "same-node-local-core", CorePQPublicFingerprint: a.CorePQPublicFingerprint, CorePQBundleSHA256: a.CorePQBundleSHA256}
	if !custodyEvidenceMatches(a, tr, p, c) {
		t.Fatal("explicit local consent denied")
	}
	bad := p
	bad.LocalLossAccepted = false
	if custodyEvidenceMatches(a, tr, bad, c) {
		t.Fatal("missing owner loss acceptance")
	}
	badc := c
	badc.OfflineCustodyRef = "fake-offline"
	if custodyEvidenceMatches(a, tr, p, badc) {
		t.Fatal("local claimed offline")
	}
	badc = c
	badc.CorePQBundleSHA256 = strings.Repeat("c", 64)
	if custodyEvidenceMatches(a, tr, p, badc) {
		t.Fatal("wrong core bundle")
	}
	if custodyEvidenceMatches(baselineRootAnchor{}, tr, p, c) {
		t.Fatal("implicit offline anchor admitted local")
	}
	if !custodyEvidenceMatches(baselineRootAnchor{}, baselineProductionTrust{}, nodeBaselinePolicy{}, baselineRecoveryCustody{Mode: baselineOfflineMode, OfflineCustodyRef: "existing-offline"}) {
		t.Fatal("existing offline mode regressed")
	}
}
func TestLocalCoreSyntheticProofExistingFiles(t *testing.T) {
	root := t.TempDir()
	pq := filepath.Join(root, "synthetic-pq")
	if _, err := pqwrap.Ensure(pq); err != nil {
		t.Fatal(err)
	}
	pub, err := os.ReadFile(filepath.Join(pq, "public.key"))
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := os.ReadFile(filepath.Join(pq, "bundle"))
	if err != nil {
		t.Fatal(err)
	}
	a := baselineRootAnchor{CustodyMode: baselineLocalMode, LocalLossAccepted: true, LocalCustodyDir: filepath.Join(root, "custody"), State: filepath.Join(root, "state"), Credential: filepath.Join(root, "credential"), CorePQPrivatePath: filepath.Join(pq, "private.key"), CorePQBundlePath: filepath.Join(pq, "bundle"), CorePQPublicFingerprint: provisioningHash(pub), CorePQBundleSHA256: provisioningHash(bundle)}
	digest, err := localCoreSyntheticProof(a)
	if err != nil || !recoveryFingerprint.MatchString(digest) {
		t.Fatalf("synthetic core proof: %v", err)
	}
	a.CorePQBundleSHA256 = strings.Repeat("0", 64)
	if _, err := localCoreSyntheticProof(a); err == nil {
		t.Fatal("wrong core bundle accepted")
	}
}
