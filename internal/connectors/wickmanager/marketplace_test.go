package wickmanager

import (
	"context"
	"errors"
	"testing"

	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/login"
	"github.com/yogasw/wick/pkg/connector"
)

type marketplaceStub struct {
	called int
}

func (s *marketplaceStub) MarketplaceCatalog(context.Context) (any, error) {
	s.called++
	return "catalog", nil
}

func (s *marketplaceStub) MarketplaceInstall(ctx context.Context, key, kind, sourceID string) (any, error) {
	s.called++
	return login.GetUser(ctx).ID + ":" + kind + ":" + key + ":" + sourceID, nil
}

func (s *marketplaceStub) MarketplaceUpdate(_ context.Context, key, kind, version string) (any, error) {
	s.called++
	return "update:" + kind + ":" + key + ":" + version, nil
}

func (s *marketplaceStub) MarketplaceUninstall(_ context.Context, key, kind, version string) (any, error) {
	s.called++
	return "uninstall:" + kind + ":" + key + ":" + version, nil
}

func TestMarketplaceOperations(t *testing.T) {
	src := &marketplaceStub{}
	ops := map[string]connector.Operation{}
	for _, op := range Module(Deps{Marketplace: func() MarketplaceSource { return src }}).AllOps() {
		ops[op.Key] = op
	}
	list, install := ops["plugin_list"], ops["plugin_install"]
	if !list.ReadOnly || list.Destructive || !install.Destructive || install.ReadOnly {
		t.Fatalf("incorrect marketplace tool annotations: list=%+v install=%+v", list, install)
	}
	input := map[string]string{"key": "slack", "kind": "connector"}
	user := &entity.User{ID: "user", Role: entity.RoleUser, Approved: true}
	admin := &entity.User{ID: "admin", Role: entity.RoleAdmin, Approved: true}

	update, uninstall := ops["plugin_update"], ops["plugin_uninstall"]
	if !update.Destructive || !uninstall.Destructive {
		t.Fatal("lifecycle mutations must be opt-in")
	}
	for _, op := range []connector.Operation{list, install, update, uninstall} {
		if _, err := op.Execute(peopleCtx(nil, input)); !errors.Is(err, errNotAuthenticated) {
			t.Fatalf("%s anonymous: %v", op.Key, err)
		}
		if _, err := op.Execute(peopleCtx(user, input)); !errors.Is(err, errAccessDenied) {
			t.Fatalf("%s non-admin: %v", op.Key, err)
		}
	}
	if src.called != 0 {
		t.Fatal("unauthorized calls reached the marketplace")
	}
	if got, err := list.Execute(peopleCtx(admin, nil)); err != nil || got != "catalog" {
		t.Fatalf("catalog: %v, %v", got, err)
	}
	for _, kind := range []string{"connector", "tool", "job", "service"} {
		if got, err := install.Execute(peopleCtx(admin, map[string]string{"key": "slack", "kind": kind, "source_id": "source-1"})); err != nil || got != "admin:"+kind+":slack:source-1" {
			t.Fatalf("%s install: %v, %v", kind, got, err)
		}
	}
	for name, op := range map[string]connector.Operation{"update": update, "uninstall": uninstall} {
		args := map[string]string{"key": "slack", "kind": "connector", "installed_version": "1.0.0"}
		if got, err := op.Execute(peopleCtx(admin, args)); err != nil || got != name+":connector:slack:1.0.0" {
			t.Fatalf("%s: %v, %v", name, got, err)
		}
	}

}
