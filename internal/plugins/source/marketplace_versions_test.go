package source

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yogasw/wick/internal/entity"
)

func TestMarketplaceSelectsNewestCompatibleRelease(t *testing.T) {
	m := &Manager{}
	asset := map[string]Asset{HostOSArch(): {URL: "https://example.test/build.zip"}}
	entries := []Entry{
		{Key: "example", Kind: "job", Version: "2.0.0"},
		{Key: "example", Kind: "job", Version: "1.4.0-beta.1", Assets: asset},
		{Key: "example", Kind: "job", Version: "1.2.0", Assets: asset},
		{Key: "example", Kind: "job", Version: "latest", Assets: asset},
	}
	got, err := m.selectMarketplaceRelease(t.Context(), entries, nil, "", "example", "job", "", "1.0.0")
	if err != nil || got.Version != "1.4.0-beta.1" {
		t.Fatalf("newest compatible: %+v, %v", got, err)
	}
	if _, err := m.selectMarketplaceRelease(t.Context(), entries, nil, "", "example", "job", "2.0.0", "1.0.0"); err == nil || !strings.Contains(err.Error(), "no build") {
		t.Fatalf("exact incompatible release: %v", err)
	}
	if got, err := m.selectMarketplaceRelease(t.Context(), entries, nil, "", "example", "job", "latest", "1.0.0"); err != nil || got.Version != "latest" {
		t.Fatalf("exact unordered version: %+v, %v", got, err)
	}
}

func TestMarketplaceInstallsHistoricalGitHubRelease(t *testing.T) {
	key, version := "fixture", "1.0.0"
	zip, hash := buildZip(t, key, "connector", version)
	asset := zipName(key, version)
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	defer srv.Close()
	releasePath := "/repos/acme/plugins/releases/tags/"
	mux.HandleFunc(releasePath, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != "/repos/acme/plugins/releases/tags/fixture%2Fv1.0.0" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(ghRelease{TagName: key + "/v" + version, Assets: []ghAsset{
			{Name: "plugins.json", DownloadURL: srv.URL + "/download/plugins.json"},
			{Name: asset, DownloadURL: srv.URL + "/download/" + asset},
		}})
	})
	mux.HandleFunc("/download/plugins.json", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]Entry{{Key: key, Kind: "connector", Version: version,
			Assets: map[string]Asset{HostOSArch(): {URL: asset, ZipSHA256: hash}}}})
	})
	mux.HandleFunc("/download/"+asset, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(zip)
	})

	m := &Manager{DB: newDB(t), Client: &Client{GitHubAPI: srv.URL}, Install: tmpRoot(t)}
	cached, err := json.Marshal([]Entry{{Key: key, Kind: "connector", Version: "2.0.0"}})
	if err != nil {
		t.Fatal(err)
	}
	src := entity.PluginSource{ID: "source", Name: "acme/plugins", Type: TypeGitHub, Owner: "acme", Repo: "plugins", Enabled: true, IndexJSON: string(cached)}
	if err := m.DB.Create(&src).Error; err != nil {
		t.Fatal(err)
	}
	in, err := m.InstallMarketplaceRelease(context.Background(), "", src.ID, key, "connector", "v"+version, "", "admin")
	if err != nil || in.Version != version || in.ZipSHA256 != hash {
		t.Fatalf("historical release install: %+v, %v", in, err)
	}
	if _, err := m.InstallMarketplaceRelease(t.Context(), "", src.ID, key, "connector", "9.0.0", version, "admin"); err == nil || !strings.Contains(err.Error(), "not available") {
		t.Fatalf("missing tag replaced the installed package: %v", err)
	}
	if got := m.installedVersions()[key][1]; got != version {
		t.Fatalf("missing tag changed installed version: %s", got)
	}
}
