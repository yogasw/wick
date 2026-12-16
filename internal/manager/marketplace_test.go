package manager

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	connplugin "github.com/yogasw/wick/internal/connectors/plugin"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/login"
	"github.com/yogasw/wick/internal/plugins/source"
	wickplugin "github.com/yogasw/wick/pkg/plugin"
)

func TestMarketplaceInstallRejectsInvalidOrInstalled(t *testing.T) {
	sh := newSourcesHandler(t)
	h := NewPluginsHandler(sh.Sources.DB).SetSources(sh)
	ctx := login.WithUser(context.Background(), &entity.User{ID: "admin", Role: entity.RoleAdmin, Approved: true}, nil)
	writePlugin(t, wickplugin.KindConnector, "slack", "1.0.0")

	for _, tc := range []struct {
		ctx              context.Context
		key, kind, error string
	}{
		{context.Background(), "slack", "connector", "requires an admin"},
		{ctx, "https://example.com/slack.zip", "connector", "plugin key"},
		{ctx, "slack", "", "unknown plugin kind"},
		{ctx, "slack", "connector", "already installed"},
		{ctx, "slack", "tool", "another plugin kind"},
	} {
		if _, err := h.MarketplaceInstall(tc.ctx, tc.key, tc.kind, ""); err == nil || !strings.Contains(err.Error(), tc.error) {
			t.Errorf("%s (%s): error = %v, want %q", tc.key, tc.kind, err, tc.error)
		}
	}
}

