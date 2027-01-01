package manager

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
		if _, err := h.MarketplaceInstall(tc.ctx, tc.key, tc.kind, "", ""); err == nil || !strings.Contains(err.Error(), tc.error) {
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
	if _, err := h.MarketplaceInstall(ctx, "configured-slack", "tool", "configured", ""); err == nil || !strings.Contains(err.Error(), "not offered") {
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
		current := advertised.Load()
		ids := []int32{current}
		if current > 1 {
			ids = []int32{0, 1}
		}
		rows := []map[string]any{}
		for _, i := range ids {
			rows = append(rows, map[string]any{
				"key": "slack", "kind": "connector", "version": versions[i],
				"assets": map[string]any{source.HostOSArch(): map[string]string{
					"url": fmt.Sprintf("%s/slack/%d", srv.URL, i), "zip_sha256": fmt.Sprintf("%x", sha256.Sum256(archives[i])),
				}},
			})
		}
		_ = json.NewEncoder(w).Encode(rows)
	})
	for i, archive := range archives {
		mux.HandleFunc(fmt.Sprintf("/slack/%d", i), func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(archive)
		})
	}
	t.Setenv("WICK_PLUGIN_CATALOG", srv.URL+"/plugins.json")
	h := NewPluginsHandler(sh.Sources.DB).SetSources(sh)
	ctx := login.WithUser(context.Background(), &entity.User{ID: "admin", Email: "admin@example.test", Role: entity.RoleAdmin, Approved: true}, nil)

	out, err := h.MarketplaceInstall(ctx, "slack", "connector", "", "")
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
	if _, err := h.MarketplaceInstall(ctx, "slack", "connector", "", ""); err == nil || !strings.Contains(err.Error(), "already installed") {
		t.Fatalf("second install: %v", err)
	}
	if _, err := h.MarketplaceUpdate(ctx, "slack", "connector", ""); err == nil || !strings.Contains(err.Error(), "no newer") {
		t.Fatalf("updating to same version: %v", err)
	}
	// Simulate a previous build of the same version installed locally.
	if err := h.store.RecordOfficial("slack", "connector", first, "old-hash", ""); err != nil {
		t.Fatal(err)
	}
	h.registry.Invalidate()
	result, err := h.MarketplaceCatalog(ctx)
	if err != nil || !result.(marketplaceCatalog).Releases[0].CanUpdate {
		t.Fatalf("revision not offered: %+v %v", result, err)
	}
	if _, err = h.MarketplaceUpdate(ctx, "slack", "connector", first); err != nil {
		t.Fatal(err)
	}
	if _, err = h.MarketplaceUpdate(ctx, "slack", "connector", ""); err == nil {
		t.Fatal("same archive offered twice")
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
	out, err = h.MarketplaceUpdate(ctx, "slack", "connector", "")
	if err != nil || out.(map[string]any)["version"] != next {
		t.Fatalf("update: %+v %v", out, err)
	}
	if _, err := h.MarketplaceUpdate(ctx, "slack", "connector", "8.0.0"); err == nil || !strings.Contains(err.Error(), "not available") {
		t.Fatalf("missing explicit version was not refused: %v", err)
	}
	if _, err := h.MarketplaceUninstall(ctx, "slack", "connector"); err != nil {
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
	advertised.Store(2)
	out, err = h.MarketplaceInstall(ctx, "slack", "connector", "", "v"+first)
	if err != nil || out.(map[string]any)["version"] != first {
		t.Fatalf("pin older release at install: %+v %v", out, err)
	}
	out, err = h.MarketplaceUpdate(ctx, "slack", "connector", next)
	if err != nil || out.(map[string]any)["version"] != next {
		t.Fatalf("pin release at update: %+v %v", out, err)
	}
	out, err = h.MarketplaceUpdate(ctx, "slack", "connector", first)
	if err != nil || out.(map[string]any)["version"] != first {
		t.Fatalf("explicit rollback: %+v %v", out, err)
	}
}

func marketplaceTestArchive(t *testing.T, version string) []byte {
	t.Helper()
	return marketplaceTestArchiveKind(t, "connector", version)
}

func marketplaceTestArchiveKind(t *testing.T, kind, version string) []byte {
	t.Helper()
	binary := []byte("test plugin fixture")
	manifest, err := json.Marshal(map[string]any{
		"schema_version": 1, "kind": kind, "version": version,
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

func TestConcurrentMarketplaceAndSourceInstallCannotOverwriteKind(t *testing.T) {
	sh := newSourcesHandler(t)
	connectorZip := marketplaceTestArchiveKind(t, "connector", "1.0.0")
	toolZip := marketplaceTestArchiveKind(t, "tool", "2.0.0")
	hit, unblock := make(chan struct{}), make(chan struct{})
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	defer srv.Close()
	// Also release the HTTP handler on test failure.
	defer func() {
		select {
		case <-unblock:
		default:
			close(unblock)
		}
	}()
	mux.HandleFunc("/connector.zip", func(w http.ResponseWriter, _ *http.Request) {
		close(hit)
		<-unblock
		_, _ = w.Write(connectorZip)
	})
	mux.HandleFunc("/tool.zip", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(toolZip)
	})
	mux.HandleFunc("/plugins.json", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]source.Entry{{
			Key: "slack", Kind: "connector", Version: "1.0.0",
			Assets: map[string]source.Asset{source.HostOSArch(): {URL: srv.URL + "/connector.zip"}},
		}})
	})
	entry, err := json.Marshal([]source.Entry{{
		Key: "slack", Kind: "tool", Version: "2.0.0",
		Assets: map[string]source.Asset{source.HostOSArch(): {URL: srv.URL + "/tool.zip"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := sh.Sources.DB.Create(&entity.PluginSource{
		ID: "existing-source", Name: "Configured source", Type: source.TypeURL, URL: srv.URL,
		Enabled: true, IndexJSON: string(entry),
	}).Error; err != nil {
		t.Fatal(err)
	}
	t.Setenv("WICK_PLUGIN_CATALOG", srv.URL+"/plugins.json")
	h := NewPluginsHandler(sh.Sources.DB).SetSources(sh)
	ctx := login.WithUser(context.Background(), &entity.User{ID: "admin", Email: "admin@example.test", Role: entity.RoleAdmin, Approved: true}, nil)
	done := make(chan error, 1)
	go func() {
		_, err := h.MarketplaceInstall(ctx, "slack", "connector", "", "")
		done <- err
	}()
	select {
	case <-hit:
	case err := <-done:
		t.Fatalf("marketplace install finished before reaching the held download: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("marketplace install did not start")
	}

	// This is the entry point used by the Admin source install route. While
	// Marketplace owns the key it must wait, not download the competing tool.
	wait, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if _, err := sh.Sources.InstallFromSource(wait, "existing-source", "slack", "admin", nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("concurrent source install did not wait: %v", err)
	}
	close(unblock)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := sh.Sources.InstallFromSource(ctx, "existing-source", "slack", "admin", nil); err == nil || !strings.Contains(err.Error(), "another plugin kind") {
		t.Fatalf("competing kind was not refused after the first install: %v", err)
	}
	st, ok := h.store.Get("slack")
	if !ok || st.Kind != "connector" || st.InstalledVersion != "1.0.0" {
		t.Fatalf("unexpected installed state: %+v", st)
	}
}
