package portability

import (
	"errors"
	"testing"
	"time"
)

func TestRefreshStatusNeverReopensUncertainAttempt(t *testing.T) {
	now := time.Unix(1000, 0)
	state := RefreshState{LineageID: "fixture", OwnerNode: "node"}
	if state.Status(now) != RefreshReady {
		t.Fatal("expected ready")
	}
	pending, err := state.BeginRefresh(now, "fixture", "node", 1, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if pending.Status(now) != RefreshInProgress ||
		pending.Status(now.Add(time.Minute)) != RefreshReauthorizationRequired ||
		pending.Revoke().Status(now) != RefreshRevoked {
		t.Fatal("incorrect refresh recovery status")
	}
	if _, err := pending.BeginRefresh(now.Add(time.Minute), "fixture", "node", 1, time.Minute); !errors.Is(err, ErrRefreshPending) {
		t.Fatal("displaying recovery reopened an uncertain refresh")
	}
}
