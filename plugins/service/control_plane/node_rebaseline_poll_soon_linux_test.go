package main

import (
	"errors"
	"testing"
)

func TestAwaitingActivationPollsEveryMinuteOtherWaitsDoNot(t *testing.T) {
	awaiting := rebaselineAtStep("resume-checks", rebaselineWait("rebaseline_awaiting_activation", "staged source complete; waiting for activation"))
	if !rebaselinePollSoon(awaiting) || !errors.Is(awaiting, errRebaselinePending) {
		t.Fatal("awaiting activation must poll soon and stay a pending wait")
	}
	for _, e := range []error{
		rebaselineWait("rebaseline_continuation_required", "owner continuation"),
		rebaselineStop("rebaseline_manual_retarget_failed", "refused"),
		errRebaselinePending, nil,
	} {
		if rebaselinePollSoon(e) {
			t.Fatalf("%v must keep the normal cadence", e)
		}
	}
}
