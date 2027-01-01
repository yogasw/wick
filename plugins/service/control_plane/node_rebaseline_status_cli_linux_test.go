//go:build linux && !android

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRebaselineStatusReportsLocalState(t *testing.T) {
	c, out, _, join := testValidationCLI(t)
	check := func(want ...string) {
		t.Helper()
		out.Reset()
		if e := c.status(nil); e != nil {
			t.Fatal(e)
		}
		for _, s := range want {
			if !strings.Contains(out.String(), s) {
				t.Fatalf("missing %q in:\n%s", s, out)
			}
		}
	}
	check("autoRebaseline=false", "preparation=none active=false attempts=0", "same-node validation: not configured", "physical-chain checkpoint: none", "blocking: none",
		"r2 restore runtime: on by default", "r2 scratch: "+defaultR2ScratchPath(c.home)+" not created yet")

	if e := c.auto([]string{"enable"}); e != nil {
		t.Fatal(e)
	}
	if e := c.validationSetup([]string{"-join-pin", join}); e != nil {
		t.Fatal(e)
	}
	op := strings.Repeat("e", 64)
	os.MkdirAll(filepath.Join(c.state, "rebaseline-"+op), 0o700)
	os.WriteFile(filepath.Join(c.state, "rebaseline-"+op, rebaselineSchemaSelectionFile), []byte("{}"), 0o600)
	prep, _ := json.Marshal(rebaselinePreparation{Format: rebaselinePreparationFormat, OperationID: op, ExpiresAt: time.Now().Add(time.Hour).Unix()})
	os.WriteFile(filepath.Join(c.state, rebaselinePreparationFile), prep, 0o600)
	os.MkdirAll(filepath.Join(c.state, "physical-chain"), 0o700)
	cp := filepath.Join(c.state, "physical-chain", "head.json")
	os.WriteFile(cp, []byte("{}"), 0o600)
	at := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	os.Chtimes(cp, at, at)
	check("autoRebaseline=true", "preparation=operation "+op, "attempts=1", "rebaseline-"+op+": "+rebaselineSchemaSelectionFile,
		"same-node validation: ready", "physical-chain checkpoint: 2026-12-31T10:00:00Z", "blocking: rebaseline_pending")

	prep, _ = json.Marshal(rebaselinePreparation{Format: rebaselinePreparationFormat, OperationID: op, ExpiresAt: time.Now().Add(-time.Minute).Unix()})
	os.WriteFile(filepath.Join(c.state, rebaselinePreparationFile), prep, 0o600)
	os.WriteFile(filepath.Join(c.state, rebaselineActiveFile), []byte("{}"), 0o600)
	check("active=true", "blocking: none")
	os.Remove(filepath.Join(c.state, rebaselineActiveFile))
	check("(expired)", "blocking: rebaseline_attempt_expired")

	// A Join trust (Join-source role) next to it changes nothing for validation.
	joinPath := defaultReplicaTrustFile(c.home)
	os.WriteFile(joinPath, []byte(`{"workspace":"lab"}`), 0o600)
	check("same-node validation: ready (trust "+defaultValidationTrustFile(c.home), "join trust: "+joinPath+" present")
	os.Remove(joinPath)

	tr, _, _ := readSameNodeValidationTrustAt(c.home)
	os.Remove(filepath.Join(tr.PermitDirectory, "join.der"))
	os.Remove(c.anchorPath)
	check("same_node_validation_trust_invalid", "anchor: ", "rebaseline_anchor_missing", "blocking: rebaseline_anchor_missing, rebaseline_attempt_expired, same_node_validation_trust_invalid")
	if e := c.status([]string{"extra"}); e == nil {
		t.Fatal("status accepted arguments")
	}
}
