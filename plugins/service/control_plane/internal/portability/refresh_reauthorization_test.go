package portability

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestOwnerReauthorizationRequiresIndependentProofAndFreshLineage(t *testing.T) {
	now := time.Unix(1, 0)
	state := RefreshState{LineageID: "old", OwnerNode: "source"}
	pending, err := state.BeginRefresh(now, "old", "source", 3, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	request := RefreshReauthorizationRequest{PreviousLineage: "old", PreviousNode: "source", PreviousFence: pending.Fence, NextLineage: "new", NextNode: "destination"}
	verified := func(context.Context, RefreshReauthorizationRequest) error { return nil }
	if _, _, err := PlanRefreshReauthorization(context.Background(), now, pending, request, verified); !errors.Is(err, ErrOwnerReauthorization) {
		t.Fatal("active refresh could be replaced")
	}
	expired := now.Add(time.Minute)
	if old, next, err := PlanRefreshReauthorization(context.Background(), expired, pending, request, func(context.Context, RefreshReauthorizationRequest) error { return errors.New("provider not verified") }); !errors.Is(err, ErrOwnerReauthorization) || old.Revoked || next.LineageID != "" {
		t.Fatal("unverified provider changed state")
	}
	reused := request
	reused.NextLineage = reused.PreviousLineage
	if _, _, err := PlanRefreshReauthorization(context.Background(), expired, pending, reused, verified); !errors.Is(err, ErrOwnerReauthorization) {
		t.Fatal("old lineage reopened")
	}
	wrongFence := request
	wrongFence.PreviousFence++
	if _, _, err := PlanRefreshReauthorization(context.Background(), expired, pending, wrongFence, verified); !errors.Is(err, ErrOwnerReauthorization) {
		t.Fatal("wrong fence accepted")
	}
	tombstone, next, err := PlanRefreshReauthorization(context.Background(), expired, pending, request, verified)
	if err != nil || !tombstone.Revoked || tombstone.Fence != pending.Fence || next.LineageID != "new" || next.Status(expired) != RefreshReady {
		t.Fatal("did not plan verified new lineage and tombstone")
	}
	if _, err := tombstone.CompleteRefresh(expired, "old", "source", pending.Fence, 3, 4); !errors.Is(err, ErrRefreshBinding) {
		t.Fatal("a late refresh defeated the tombstone")
	}
}
