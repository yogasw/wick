package manager

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	connplugin "github.com/yogasw/wick/internal/connectors/plugin"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/login"
	"github.com/yogasw/wick/internal/pkg/postgres"
	"github.com/yogasw/wick/internal/plugins/source"
	"github.com/yogasw/wick/pkg/connector"
	wickplugin "github.com/yogasw/wick/pkg/plugin"
)

type userPluginsEnv struct {
	h        *PluginsHandler
	db       *gorm.DB
	toolDir  string
	installs []string // keys the fake installer copied
}

// newUserPluginsEnv builds a handler on an in-memory DB with a temp tools
// folder and a fake installer that "downloads" a plugin of the kind the
// catalog entry says, so no network or real binary is involved.
func newUserPluginsEnv(t *testing.T, auto bool, catalog map[string]string) *userPluginsEnv {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	postgres.Migrate(db)
	for _, u := range []*entity.User{
		{ID: "u-admin", Email: "admin@example.com", Role: entity.RoleAdmin},
		{ID: "u-a", Email: "a@example.com"},
		{ID: "u-b", Email: "b@example.com"},
	} {
		if err := db.Create(u).Error; err != nil {
			t.Fatal(err)
		}
	}
	env := &userPluginsEnv{db: db, toolDir: t.TempDir()}
	env.h = &PluginsHandler{
		store:       connplugin.NewStateStore(db),
		dir:         t.TempDir(),
		db:          db,
		toolDir:     env.toolDir,
		autoInstall: func() bool { return auto },
		resolve: func(_ context.Context, name string) (connplugin.Available, string, error) {
			kind, ok := catalog[name]
			if !ok {
				return connplugin.Available{}, "", http.ErrMissingFile
			}
			return connplugin.Available{Key: name, Kind: kind, Version: "1.0.0"}, "fake://" + name + "/" + kind, nil
		},
	}
	env.h.install = func(_ context.Context, src string, check func(kind, key string) error) (pluginInstalled, error) {
		parts := strings.Split(strings.TrimPrefix(src, "fake://"), "/")
		key, kind := parts[0], parts[1]
		if err := check(kind, key); err != nil {
			return pluginInstalled{}, err
		}
		env.installs = append(env.installs, key)
		env.writeTool(t, key, "1.0.0")
		return pluginInstalled{Key: key, Kind: kind, Version: "1.0.0"}, nil
	}
	return env
}

