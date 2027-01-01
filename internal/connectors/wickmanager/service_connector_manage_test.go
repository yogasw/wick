package wickmanager

import (
	"context"
	"errors"
	"testing"

	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/login"
	"github.com/yogasw/wick/pkg/connector"
)

func manageCtx(user *entity.User, in map[string]string) *connector.Ctx {
	ctx := context.Background()
	if user != nil {
		ctx = login.WithUser(ctx, user, nil)
	}
	return connector.NewCtx(ctx, "", nil, in, nil, nil, nil)
}

func TestConnectorUpdateSettings(t *testing.T) {
	h, svc, id := newClearConfigHandlers(t)
	admin := &entity.User{ID: "u-admin", Role: entity.RoleAdmin}

	out, err := h.connectorUpdate(manageCtx(admin, map[string]string{"id": id, "label": "Renamed", "description": "team note", "disabled": "true"}))
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	after := out.(map[string]any)["after"].(map[string]any)
	if after["label"] != "Renamed" || after["description"] != "team note" || after["disabled"] != true {
		t.Fatalf("after = %v", after)
	}
	cfg := svc.LoadConfigs(entity.Connector{ID: id, Key: "stub"})
	if cfg["token"] != "t1" {
		t.Fatalf("configs must survive a settings update: %v", cfg)
	}

	// Only passed fields change; clear_description removes the note.
	if _, err := h.connectorUpdate(manageCtx(admin, map[string]string{"id": id, "clear_description": "true", "disabled": "false"})); err != nil {
		t.Fatalf("second update: %v", err)
	}
	row, _ := svc.Get(context.Background(), id)
	if row.Label != "Renamed" || row.Description != "" || row.Disabled {
		t.Fatalf("row = %+v", row)
	}

	if _, err := h.connectorUpdate(manageCtx(admin, map[string]string{"id": id, "disabled": "maybe"})); err == nil {
		t.Error("bad disabled value must be refused")
	}
	if _, err := h.connectorUpdate(manageCtx(nil, map[string]string{"id": id, "label": "x"})); !errors.Is(err, errNotAuthenticated) {
		t.Errorf("anonymous err = %v, want errNotAuthenticated", err)
	}
}

func TestConnectorDelete(t *testing.T) {
	h, svc, id := newClearConfigHandlers(t)
	var tagged string
	h.deps.DeleteOwnerTag = func(_ context.Context, cid string) error { tagged = cid; return nil }
	admin := &entity.User{ID: "u-admin", Role: entity.RoleAdmin}

	if _, err := h.connectorDelete(manageCtx(nil, map[string]string{"id": id})); !errors.Is(err, errNotAuthenticated) {
		t.Fatalf("anonymous err = %v, want errNotAuthenticated", err)
	}
	if _, err := svc.Get(context.Background(), id); err != nil {
		t.Fatalf("row must still exist after a refused delete: %v", err)
	}

	out, err := h.connectorDelete(manageCtx(admin, map[string]string{"id": id}))
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	if out.(map[string]any)["ok"] != true || tagged != id {
		t.Fatalf("out = %v, tagged = %q", out, tagged)
	}
	if _, err := svc.Get(context.Background(), id); err == nil {
		t.Fatal("row must be gone")
	}
	if _, err := h.connectorDelete(manageCtx(admin, map[string]string{"id": id})); err == nil {
		t.Error("deleting a missing row must fail")
	}
}
