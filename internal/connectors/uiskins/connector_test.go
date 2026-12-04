package uiskins

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/login"
	"github.com/yogasw/wick/internal/pkg/skins"
	"github.com/yogasw/wick/pkg/connector"
)

var (
	alice = &entity.User{ID: "user-a", Role: entity.RoleUser}
	admin = &entity.User{ID: "user-admin", Role: entity.RoleAdmin}
)

func files(key string) string {
	b, _ := json.Marshal(map[string]string{
		"manifest.json": `{"key":"` + key + `","label":"Acme","type":"css","base":"github-dark"}`,
		"tokens.css":    ".wick-skin-" + key + " { --color-navy-800: 1 2 3; }",
	})
	return string(b)
}

func run(t *testing.T, h handlers, u *entity.User, fn func(handlers, *connector.Ctx) (any, error), in map[string]string) (map[string]any, error) {
	t.Helper()
	ctx := context.Background()
	if u != nil {
		ctx = login.WithUser(ctx, u, nil)
	}
	out, err := fn(h, connector.NewCtx(ctx, "", nil, in, nil, nil, nil))
	if err != nil {
		return nil, err
	}
	m, _ := out.(map[string]any)
	return m, nil
}

func TestModuleIsFixed(t *testing.T) {
	if !Meta().Fixed {
		t.Fatal("skins connector must be fixed so it exists with no setup")
	}
}

func TestInstallListRemoveAsUser(t *testing.T) {
	h := handlers{store: skins.NewStore(t.TempDir(), nil)}
	out, err := run(t, h, alice, handlers.install, map[string]string{"files": files("acme")})
	if err != nil || out["valid"] != true {
		t.Fatalf("install: %v %v", out, err)
	}
	out, err = run(t, h, alice, handlers.list, nil)
	if err != nil {
		t.Fatal(err)
	}
	list := out["skins"].([]skinView)
	if len(list) != 1 || !list[0].Mine || list[0].Scope != skins.ScopeUser {
		t.Fatalf("list = %+v", list)
	}
	if _, err := run(t, h, alice, handlers.remove, map[string]string{"key": "acme"}); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := run(t, h, alice, handlers.remove, map[string]string{"key": "acme"}); err == nil {
		t.Fatal("second remove should report not found")
	}
}

func TestGlobalNeedsAdmin(t *testing.T) {
	h := handlers{store: skins.NewStore(t.TempDir(), nil)}
	_, err := run(t, h, alice, handlers.install, map[string]string{"scope": "global", "files": files("acme")})
	if err == nil || !strings.Contains(err.Error(), "admin") {
		t.Fatalf("non-admin global install: err = %v", err)
	}
	out, err := run(t, h, admin, handlers.install, map[string]string{"scope": "global", "files": files("acme")})
	if err != nil || out["valid"] != true {
		t.Fatalf("admin global install: %v %v", out, err)
	}
	out, _ = run(t, h, alice, handlers.list, nil)
	if l := out["skins"].([]skinView); len(l) != 1 || l[0].CanEdit {
		t.Fatalf("alice sees global skin read-only, got %+v", l)
	}
}

func TestRefusedSkinReturnsErrors(t *testing.T) {
	h := handlers{store: skins.NewStore(t.TempDir(), nil)}
	bad, _ := json.Marshal(map[string]string{
		"manifest.json": `{"key":"acme","label":"Acme","base":"github-dark"}`,
		"tokens.css":    ".wick-skin-acme { background: url(https://example.com/x.png); }",
	})
	out, err := run(t, h, alice, handlers.install, map[string]string{"files": string(bad)})
	if err != nil || out["valid"] != false {
		t.Fatalf("want refused install, got %v %v", out, err)
	}
	if _, err := run(t, h, nil, handlers.list, nil); err == nil {
		t.Fatal("anonymous list should be refused")
	}
}