func TestMarketplaceListUsesAllKindsAndSeparatesInstalled(t *testing.T) {
	sh := newSourcesHandler(t)
	cat := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"key": "slack", "kind": "connector", "version": "2.0.0"},
			{"key": "office", "kind": "tool", "version": "1.0.0"},
			{"key": "cleanup", "kind": "job", "version": "1.0.0"},
			{"key": "relay", "kind": "service", "version": "1.0.0", "assets": map[string]string{source.HostOSArch(): "https://dl.example.test/relay.zip"}},
		})
	}))
	defer cat.Close()
	t.Setenv("WICK_PLUGIN_CATALOG", cat.URL+"/plugins.json")
	h := NewPluginsHandler(sh.Sources.DB).SetSources(sh)
	writePlugin(t, wickplugin.KindConnector, "slack", "1.0.0")
	ctx := login.WithUser(context.Background(), &entity.User{Role: entity.RoleAdmin, Approved: true}, nil)
	entry, err := json.Marshal([]source.Entry{{Key: "configured-slack", Kind: "connector", Version: "1.0.0"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := sh.Sources.DB.Create(&entity.PluginSource{
		ID: "configured", Name: "Configured GitHub", Type: source.TypeGitHub,
		Owner: "example", Repo: "plugins", Enabled: true, IndexJSON: string(entry),
	}).Error; err != nil {
		t.Fatal(err)
	}

	out, err := h.MarketplaceCatalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := out.(marketplaceCatalog)
	if got.RegistryError != "" || len(got.Catalog) != 4 || len(got.Available) != 3 ||
		len(got.Installed) != 1 || !got.Installed[0].UpdateAvailable {
		t.Fatalf("catalog state: %+v", got)
	}
	if len(got.SourceAvailable) != 1 || got.SourceAvailable[0].SourceID != "configured" {
		t.Fatalf("configured source entries: %+v", got.SourceAvailable)
	}
	if _, err := h.MarketplaceInstall(ctx, "configured-slack", "tool", "configured"); err == nil || !strings.Contains(err.Error(), "not offered") {
		t.Fatalf("wrong configured-source kind: %v", err)
	}

	for _, p := range got.Available {
		if p.Key == "slack" || (p.Key == "relay" && !p.ArchOK) {
			t.Fatalf("incorrect available state: %+v", p)
		}
	}
}

func TestMarketplaceLifecycleWithPublishedConnector(t *testing.T) {
	sh := newSourcesHandler(t)
	first, next := "1.2.3", "1.2.4"
	var advertised atomic.Int32
	archives := [][]byte{marketplaceTestArchive(t, first), marketplaceTestArchive(t, next)}
	versions := []string{first, next}
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	defer srv.Close()
	mux.HandleFunc("/plugins.json", func(w http.ResponseWriter, _ *http.Request) {
		i := advertised.Load()
		_ = json.NewEncoder(w).Encode([]map[string]any{{
			"key": "slack", "kind": "connector", "version": versions[i],
			"assets": map[string]any{source.HostOSArch(): map[string]string{
				"url": fmt.Sprintf("%s/slack/%d", srv.URL, i), "zip_sha256": fmt.Sprintf("%x", sha256.Sum256(archives[i])),
			}},
		}})
	})
	for i, archive := range archives {
		mux.HandleFunc(fmt.Sprintf("/slack/%d", i), func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(archive)
		})
	}
	t.Setenv("WICK_PLUGIN_CATALOG", srv.URL+"/plugins.json")
	h := NewPluginsHandler(sh.Sources.DB).SetSources(sh)
	ctx := login.WithUser(context.Background(), &entity.User{ID: "admin", Email: "admin@example.test", Role: entity.RoleAdmin, Approved: true}, nil)

	out, err := h.MarketplaceInstall(ctx, "slack", "connector", "")
	if err != nil {
		t.Fatal(err)
	}
	got := out.(map[string]any)
	if got["installed"] != "slack" || got["version"] != "1.2.3" {
		t.Fatalf("installed: %+v", got)
	}
	st, ok := h.store.Get("slack")
	if !ok || st.Origin != connplugin.OriginOfficial {
		t.Fatalf("plugin origin: %+v", st)
	}
	if _, err := h.MarketplaceInstall(ctx, "slack", "connector", ""); err == nil || !strings.Contains(err.Error(), "already installed") {
		t.Fatalf("second install: %v", err)
	}
	if _, err := h.MarketplaceUpdate(ctx, "slack", "connector", first); err == nil || !strings.Contains(err.Error(), "no newer") {
		t.Fatalf("updating to same version: %v", err)
	}
	advertised.Store(1)
	h.registry.Invalidate()
	out, err = h.MarketplaceCatalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	releases := out.(marketplaceCatalog).Releases
	if len(releases) != 1 || !releases[0].CanUpdate || releases[0].CanInstall ||
		releases[0].InstalledVersion != first || releases[0].ReleaseVersion != next {
		t.Fatalf("expected an update in catalog: %+v", releases)
	}
	out, err = h.MarketplaceUpdate(ctx, "slack", "connector", first)
	if err != nil || out.(map[string]any)["version"] != next {
		t.Fatalf("update: %+v %v", out, err)
	}
	if _, err := h.MarketplaceUninstall(ctx, "slack", "connector", first); err == nil || !strings.Contains(err.Error(), "version changed") {
		t.Fatalf("stale uninstall: %v", err)
	}
	if _, err := h.MarketplaceUninstall(ctx, "slack", "connector", next); err != nil {
		t.Fatal(err)
	}
	out, err = h.MarketplaceCatalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	releases = out.(marketplaceCatalog).Releases
	if len(releases) != 1 || !releases[0].CanInstall || releases[0].CanUpdate {
		t.Fatalf("expected installable after uninstall: %+v", releases)
	}
}

func marketplaceTestArchive(t *testing.T, version string) []byte {
	t.Helper()
	binary := []byte("test plugin fixture")
	manifest, err := json.Marshal(map[string]any{
		"schema_version": 1, "kind": "connector", "version": version,
		"proto_version": wickplugin.ProtoVersion, "entry": "slack",
		"os_arch": []string{source.HostOSArch()}, "sha256": fmt.Sprintf("%x", sha256.Sum256(binary)),
		"module": map[string]any{"meta": map[string]string{"key": "slack", "name": "Slack"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	zw := zip.NewWriter(&archive)
	for name, contents := range map[string][]byte{"slack": binary, "plugin.json": manifest} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(contents); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return archive.Bytes()
}
