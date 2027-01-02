//go:build linux && !android

package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
)

// linkedRetryFixture: expired, authority-abandoned root preparation with an
// unprepared linked retry whose retained selection is `target`.
func linkedRetryFixture(t *testing.T, old, target string) (string, *os.File, loadedPhysical, rebaselineAttempt) {
	t.Helper()
	state := t.TempDir()
	if e := os.Chmod(state, 0700); e != nil {
		t.Fatal(e)
	}
	dir, lock, e := nodeState(state)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { dir.Close(); lock.Close() })
	cfg := loadedPhysical{root: baselineRootAnchor{Workspace: "ws", NodeID: "node", GraphID: strings.Repeat("b", 64)}, digest: strings.Repeat("c", 64)}
	cfg.policy.Remote.BaselineManifestSHA256 = strings.Repeat("d", 64)
	cfg.policy.Remote.ExpiresAt = 500
	cfg.policy.Source.Capture.ExpectedSchema = old
	p := rebaselinePreparation{Format: rebaselinePreparationFormat, OperationID: strings.Repeat("a", 64), Workspace: "ws", NodeID: "node",
		GraphID: cfg.root.GraphID, PriorPhysicalProvisionSHA256: cfg.digest, PriorManifestSHA256: cfg.policy.Remote.BaselineManifestSHA256,
		PriorChain: cfg.policy.Remote.Chain, IssuedAt: 100, ExpiresAt: 200}
	raw, _ := json.Marshal(p)
	if e = retainRebaselineSchemaSelection(dir, cfg, p.OperationID, target); e != nil || nodePublish(dir, rebaselinePreparationFile, raw) != nil {
		t.Fatal("root fixture", e)
	}
	previous, e := ensureRebaselineAttemptChild(dir, p.OperationID)
	if e != nil {
		t.Fatal(e)
	}
	defer previous.Close()
	if _, e = recordExpiredRecovery(t.Context(), previous, p, target, func(_ context.Context, b []byte) (nodeclient.RebaselineExpiredRecovery, error) {
		return nodeclient.RebaselineExpiredRecovery{Status: "expired-unsigned-abandoned", OperationID: p.OperationID, PreparationSHA256: nodeclient.RebaselinePreparationSHA256(b)}, nil
	}, 200); e != nil {
		t.Fatal(e)
	}
	attempt, e := resolveRebaselineAttempt(state, cfg)
	if e != nil || attempt.Depth != 1 || attempt.Preparation != nil {
		t.Fatal("linked retry", attempt, e)
	}
	child, e := ensureRebaselineAttemptChild(dir, attempt.OperationID)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { child.Close() })
	if e = retainRebaselineSchemaSelection(child, cfg, attempt.OperationID, target); e != nil {
		t.Fatal(e)
	}
	return state, child, cfg, attempt
}

func stopCode(e error) string {
	var s *rebaselineStopError
	if errors.As(e, &s) {
		return s.code
	}
	return ""
}

func TestAutoRetargetFollowsLiveSchemaOnUnpreparedRetry(t *testing.T) {
	old, pinned, live := strings.Repeat("e", 64), strings.Repeat("7", 64), strings.Repeat("9", 64)
	state, child, cfg, attempt := linkedRetryFixture(t, old, pinned)
	on := func() bool { return true }
	calls := 0
	readLive := func(context.Context) (string, error) { calls++; return live, nil }
	// Anchor pin (stale manual target) does not count in automatic mode.
	if got := autoRebaselineAnchorTarget(state, cfg); got == nil || *got != pinned {
		t.Fatalf("auto anchor target before retarget = %v", got)
	}
	next, e := autoRetargetRebaselineAttempt(t.Context(), state, child, cfg, attempt, readLive, on)
	if e != nil {
		t.Fatal(e)
	}
	if next.OperationID != attempt.OperationID || next.TargetSchema != live || next.SchemaRetarget == nil || next.SchemaRetarget.PreviousTargetSchemaSHA256 != pinned {
		t.Fatalf("retarget not applied: %+v", next)
	}
	if calls != 2 { // initial read + fresh recheck before the immutable record
		t.Fatalf("live reads = %d", calls)
	}
	again, e := resolveRebaselineAttempt(state, cfg)
	if e != nil || again.TargetSchema != live || again.SchemaRetarget == nil {
		t.Fatal("resolver does not follow the recorded auto retarget", again, e)
	}
	if got := autoRebaselineAnchorTarget(state, cfg); got == nil || *got != live {
		t.Fatalf("auto anchor target after retarget = %v", got)
	}
	auto := rebaselineSourceAnchor{AutoRebaseline: true, TargetSchemaSHA256: &live}
	if !rebaselineAnchorMatchesAttempt(state, cfg, again.OperationID, live, auto) {
		t.Fatal("automatic anchor must accept its own fenced retarget")
	}
	manual := rebaselineSourceAnchor{TargetSchemaSHA256: &live}
	if rebaselineAnchorMatchesAttempt(state, cfg, again.OperationID, live, manual) {
		t.Fatal("manual anchor accepted a retarget without an exact retrySchemaApproval")
	}
	if verifyRebaselineSchemaSelection(state, cfg, again.OperationID, live) != nil {
		t.Fatal("selection check rejects the recorded retarget")
	}
	// Immutable: a second call is a no-op even if the live schema moved again.
	calls = 0
	moved := func(context.Context) (string, error) { calls++; return strings.Repeat("8", 64), nil }
	if same, e := autoRetargetRebaselineAttempt(t.Context(), state, child, cfg, again, moved, on); e != nil || same.TargetSchema != live || calls != 0 {
		t.Fatal("recorded retarget was replaced", same, e, calls)
	}
}

