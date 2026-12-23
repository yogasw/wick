package configs

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestReplicaUICompareAndSetPreservesLocalSecuritySettings(t *testing.T) {
	ctx := context.Background()
	source, target := newTestSvc(t), newTestSvc(t)
	if err := source.Bootstrap(ctx); err != nil {
		t.Fatal(err)
	}
	if err := target.Bootstrap(ctx); err != nil {
		t.Fatal(err)
	}
	allow := func(context.Context) error { return nil }
	deny := func(context.Context) error { return ErrReplicaUI }
	if err := target.PrepareReplicaUI(ctx, deny); err == nil {
		t.Fatal("unapproved replication prepared")
	}
	if err := target.PrepareReplicaUI(ctx, allow); err != nil {
		t.Fatal(err)
	}
	if err := source.Set(ctx, KeyConfigGroupsCollapsed, "true"); err != nil {
		t.Fatal(err)
	}
	if err := target.Set(ctx, KeyConfigGroupsCollapsed, "false"); err != nil {
		t.Fatal(err)
	}
	if err := target.Set(ctx, KeyAppURL, "http://local-device.invalid"); err != nil {
		t.Fatal(err)
	}
	value, err := source.CaptureReplicaUI(ctx, allow)
	if err != nil || !value {
		t.Fatal("source capture")
	}
	a := ReplicaUIRequest{Workspace: "workspace", SourceNode: "kilo", Revision: strings.Repeat("a", 64), Expected: false, Desired: value}
	auth := func(_ context.Context, r ReplicaUIRequest) error {
		if r.Workspace != "workspace" || r.SourceNode != "kilo" {
			return ErrReplicaUI
		}
		return nil
	}
	changes := 0
	target.SetChangeHook(func(_ context.Context, owner, key, before, after string) {
		if owner == "" && key == KeyConfigGroupsCollapsed {
			changes++
		}
	})
	if err := target.ApplyReplicaUI(ctx, a, nil); !errors.Is(err, ErrReplicaUI) {
		t.Fatal("missing policy accepted")
	}
	if err := target.ApplyReplicaUI(ctx, a, auth); err != nil || target.Get(KeyConfigGroupsCollapsed) != "true" || changes != 1 {
		t.Fatal("apply and cache", err)
	}
	if err := target.ApplyReplicaUI(ctx, a, auth); err != nil || changes != 1 {
		t.Fatal("retry not idempotent", err)
	}
	// Local edit after the received revision must survive replay of that old
	// receipt and an incoming concurrent edit's expected-value mismatch.
	if err := target.Set(ctx, KeyConfigGroupsCollapsed, "false"); err != nil {
		t.Fatal(err)
	}
	if err := target.ApplyReplicaUI(ctx, a, auth); err != nil || target.Get(KeyConfigGroupsCollapsed) != "false" || changes != 2 {
		t.Fatal("old receipt overwrote local choice")
	}
	b := ReplicaUIRequest{Workspace: "workspace", SourceNode: "kilo", Revision: strings.Repeat("b", 64), PreviousRevision: a.Revision, Expected: true, Desired: false}
	if err := target.ApplyReplicaUI(ctx, b, auth); !errors.Is(err, ErrReplicaUI) {
		t.Fatal("concurrent local edit overwritten", err)
	}
	b.Expected = false
	b.Desired = true
	if err := target.ApplyReplicaUI(ctx, b, auth); err != nil || target.Get(KeyConfigGroupsCollapsed) != "true" {
		t.Fatal("resolved change failed", err)
	}
	if err := target.ApplyReplicaUI(ctx, a, auth); err != nil || target.Get(KeyConfigGroupsCollapsed) != "true" {
		t.Fatal("old receipt after new revision")
	}
	if target.Get(KeyAppURL) != "http://local-device.invalid" {
		t.Fatal("local URL copied")
	}
	if source.Get(KeyConfigGroupsCollapsed) != "true" {
		t.Fatal("source changed")
	}
	// Restart service from same DB; receipt state survives and the cache agrees.
	restarted := NewService(target.repo.db)
	if err := restarted.Bootstrap(ctx); err != nil {
		t.Fatal(err)
	}
	if err := restarted.ApplyReplicaUI(ctx, b, auth); err != nil || restarted.Get(KeyConfigGroupsCollapsed) != "true" {
		t.Fatal("restart idempotence", err)
	}
	other := ReplicaUIRequest{Workspace: "other", SourceNode: "kilo", Revision: strings.Repeat("c", 64), Expected: true, Desired: false}
	if err := target.ApplyReplicaUI(ctx, other, func(context.Context, ReplicaUIRequest) error { return nil }); !errors.Is(err, ErrReplicaUI) {
		t.Fatal("other workspace silently mapped same setting", err)
	}
}
