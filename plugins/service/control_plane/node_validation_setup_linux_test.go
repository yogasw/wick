//go:build linux && !android

package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTestP256DER(t *testing.T, path string) {
	t.Helper()
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, e := x509.MarshalPKIXPublicKey(&k.PublicKey)
	if e != nil || os.WriteFile(path, der, 0o600) != nil {
		t.Fatal("pin", e)
	}
}

func testValidationCLI(t *testing.T) (*rebaselineCLI, *strings.Builder, *validationSource, string) {
	t.Helper()
	t.Setenv("WICK_REPLICA_TRUST_FILE", "")
	t.Setenv("WICK_VALIDATION_TRUST_FILE", "")
	c, _ := testRebaselineCLI(t)
	out := &strings.Builder{}
	c.out = out
	a := sampleAnchor(c)
	testAnchor(t, c, a)
	pins := filepath.Join(filepath.Dir(c.anchorPath), "pins")
	os.MkdirAll(pins, 0o700)
	writeTestP256DER(t, filepath.Join(pins, "join.der"))
	writeTestP256DER(t, filepath.Join(pins, "receipt.der"))
	src := &validationSource{Workspace: a.Workspace, Node: a.SourceNode, Graph: a.GraphID, SourceRecoveryFingerprint: strings.Repeat("d", 64), ReceiptPublicPath: filepath.Join(pins, "receipt.der")}
	c.source = func() (validationSource, error) { return *src, nil }
	return c, out, src, filepath.Join(pins, "join.der")
}

func lastLine(s string) string {
	l := strings.Split(strings.TrimSpace(s), "\n")
	return l[len(l)-1]
}

func TestValidationSetupWritesLoadableTrustAndGatePublic(t *testing.T) {
	c, out, src, join := testValidationCLI(t)
	custody := filepath.Join(c.home, ".config", "wick-control-plane", sameNodeValidationDir)
	if e := c.validationSetup([]string{"-join-pin", join, "-dry-run"}); e != nil || !strings.Contains(out.String(), "would generate") {
		t.Fatalf("dry-run: %v %s", e, out)
	}
	if _, e := os.Lstat(custody); !os.IsNotExist(e) {
		t.Fatal("dry-run created the custody dir")
	}
	out.Reset()
	if e := c.validationSetup([]string{"-join-pin", join}); e != nil {
		t.Fatal(e)
	}
	line := lastLine(out.String())
	value, ok := strings.CutPrefix(line, "REBASELINE_SAME_NODE_RECOVERY_PUBLIC=")
	pub, e := base64.RawURLEncoding.DecodeString(value)
	// Gate parseRecoveryPublic: 1622 base64url chars, no padding, 1216 bytes.
	if !ok || e != nil || len(value) != 1622 || len(pub) != 1216 || base64.RawURLEncoding.EncodeToString(pub) != value {
		t.Fatalf("Gate value not in the expected encoding: %q", line)
	}
	tr, pin, e := readSameNodeValidationTrustAt(c.home)
	if e != nil || pin == nil || !tr.SameNodeValidationOnly || tr.Node != src.Node || tr.Workspace != src.Workspace || tr.Graph != src.Graph ||
		tr.RecoveryFingerprint != provisioningHash(pub) || tr.PermitDirectory != custody {
		t.Fatalf("trust not loadable: %+v %v", tr, e)
	}
	if _, e = r2JoinRecovery(tr); e != nil {
		t.Fatal("validator cannot open the key", e)
	}
	if st, _ := os.Stat(tr.RecoveryPrivatePath); st.Mode().Perm() != 0o600 {
		t.Fatalf("key mode %v", st.Mode())
	}
	if st, _ := os.Stat(custody); st.Mode().Perm() != 0o700 {
		t.Fatalf("custody mode %v", st.Mode())
	}
	if tr.RecoveryFingerprint == src.SourceRecoveryFingerprint || tr.RecoveryFingerprint == sampleAnchor(c).WorkspaceRecoveryFingerprint {
		t.Fatal("validation key equals an existing recovery key")
	}
	out.Reset()
	if e = c.validationSetup([]string{"-join-pin", join}); e != nil || lastLine(out.String()) != line {
		t.Fatalf("rerun not idempotent: %v", e)
	}
	// The signer refuses a validation key equal to the source recovery key.
	src.SourceRecoveryFingerprint = tr.RecoveryFingerprint
	if e = c.validationSetup([]string{"-join-pin", join}); e == nil || !strings.HasPrefix(e.Error(), "validation_setup_key_matches_source_recovery") {
		t.Fatal("source-equal validation key accepted", e)
	}
}

