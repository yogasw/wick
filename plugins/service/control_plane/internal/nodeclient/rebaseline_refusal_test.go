package nodeclient

import (
	"errors"
	"strings"
	"testing"
)

func TestRebaselineRefusalCarriesFixedReasonOnly(t *testing.T) {
	err := rebaselineRefusal(strings.NewReader(`{"error":"rebaseline_approval_refused:auto_candidate_not_current"}`))
	var refused *RebaselineSourceRefused
	if !errors.As(err, &refused) || refused.Reason != "auto_candidate_not_current" || !errors.Is(err, errRebaselineSource) {
		t.Fatalf("refusal = %v", err)
	}
	if !strings.HasSuffix(err.Error(), ": auto_candidate_not_current") || RebaselineSourceTransient(err) {
		t.Fatalf("text/transient = %q", err.Error())
	}
	denied := rebaselineRefusal(strings.NewReader(`{"error":"rebaseline_denied:not_ready_readiness-owner"}`))
	if !errors.As(denied, &refused) || refused.Reason != "rebaseline_denied:not_ready_readiness-owner" {
		t.Fatalf("denied = %v", denied)
	}
	for _, body := range []string{`{"error":"rebaseline_approval_refused:Bad Text"}`, `{"error":"other"}`, `nope`, `{"error":"rebaseline_approval_refused:` + strings.Repeat("a", 97) + `"}`} {
		if e := rebaselineRefusal(strings.NewReader(body)); e != errRebaselineSource {
			t.Fatalf("body %q = %v, want opaque source error", body, e)
		}
	}
}

func TestRebaselineStagingStateCarriesPersistedReason(t *testing.T) {
	failed := rebaselineStagingState(strings.NewReader(`{"error":"rebaseline_staging_failed:chunk:chunk_denied:stage_slot_held"}`))
	if failed == nil || !failed.Failed || failed.Reason != "chunk:chunk_denied:stage_slot_held" {
		t.Fatalf("failed = %+v", failed)
	}
	var err error = failed
	if !errors.Is(err, errRebaselineSource) || RebaselineSourceTransient(err) ||
		!strings.HasSuffix(err.Error(), ": rebaseline_staging_failed:chunk:chunk_denied:stage_slot_held") {
		t.Fatalf("err = %q", err.Error())
	}
	pending := rebaselineStagingState(strings.NewReader(`{"error":"rebaseline_staging_pending"}`))
	if pending == nil || pending.Failed || pending.Reason != "" || !strings.HasSuffix(pending.Error(), ": rebaseline_staging_pending") {
		t.Fatalf("pending = %+v", pending)
	}
	for _, body := range []string{`{"error":"rebaseline_staging_failed:Bad Text"}`, `{"error":"rebaseline_staging_failed:"}`,
		`{"error":"rebaseline_unavailable"}`, `nope`, `{"error":"rebaseline_staging_failed:` + strings.Repeat("a", 161) + `"}`} {
		if w := rebaselineStagingState(strings.NewReader(body)); w != nil {
			t.Fatalf("body %q = %+v, want nil (opaque transient 503)", body, w)
		}
	}
}
