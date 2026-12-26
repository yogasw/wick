package hostapi

import (
	"context"
	"encoding/json"
	"testing"

	wickplugin "github.com/yogasw/wick/pkg/plugin"
	"github.com/yogasw/wick/pkg/plugin/proto/hostpb"
	"github.com/yogasw/wick/pkg/replica"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type replicaFixture struct{ captures, applies int }

func (f *replicaFixture) Capture(_ context.Context, r replica.CaptureRequest) (replica.CaptureResult, error) {
	f.captures++
	return replica.CaptureResult{Key: r.Key, Metadata: replica.Metadata{Kind: "fixture", Label: "safe"}}, nil
}
func (f *replicaFixture) Apply(_ context.Context, r replica.ApplyRequest) (replica.ApplyResult, error) {
	f.applies++
	return replica.ApplyResult{RevisionID: r.Delivery.RevisionID, Status: "applied"}, nil
}
func TestReplicaHostScopesAreDefaultOffAndExactServiceOnly(t *testing.T) {
	f := newFixture(t)
	scopes := []string{wickplugin.ScopeHostReplicaMetadataRead, wickplugin.ScopeHostReplicaMetadataApply}
	f.srv.d.Plugins = fakePlugins{"control_plane": {Key: "control_plane", Kind: wickplugin.KindService, Scopes: scopes}, "other": {Key: "other", Kind: wickplugin.KindService, Scopes: scopes}}
	core := &replicaFixture{}
	f.srv.d.Replica = core
	ctx := as(Caller{PluginKey: "control_plane", Kind: wickplugin.KindService})
	other := as(Caller{PluginKey: "other", Kind: wickplugin.KindService})
	req := &hostpb.InvokeRequest{Method: replicaCaptureMethod, ArgsJson: []byte(`{"key":{"dataset":"connector","id":"stable"}}`)}
	_, err := f.srv.Invoke(ctx, req)
	wantDenied(t, err, wickplugin.ScopeHostReplicaMetadataRead, replicaCaptureMethod)
	if core.captures != 0 {
		t.Fatal("default-off scope called core")
	}
	for _, k := range []string{"control_plane", "other"} {
		for _, scope := range scopes {
			if err = f.perms.Set(context.Background(), k, scope, "", true, "admin"); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err = f.srv.Invoke(other, req); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("other plugin accepted %v", err)
	}
	f.srv.d.Replica = nil
	if _, err = f.srv.Invoke(ctx, req); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("unprovisioned capability: %v", err)
	}
	f.srv.d.Replica = core
	res, err := f.srv.Invoke(ctx, req)
	if err != nil || core.captures != 1 {
		t.Fatal(err)
	}
	var capture replica.CaptureResult
	if json.Unmarshal(res.ResultJson, &capture) != nil || capture.Metadata.Label != "safe" {
		t.Fatal("unexpected capture")
	}
	bad := &hostpb.InvokeRequest{Method: replicaApplyMethod, ArgsJson: []byte(`{"delivery":{},"content":"","envelope":"","localID":"injected"}`)}
	if _, err = f.srv.Invoke(ctx, bad); status.Code(err) != codes.InvalidArgument || core.applies != 0 {
		t.Fatalf("arbitrary local mapping accepted: %v", err)
	}
	raw, _ := json.Marshal(replica.ApplyRequest{Delivery: replica.LogicalDelivery{RevisionID: "fixture"}})
	apply := &hostpb.InvokeRequest{Method: replicaApplyMethod, ArgsJson: raw}
	if _, err = f.srv.Invoke(ctx, apply); err != nil || core.applies != 1 {
		t.Fatal(err)
	}
	if _, err = f.srv.Invoke(other, apply); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("other apply accepted: %v", err)
	}
}