func (e *userPluginsEnv) writeTool(t *testing.T, key, version string) {
	t.Helper()
	dir := filepath.Join(e.toolDir, key)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	m := wickplugin.Manifest{Kind: wickplugin.KindTool, Version: version, Entry: key,
		Module: connector.Module{Meta: connector.Meta{Key: key, Name: key}}}
	raw, _ := json.Marshal(m)
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, key), []byte("bin"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func (e *userPluginsEnv) as(userID string, h http.HandlerFunc, method, target, body string) *httptest.ResponseRecorder {
	var u entity.User
	e.db.First(&u, "id = ?", userID)
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.SetPathValue("key", strings.TrimSuffix(strings.TrimPrefix(target, "/manager/api/user-plugins/"), "/remove"))
	req = req.WithContext(login.WithUser(req.Context(), &u, nil))
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

func (e *userPluginsEnv) owner(key string) string {
	var p entity.ToolPermission
	e.db.First(&p, "tool_path = ?", "/tools/"+key)
	return p.OwnerUserID
}

func TestUserInstallNeedsAutoInstallOrAdmin(t *testing.T) {
	env := newUserPluginsEnv(t, false, map[string]string{"office": "tool"})
	rec := env.as("u-a", env.h.apiUserInstall, http.MethodPost, "/manager/api/user-plugins/install", `{"name":"office"}`)
	if rec.Code != http.StatusForbidden || len(env.installs) != 0 {
		t.Fatalf("auto install off: want 403 and nothing installed, got %d %q installs=%v", rec.Code, rec.Body.String(), env.installs)
	}
	// An admin installs regardless of the setting.
	rec = env.as("u-admin", env.h.apiUserInstall, http.MethodPost, "/manager/api/user-plugins/install", `{"name":"office"}`)
	if rec.Code != http.StatusOK || env.owner("office") != "u-admin" {
		t.Fatalf("admin install: %d %q owner=%q", rec.Code, rec.Body.String(), env.owner("office"))
	}
}

func TestUserInstallToolBecomesPersonal(t *testing.T) {
	env := newUserPluginsEnv(t, true, map[string]string{"office": "tool"})
	rec := env.as("u-a", env.h.apiUserInstall, http.MethodPost, "/manager/api/user-plugins/install", `{"name":"office"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("install: %d %s", rec.Code, rec.Body.String())
	}
	if env.owner("office") != "u-a" {
		t.Fatalf("tool owner = %q, want the installer", env.owner("office"))
	}
	if !strings.Contains(rec.Body.String(), `"personal":true`) {
		t.Fatalf("response should say personal: %s", rec.Body.String())
	}
}

func TestUserInstallRefusesOtherKindsPathsAndForeignTools(t *testing.T) {
	env := newUserPluginsEnv(t, true, map[string]string{"office": "tool", "linker": "connector"})
	post := func(user, name string) *httptest.ResponseRecorder {
		return env.as(user, env.h.apiUserInstall, http.MethodPost, "/manager/api/user-plugins/install", `{"name":"`+name+`"}`)
	}
	if rec := post("u-a", "linker"); rec.Code != http.StatusForbidden {
		t.Fatalf("connector by a non-admin: want 403, got %d %s", rec.Code, rec.Body.String())
	}
	for _, name := range []string{"https://example.com/p.zip", "../evil", "/tmp/p", "a:b"} {
		if rec := post("u-a", name); rec.Code != http.StatusBadRequest {
			t.Fatalf("%q: want 400, got %d", name, rec.Code)
		}
	}
	if rec := post("u-a", "nope"); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown name: want 400, got %d", rec.Code)
	}
	if len(env.installs) != 0 {
		t.Fatalf("refused installs copied files: %v", env.installs)
	}

	// A's tool is not replaced by B; A can update it in place.
	if rec := post("u-a", "office"); rec.Code != http.StatusOK {
		t.Fatalf("a installs: %d", rec.Code)
	}
	if rec := post("u-b", "office"); rec.Code != http.StatusConflict {
		t.Fatalf("b over a's tool: want 409, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := post("u-a", "office"); rec.Code != http.StatusOK {
		t.Fatalf("a updates own tool: %d %s", rec.Code, rec.Body.String())
	}
	// A tool an admin set up (no owner row) is not taken over either.
	env.writeTool(t, "shared", "1.0.0")
	env.h.resolve = func(_ context.Context, name string) (connplugin.Available, string, error) {
		return connplugin.Available{Key: name, Kind: "tool"}, "fake://" + name + "/tool", nil
	}
	if rec := post("u-a", "shared"); rec.Code != http.StatusConflict {
		t.Fatalf("over an admin-set-up tool: want 409, got %d", rec.Code)
	}
}

func TestUserRemoveOnlyOwnTools(t *testing.T) {
	env := newUserPluginsEnv(t, true, map[string]string{"office": "tool"})
	env.as("u-a", env.h.apiUserInstall, http.MethodPost, "/manager/api/user-plugins/install", `{"name":"office"}`)
	rm := func(user string) *httptest.ResponseRecorder {
		return env.as(user, env.h.apiUserRemove, http.MethodPost, "/manager/api/user-plugins/office/remove", "")
	}
	if rec := rm("u-b"); rec.Code != http.StatusForbidden {
		t.Fatalf("b removing a's tool: want 403, got %d", rec.Code)
	}
	if _, err := os.Stat(filepath.Join(env.toolDir, "office")); err != nil {
		t.Fatal("a refused removal deleted the tool")
	}
	if rec := rm("u-a"); rec.Code != http.StatusOK {
		t.Fatalf("a removing own tool: %d %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(env.toolDir, "office")); !os.IsNotExist(err) {
		t.Fatal("tool files still there after remove")
	}
	if env.owner("office") != "" {
		t.Fatal("personal permission row survived the removal, so the key could not be claimed again")
	}
	if rec := rm("u-a"); rec.Code != http.StatusForbidden {
		t.Fatalf("second remove: want 403 (no longer yours), got %d", rec.Code)
	}
	// An admin can remove anyone's tool.
	env.as("u-b", env.h.apiUserInstall, http.MethodPost, "/manager/api/user-plugins/install", `{"name":"office"}`)
	if rec := env.as("u-admin", env.h.apiUserRemove, http.MethodPost, "/manager/api/user-plugins/office/remove", ""); rec.Code != http.StatusOK {
		t.Fatalf("admin remove: %d", rec.Code)
	}
}

func TestUserListMarksMineAndHidesOwnerIdentity(t *testing.T) {
	env := newUserPluginsEnv(t, true, map[string]string{"office": "tool", "desk": "tool"})
	env.as("u-a", env.h.apiUserInstall, http.MethodPost, "/manager/api/user-plugins/install", `{"name":"office"}`)
	env.as("u-b", env.h.apiUserInstall, http.MethodPost, "/manager/api/user-plugins/install", `{"name":"desk"}`)
	env.writeTool(t, "shared", "2.0.0")

	rec := env.as("u-a", env.h.apiUserList, http.MethodGet, "/manager/api/user-plugins", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list: %d", rec.Code)
	}
	var out userPluginsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	got := map[string]userPluginEntry{}
	for _, e := range out.Installed {
		got[e.Key] = e
	}
	if !got["office"].Mine || got["desk"].Mine || got["desk"].Shared || !got["shared"].Shared || got["shared"].Mine {
		t.Fatalf("flags wrong: %+v", got)
	}
	if !out.AutoInstall || !out.CanInstall || out.IsAdmin {
		t.Fatalf("caller flags wrong: %+v", out)
	}
	if strings.Contains(rec.Body.String(), "u-b") || strings.Contains(rec.Body.String(), "b@example.com") {
		t.Fatalf("list leaks another person: %s", rec.Body.String())
	}
}

func TestUserListCanInstallFollowsSetting(t *testing.T) {
	env := newUserPluginsEnv(t, false, nil)
	var out userPluginsResponse
	rec := env.as("u-a", env.h.apiUserList, http.MethodGet, "/manager/api/user-plugins", "")
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out.CanInstall || out.AutoInstall {
		t.Fatalf("auto install off: a non-admin cannot install: %+v", out)
	}
	rec = env.as("u-admin", env.h.apiUserList, http.MethodGet, "/manager/api/user-plugins", "")
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if !out.CanInstall || !out.IsAdmin {
		t.Fatalf("an admin can always install: %+v", out)
	}
}

func TestUserListDetectsSameVersionToolRevision(t *testing.T) {
	env := newUserPluginsEnv(t, true, map[string]string{"office": "tool"})
	env.as("u-a", env.h.apiUserInstall, http.MethodPost, "/manager/api/user-plugins/install", `{"name":"office"}`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]connplugin.Available{{Key: "office", Kind: "tool", Version: "1.0.0", Tree: "new", Assets: map[string]string{source.HostOSArch(): "office.zip"}}})
	}))
	defer srv.Close()
	t.Setenv("WICK_PLUGIN_CATALOG", srv.URL)
	env.h.registry = connplugin.DefaultRegistry()
	for _, want := range []bool{true, false} {
		rec := env.as("u-a", env.h.apiUserList, http.MethodGet, "/manager/api/user-plugins", "")
		var out userPluginsResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Installed) != 1 || out.Installed[0].UpdateAvailable != want {
			t.Fatalf("want update=%v: %s", want, rec.Body.String())
		}
		if err := env.h.store.RecordOfficial("office", "tool", "1.0.0", "", "new"); err != nil {
			t.Fatal(err)
		}
	}
}
