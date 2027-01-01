//go:build linux && !android

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/sqlitepages"
)

func TestRebaselineRetryLimitedOnlyWhenAutoOff(t *testing.T) {
	for _, c := range []struct {
		depth int
		auto  bool
		want  bool
	}{{0, false, false}, {maxRebaselineRetryAttempts - 1, false, false}, {maxRebaselineRetryAttempts, false, true},
		{maxRebaselineRetryAttempts + 3, false, true}, {maxRebaselineRetryAttempts, true, false}, {maxRebaselineRetryAttempts + 20, true, false}} {
		if got := rebaselineRetryLimited(c.depth, c.auto); got != c.want {
			t.Fatalf("depth=%d auto=%v got %v want %v", c.depth, c.auto, got, c.want)
		}
	}
}

func TestAutoRebaselineSchemaTargetUsesVerifiedDriftOnly(t *testing.T) {
	old, next := strings.Repeat("a", 64), strings.Repeat("b", 64)
	drift := fmt.Errorf("capture: %w", &sqlitepages.VerifiedSchemaDriftError{TargetSHA256: next})
	if got := autoRebaselineSchemaTarget(old, drift); got != next {
		t.Fatalf("drift target = %q", got)
	}
	if got := autoRebaselineSchemaTarget(old, sqlitepages.ErrDeltaBudget); got != old {
		t.Fatalf("budget trigger must keep old schema, got %q", got)
	}
	if got := autoRebaselineSchemaTarget(old, &sqlitepages.VerifiedSchemaDriftError{TargetSHA256: "not-a-digest"}); got != old {
		t.Fatalf("malformed drift digest accepted: %q", got)
	}
	if got := autoRebaselineSchemaTarget(old, errors.New("other")); got != old {
		t.Fatalf("unrelated error changed target: %q", got)
	}
	// Still gated by the existing trigger check: drift target must match.
	if !rebaselineSchemaTriggerAllowed(old, autoRebaselineSchemaTarget(old, drift), drift) {
		t.Fatal("auto drift target must satisfy the existing trigger fence")
	}
}

func TestPreparedEnvelopesOmitSchemaUnlessAuto(t *testing.T) {
	var p rebaselinePreparedEnvelopes
	raw, e := json.Marshal(p)
	if e != nil || strings.Contains(string(raw), "targetSchemaSHA256") {
		t.Fatalf("manual candidate must keep its old wire form: %s %v", raw, e)
	}
	p.TargetSchemaSHA256 = strings.Repeat("c", 64)
	raw, e = json.Marshal(p)
	if e != nil || !strings.HasSuffix(string(raw), `,"targetSchemaSHA256":"`+p.TargetSchemaSHA256+`"}`) {
		t.Fatalf("auto candidate must append exact schema last: %s %v", raw, e)
	}
}

func TestRebaselineAutoConfiguredFailsClosed(t *testing.T) {
	old := rebaselineSourceAnchorPath
	t.Cleanup(func() { rebaselineSourceAnchorPath = old })
	dir := t.TempDir()
	path := filepath.Join(dir, "anchor.json")
	body, _ := json.Marshal(rebaselineSourceAnchor{Format: rebaselineSourceAnchorFormat, AutoRebaseline: true})
	if e := os.WriteFile(path, body, 0600); e != nil {
		t.Fatal(e)
	}
	rebaselineSourceAnchorPath = path
	// A non-root-owned (test temp) anchor is never trusted.
	if os.Geteuid() != 0 && rebaselineAutoConfigured() {
		t.Fatal("non-root anchor enabled automatic mode")
	}
	rebaselineSourceAnchorPath = filepath.Join(dir, "missing.json")
	if rebaselineAutoConfigured() {
		t.Fatal("missing anchor enabled automatic mode")
	}
}

func TestSameNodeValidatorModeMatchesNodeRelationExactly(t *testing.T) {
	for _, c := range []struct {
		mode, source, validator string
		want                    bool
	}{
		{nodeclient.DetachedValidatorMode, "src", "val", true},
		{nodeclient.DetachedValidatorMode, "src", "src", false},
		{nodeclient.SameNodeValidatorMode, "src", "src", true},
		{nodeclient.SameNodeValidatorMode, "src", "val", false},
		{"other", "src", "src", false},
	} {
		if got := nodeclient.ValidatorModeMatches(c.mode, c.source, c.validator); got != c.want {
			t.Fatalf("%+v got %v", c, got)
		}
	}
}

func TestSameNodeValidationTrustNeverImportsOrBootstraps(t *testing.T) {
	var trust r2JoinTrust
	raw, _ := json.Marshal(trust)
	if strings.Contains(string(raw), "sameNodeValidationOnly") {
		t.Fatalf("existing Join trust wire form changed: %s", raw)
	}
	if json.Unmarshal([]byte(`{"sameNodeValidationOnly":true}`), &trust) != nil || !trust.SameNodeValidationOnly {
		t.Fatal("validation-only flag not decoded")
	}
}

func TestCleanupSupersededRebaselineAttemptsKeepsActiveOnly(t *testing.T) {
	state := t.TempDir()
	active, old1, old2 := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	for _, n := range []string{"rebaseline-" + active, "rebaseline-" + old1, "rebaseline-" + old2, "rebaseline-notanop", "physical-chain"} {
		if e := os.MkdirAll(filepath.Join(state, n), 0700); e != nil {
			t.Fatal(e)
		}
	}
	if e := os.WriteFile(filepath.Join(state, "rebaseline-"+old1, rebaselineExpiredRecoveryFile), []byte("{}"), 0600); e != nil {
		t.Fatal(e)
	}
	n, e := cleanupSupersededRebaselineAttempts(state, active)
	if e != nil || n != 2 {
		t.Fatalf("removed=%d err=%v", n, e)
	}
	for _, keep := range []string{"rebaseline-" + active, "rebaseline-notanop", "physical-chain"} {
		if _, e := os.Stat(filepath.Join(state, keep)); e != nil {
			t.Fatalf("%s removed: %v", keep, e)
		}
	}
	if _, e := cleanupSupersededRebaselineAttempts(state, "bad"); e == nil {
		t.Fatal("invalid active operation accepted")
	}
}
