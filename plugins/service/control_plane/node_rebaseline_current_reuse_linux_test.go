package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
)

func TestRebaselineCurrentReuseBoundedExactAndNeverCachesFailure(t *testing.T) {
	clock := time.Unix(1_000_000, 0)
	calls, fail := 0, false
	remote := func(context.Context, *nodeclient.Session, signedRebaselineSourceApproval) error {
		calls++
		if fail {
			return errors.New("remote denied")
		}
		return nil
	}
	cur := reuseRebaselineSourceCurrent(remote, 45*time.Second, func() time.Time { return clock })
	var a, b signedRebaselineSourceApproval
	b.Signature = "other"
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		if err := cur(ctx, nil, a); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Fatalf("remote calls within window = %d, want 1", calls)
	}
	if err := cur(ctx, nil, b); err != nil || calls != 2 {
		t.Fatalf("different approval must verify remotely: calls=%d err=%v", calls, err)
	}
	clock = clock.Add(45 * time.Second)
	if err := cur(ctx, nil, b); err != nil || calls != 3 {
		t.Fatalf("expired window must verify remotely: calls=%d err=%v", calls, err)
	}
	fail = true
	clock = clock.Add(time.Minute)
	if err := cur(ctx, nil, b); err == nil {
		t.Fatal("remote failure must surface")
	}
	if err := cur(ctx, nil, b); err == nil || calls != 5 {
		t.Fatalf("failure must never be cached: calls=%d err=%v", calls, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	fail = false
	if err := cur(cancelled, nil, b); err == nil || calls != 5 {
		t.Fatalf("cancelled context must fail without a remote call: calls=%d err=%v", calls, err)
	}
	if err := reuseRebaselineSourceCurrent(nil, time.Minute, time.Now)(ctx, nil, a); err == nil {
		t.Fatal("nil remote check must deny")
	}
}
