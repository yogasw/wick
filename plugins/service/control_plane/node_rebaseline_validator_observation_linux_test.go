package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
)

func TestAwaitingValidatorReportKeepsMinutePollPastFastWindow(t *testing.T) {
	dir := t.TempDir()
	child, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer child.Close()
	marker := filepath.Join(dir, rebaselineSourceCompletedFile)
	if err := os.WriteFile(marker, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-rebaselineActivationFastWindow - time.Hour)
	if err := os.Chtimes(marker, old, old); err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{"activation_awaiting_validator_report", "activation_validation_preparing", "activation_pending"} {
		refused := &nodeclient.RebaselineSourceRefused{Reason: "rebaseline_denied:" + code}
		e := rebaselineAwaitingActivation(child, "op", time.Now(), refused)
		if !rebaselinePollSoon(e) || !strings.Contains(e.Error(), code) {
			t.Fatalf("%s must keep the 1-minute poll and name the refusal: %v", code, e)
		}
	}
	timedOut := fmt.Errorf("activation read: %w", context.DeadlineExceeded)
	if e := rebaselineAwaitingActivation(child, "op", time.Now(), timedOut); !rebaselinePollSoon(e) || !strings.Contains(e.Error(), "activation_read_timeout") {
		t.Fatalf("a timed-out activation read may have raced a commit and must poll every minute: %v", e)
	}
	other := &nodeclient.RebaselineSourceRefused{Reason: "rebaseline_denied:activation_owner_wait"}
	if e := rebaselineAwaitingActivation(child, "op", time.Now(), other); rebaselinePollSoon(e) {
		t.Fatalf("an unrelated refusal past the window must stay slow: %v", e)
	}
	if e := rebaselineAwaitingActivation(child, "op", time.Now(), errors.New("transport")); rebaselinePollSoon(e) {
		t.Fatalf("an unnamed error past the window must stay slow: %v", e)
	}
}

func TestRebaselineValidatorDelayNeverIdles(t *testing.T) {
	cases := []struct {
		status string
		err    error
		want   time.Duration
	}{
		{"Detached validation download · 24/100 verified chunks · 1/2 bytes", nil, rebaselineValidatorProgressDelay},
		{"Waiting for exact staged manifest", errors.New("rebaseline_validator_failed: x"), time.Minute},
		{"Waiting for protected device", errors.New("rebaseline_validator_device_lock: busy"), time.Minute},
		{"Waiting for exact staged validation permit", nil, time.Minute},
		{"Waiting for exact staged manifest", &nodeclient.GateRateLimit{RetryAfter: 3 * time.Minute}, 3 * time.Minute},
	}
	for _, c := range cases {
		if got := rebaselineValidatorDelay(c.status, c.err); got != c.want {
			t.Fatalf("%q/%v: delay %v, want %v", c.status, c.err, got, c.want)
		}
		if waitingControlPlaneDelay(c.status) == idleControlPlaneDelay && rebaselineValidatorDelay(c.status, c.err) >= idleControlPlaneDelay {
			t.Fatalf("%q fell back to the idle cadence", c.status)
		}
	}
}

func TestRebaselinePermitMismatchNamesTheField(t *testing.T) {
	h := func(c string) string { return strings.Repeat(c, 64) }
	trust := r2JoinTrust{Workspace: "lab", Graph: h("a"), Node: "node-a", RecoveryFingerprint: h("b")}
	p := nodeclient.SignedRebaselineValidationPermit{Body: nodeclient.RebaselineValidationBody{Workspace: "lab", GraphID: h("a"), SourceNode: "node-a",
		Validator: nodeclient.RebaselineValidator{NodeID: "node-a", ProofFingerprint: "proof", RecoveryFingerprint: h("c"), Mode: nodeclient.SameNodeValidatorMode},
		ExpiresAt: time.Now().Add(time.Hour).Unix()}}
	if got := rebaselinePermitMismatch(p, nil, trust, "proof", time.Now()); got != "permit_signer_pin_missing" {
		t.Fatalf("nil pin: %q", got)
	}
	pin := testP256Public(t)
	if got := rebaselinePermitMismatch(p, pin, trust, "proof", time.Now()); !strings.HasPrefix(got, "permit_recovery_fingerprint_mismatch") {
		t.Fatalf("recovery: %q", got)
	}
	p.Body.Validator.RecoveryFingerprint = h("b")
	if got := rebaselinePermitMismatch(p, pin, trust, "other", time.Now()); !strings.HasPrefix(got, "permit_proof_fingerprint_mismatch") {
		t.Fatalf("proof: %q", got)
	}
	if got := rebaselinePermitMismatch(p, pin, trust, "proof", time.Now()); !strings.HasPrefix(got, "permit_signature_or_shape_invalid") {
		t.Fatalf("all pins equal: %q", got)
	}
}

func TestRebaselineValidatorObservationInStatus(t *testing.T) {
	c, out := testRebaselineCLI(t)
	if err := os.MkdirAll(c.state, 0o700); err != nil {
		t.Fatal(err)
	}
	if e := c.status(nil); e != nil || !strings.Contains(out.String(), "validator: no observation yet") {
		t.Fatalf("no validator record: %v\n%s", e, out)
	}
	op := strings.Repeat("d", 64)
	reason := errors.New("rebaseline_validator_permit_rejected: permit_recovery_fingerprint_mismatch: permit x, validation trust y")
	recordRebaselineValidator(c.state, op, "Independent staged validation permit rejected", reason, time.Now().Add(time.Minute))
	obs, err := readRebaselineValidatorObservation(c.state)
	if err != nil || obs.OperationID != op || obs.Reason != reason.Error() || obs.NextAttemptAt == 0 {
		t.Fatalf("observation %+v %v", obs, err)
	}
	out.Reset()
	if e := c.status(nil); e != nil {
		t.Fatal(e)
	}
	for _, want := range []string{`status "Independent staged validation permit rejected"`, "  reason: rebaseline_validator_permit_rejected: permit_recovery_fingerprint_mismatch", "rebaseline_validator_permit_rejected"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	recordRebaselineValidator(c.state, op, "Waiting for exact staged validation permit", nil, time.Now().Add(time.Minute))
	if obs, _ = readRebaselineValidatorObservation(c.state); !strings.HasPrefix(obs.Reason, "rebaseline_validator_no_permit") {
		t.Fatalf("nil-permit tick must keep a named reason: %+v", obs)
	}
}

func testP256Public(t *testing.T) *ecdsa.PublicKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return &k.PublicKey
}
