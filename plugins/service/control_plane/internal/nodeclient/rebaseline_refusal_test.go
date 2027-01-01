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