func TestValidationSetupRefusesWithReason(t *testing.T) {
	c, _, src, join := testValidationCLI(t)
	expect := func(args []string, code string) {
		t.Helper()
		if e := c.validationSetup(args); e == nil || !strings.HasPrefix(e.Error(), code) {
			t.Fatalf("%v: want %s, got %v", args, code, e)
		}
	}
	expect(nil, "usage")
	c.isRoot = func() bool { return false }
	expect([]string{"-join-pin", join}, "validation_setup_requires_root")
	c.isRoot = func() bool { return true }
	expect([]string{"-join-pin", src.ReceiptPublicPath + ".missing"}, "validation_setup_join_pin_invalid")
	os.WriteFile(join+".bad", []byte("not der"), 0o600)
	expect([]string{"-join-pin", join + ".bad"}, "validation_setup_join_pin_invalid")
	expect([]string{"-join-pin", join, "-receipt-pin", join + ".bad"}, "validation_setup_receipt_pin_invalid")
	src.Node = "source-b"
	expect([]string{"-join-pin", join}, "validation_setup_anchor_scope_mismatch")
	src.Node = "source-a"
	// A non-validation file at the validation path is never replaced.
	trustPath := defaultValidationTrustFile(c.home)
	os.MkdirAll(filepath.Dir(trustPath), 0o700)
	other, _ := json.Marshal(r2JoinTrust{Workspace: "lab", Node: "source-a", PermitDirectory: "/x"})
	os.WriteFile(trustPath, other, 0o600)
	expect([]string{"-join-pin", join}, "validation_setup_trust_conflict")
	os.Remove(trustPath)
	// The validation path may never be the Join trust path.
	t.Setenv("WICK_VALIDATION_TRUST_FILE", defaultReplicaTrustFile(c.home))
	expect([]string{"-join-pin", join}, "validation_setup_trust_path_conflict")
	t.Setenv("WICK_VALIDATION_TRUST_FILE", "relative.json")
	expect([]string{"-join-pin", join}, "validation_setup_trust_path_invalid")
	t.Setenv("WICK_VALIDATION_TRUST_FILE", "")
	os.Remove(c.anchorPath)
	expect([]string{"-join-pin", join}, "validation_setup_anchor_unavailable")
}

// A source that already holds a Join trust (its Join-source role) provisions
// same-node validation in its own file and leaves the Join trust untouched.
func TestValidationSetupKeepsSourceJoinTrust(t *testing.T) {
	c, out, _, join := testValidationCLI(t)
	joinPath := defaultReplicaTrustFile(c.home)
	os.MkdirAll(filepath.Dir(joinPath), 0o700)
	joinRaw, _ := json.Marshal(r2JoinTrust{Workspace: "lab", Node: "source-a", PermitDirectory: filepath.Join(c.home, "source-join-x")})
	if e := os.WriteFile(joinPath, joinRaw, 0o600); e != nil {
		t.Fatal(e)
	}
	if e := c.validationSetup([]string{"-join-pin", join}); e != nil {
		t.Fatal("setup refused next to a Join trust:", e)
	}
	if got, _ := os.ReadFile(joinPath); string(got) != string(joinRaw) {
		t.Fatal("Join trust was modified")
	}
	if !strings.Contains(out.String(), "Validation trust: "+defaultValidationTrustFile(c.home)) {
		t.Fatalf("output does not name the validation trust:\n%s", out)
	}
	if next := out.String(); !strings.Contains(next, "No Wick Admin step") || !strings.Contains(next, defaultR2ScratchPath(c.home)) || strings.Contains(next, "set join_r2_restore_runtime=true") {
		t.Fatalf("Next: line still asks for manual R2 settings or omits the default scratch:\n%s", next)
	}
	if tr, _, e := readSameNodeValidationTrustAt(c.home); e != nil || !tr.SameNodeValidationOnly {
		t.Fatal("validation trust not loadable", e)
	}
	// The validator tick picks the validation trust over the Join trust.
	t.Setenv("HOME", c.home)
	if tr, _, e := readRebaselineValidatorTrust(); e != nil || !tr.SameNodeValidationOnly {
		t.Fatalf("validator did not pick the validation trust: %+v %v", tr, e)
	}
	// A Join trust copied to the validation path is rejected with a reason.
	os.WriteFile(defaultValidationTrustFile(c.home), joinRaw, 0o600)
	if _, _, e := readSameNodeValidationTrustAt(c.home); e == nil || !strings.HasPrefix(e.Error(), "same_node_validation_trust_invalid") {
		t.Fatal("Join trust accepted as validation trust", e)
	}
	if _, _, e := readRebaselineValidatorTrust(); e == nil || !strings.HasPrefix(e.Error(), "same_node_validation_trust_invalid") {
		t.Fatal("validator fell back past an invalid validation trust", e)
	}
	// Without a validation trust the validator uses the Join trust (recipient / legacy).
	os.Remove(defaultValidationTrustFile(c.home))
	if sameNodeValidationTrustPresent(c.home) {
		t.Fatal("validation trust reported present after removal")
	}
	if _, _, e := readRebaselineValidatorTrust(); e == nil || strings.HasPrefix(e.Error(), "same_node_validation_trust_invalid") {
		t.Fatal("fallback did not go through the Join trust loader", e)
	}
}