func TestAutoRetargetStopPathsNameTheReason(t *testing.T) {
	old, pinned, live := strings.Repeat("e", 64), strings.Repeat("7", 64), strings.Repeat("9", 64)
	on := func() bool { return true }
	for _, tc := range []struct {
		name, code string
		live       func(context.Context) (string, error)
		auto       func() bool
	}{
		{"unchanged", "", func(context.Context) (string, error) { return pinned, nil }, on},
		{"reverted", "rebaseline_live_schema_reverted", func(context.Context) (string, error) { return old, nil }, on},
		{"unreadable", "rebaseline_live_schema_unreadable", func(context.Context) (string, error) {
			return "", rebaselineStop("rebaseline_live_schema_unreadable", "synthetic")
		}, on},
		{"auto-revoked", "rebaseline_auto_retarget_failed", func(context.Context) (string, error) { return live, nil }, func() bool { return false }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state, child, cfg, attempt := linkedRetryFixture(t, old, pinned)
			got, e := autoRetargetRebaselineAttempt(t.Context(), state, child, cfg, attempt, tc.live, tc.auto)
			if tc.code == "" {
				if e != nil || got.TargetSchema != pinned {
					t.Fatal("unchanged live schema must be a no-op", got, e)
				}
			} else if stopCode(e) != tc.code || !errors.Is(e, errRebaselineSource) {
				t.Fatalf("got %v want code %s", e, tc.code)
			}
			if _, e = os.Lstat(filepath.Join(child.Name(), rebaselineSchemaRetargetFile)); !os.IsNotExist(e) {
				t.Fatal("retarget recorded on a stop path", e)
			}
		})
	}
	// A prepared attempt is never retargeted (it expires and the retry is).
	state, child, cfg, _ := linkedRetryFixture(t, old, pinned)
	root, e := resolveRebaselineAttempt(state, cfg)
	if e != nil {
		t.Fatal(e)
	}
	root.Preparation = &rebaselinePreparation{}
	if _, e = autoRetargetRebaselineAttempt(t.Context(), state, child, cfg, root, func(context.Context) (string, error) {
		t.Fatal("live schema read for a prepared attempt")
		return "", nil
	}, on); e != nil {
		t.Fatal(e)
	}
	// First attempt (no previous preparation) cannot be retargeted.
	first := rebaselineAttempt{OperationID: strings.Repeat("a", 64), TargetSchema: pinned}
	if _, e = autoRetargetRebaselineAttempt(t.Context(), state, child, cfg, first, func(context.Context) (string, error) { return live, nil }, on); stopCode(e) != "rebaseline_live_schema_mismatch" {
		t.Fatalf("first attempt: %v", e)
	}
}

func TestRebaselineStopReasonKeepsSentinels(t *testing.T) {
	stop := rebaselineStop("rebaseline_x", "detail")
	wait := rebaselineWait("rebaseline_y", "detail")
	if !errors.Is(stop, errRebaselineSource) || errors.Is(stop, errRebaselinePending) || !errors.Is(wait, errRebaselinePending) {
		t.Fatal("sentinel lost")
	}
	if rebaselineStopReason(stop) != "rebaseline_x: detail" || rebaselineStopReason(nil) != "" ||
		!strings.HasPrefix(rebaselineStopReason(errRebaselinePending), "rebaseline_awaiting_approval: ") ||
		!strings.HasPrefix(rebaselineStopReason(errors.New("raw")), "rebaseline_stopped: raw") {
		t.Fatal("reason text")
	}
	if rebaselineWrap(stop, "other", "d") != stop || stopCode(rebaselineWrap(errRebaselinePending, "c", "d")) != "c" ||
		!errors.Is(rebaselineWrap(errRebaselinePending, "c", "d"), errRebaselinePending) || rebaselineWrap(nil, "c", "d") != nil {
		t.Fatal("wrap")
	}
	if e := rebaselineWrap(os.ErrNotExist, "c", "d"); !errors.Is(e, os.ErrNotExist) || stopCode(e) != "c" {
		t.Fatal("wrap must keep the underlying error", e)
	}
	if stopCode(checkRebaselineSourceSchema(t.Context(), nodeBaselinePolicy{}, "bad")) != "rebaseline_target_schema_invalid" {
		t.Fatal("malformed target reason")
	}
}
