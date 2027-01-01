package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/mod/semver"

	"github.com/yogasw/wick/pkg/entity"
	wickplugin "github.com/yogasw/wick/pkg/plugin"
)

// Catalog discovers connector plugins that are AVAILABLE to install from a
// single curated JSON file checked into the wick repo's default branch
// (raw.githubusercontent.com/yogasw/wick/master/plugins/plugins.json).
//
// This is deliberately NOT the GitHub Releases API: listing is a plain raw-file
// fetch, so it never hits the API rate limit and needs no token. The JSON
// carries, per plugin, the direct release download URL for each os/arch — the
// binary is pulled from the GitHub Release only when the user clicks Download.
type Catalog struct {
	url string
	ttl time.Duration
	hc  *http.Client

	mu        sync.Mutex
	etag      string
	cached    []Available
	fetchedAt time.Time
}

// Available is one installable connector surfaced by the catalog.
//
// Key vs Name mirrors connector.Meta: Key is the slug (= source folder = zip
// name = install dir = registry key — the one identity used for matching and
// install); Name is the free display string shown in the UI. Older catalog
// entries that only have "name" are tolerated: parseCatalog backfills Key from
// Name when Key is absent.
type Available struct {
	Shared     string            `json:"shared,omitempty"`
	ReleasedAt string            `json:"released_at,omitempty"`
	Tree       string            `json:"tree,omitempty"`
	ZipSHA256  map[string]string `json:"zip_sha256,omitempty"`

	Key         string `json:"key"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Version     string `json:"version"`
	// Kind is the plugin kind ("" = connector, the only kind older catalogs
	// carried). List is connector-only for legacy consumers; ListAll is kind-aware.
	Kind string `json:"kind,omitempty"`
	// DefaultTags are the plugin's Meta.DefaultTags, carried verbatim from the
	// released manifest — the SAME []entity.DefaultTag a built-in connector
	// declares. The app derives the category from them with connectorCategory,
	// exactly as for built-ins, so a plugin groups under its real category.
	DefaultTags []entity.DefaultTag `json:"default_tags,omitempty"`
	// Assets maps "<goos>/<goarch>" → direct download URL of the release zip.
	Assets map[string]string `json:"assets"`
}

// UnmarshalJSON supports both the legacy string asset and the current object
// carrying a URL and verification metadata. This listing uses only the URL;
// the installer reads the original index and verifies its asset metadata.
func (a *Available) UnmarshalJSON(raw []byte) error {
	type fields Available
	data := struct {
		*fields
		Assets map[string]json.RawMessage `json:"assets"`
	}{fields: (*fields)(a)}
	if err := json.Unmarshal(raw, &data); err != nil {
		return err
	}
	a.Assets = make(map[string]string, len(data.Assets))
	for platform, asset := range data.Assets {
		var url string
		if err := json.Unmarshal(asset, &url); err != nil {
			var metadata struct {
				ZipSHA256 string `json:"zip_sha256"`
				URL       string `json:"url"`
			}
			if err := json.Unmarshal(asset, &metadata); err != nil {
				return fmt.Errorf("parse catalog asset %q: %w", platform, err)
			}
			url = metadata.URL
			if metadata.ZipSHA256 != "" {
				if a.ZipSHA256 == nil {
					a.ZipSHA256 = map[string]string{}
				}
				a.ZipSHA256[platform] = metadata.ZipSHA256
			}
		}
		a.Assets[platform] = url
	}
	return nil
}

// AssetFor returns the download URL matching host (e.g. "linux/arm64"), or "".
func (a Available) AssetFor(host string) string { return a.Assets[host] }

// RevisionChanged compares only equal versions. Prefer the actual host archive:
// other platforms may have been rebuilt while this one stayed untouched.
func RevisionChanged(version, installed, sum, installedSum, tree, installedTree string) bool {
	if version == "" || strings.TrimPrefix(version, "v") != strings.TrimPrefix(installed, "v") {
		return false
	}
	if sum != "" {
		return !strings.EqualFold(sum, installedSum)
	}
	return tree != "" && tree != installedTree
}

// VersionNewer reports whether catalog version a is strictly newer than the
// installed version b, by semver. Versions may be bare ("1.4.2") or "v"-prefixed;
// both are normalized. Unparseable versions fall back to a plain string !=
// comparison so a malformed tag still surfaces *some* update hint rather than
// silently hiding one.
func VersionNewer(a, b string) bool {
	na, nb := "v"+strings.TrimPrefix(a, "v"), "v"+strings.TrimPrefix(b, "v")
	if semver.IsValid(na) && semver.IsValid(nb) {
		return semver.Compare(na, nb) > 0
	}
	return a != b && a != ""
}

// ComparableVersions reports whether both release labels have a semver ordering.
func ComparableVersions(a, b string) bool {
	return semver.IsValid("v"+strings.TrimPrefix(a, "v")) && semver.IsValid("v"+strings.TrimPrefix(b, "v"))
}

// VersionStrictlyNewer only permits a verified semver upgrade, not an
// unordered version label that the UI might still show as an update hint.
func VersionStrictlyNewer(a, b string) bool {
	na, nb := "v"+strings.TrimPrefix(a, "v"), "v"+strings.TrimPrefix(b, "v")
	return semver.IsValid(na) && semver.IsValid(nb) && semver.Compare(na, nb) > 0
}

const (
	// DefaultCatalogURL is the official Wick Marketplace index.
	DefaultCatalogURL     = "https://raw.githubusercontent.com/yogasw/wick/master/plugins/plugins.json"
	defaultCatalogTTL     = 15 * time.Minute
	catalogRequestTimeout = 20 * time.Second
)

// DefaultRegistry builds a Catalog from env overrides:
//
//	WICK_PLUGIN_CATALOG  full URL to plugins.json (default: wick repo master, plugins/plugins.json)
//
// Named DefaultRegistry for call-site compatibility with the earlier API.
func DefaultRegistry() *Catalog {
	url := os.Getenv("WICK_PLUGIN_CATALOG")
	if url == "" {
		url = DefaultCatalogURL
	}
	return &Catalog{
		url: url,
		ttl: defaultCatalogTTL,
		hc:  &http.Client{Timeout: catalogRequestTimeout},
	}
}

// URL is the plugins.json this catalog reads (shown as the official source).
func (c *Catalog) URL() string { return c.url }

// FetchedAt is when the catalog was last fetched or revalidated; zero before
// the first List.
func (c *Catalog) FetchedAt() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.fetchedAt
}

// Invalidate forces the next catalog request to revalidate with the origin.
func (c *Catalog) Invalidate() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fetchedAt = time.Time{}
}

// List returns every installable connector from the catalog JSON. Served from
// cache while the TTL is fresh; otherwise a conditional GET (ETag) reuses the
// cache on a 304.
func (c *Catalog) List(ctx context.Context) ([]Available, error) {
	all, err := c.ListAll(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Available, 0, len(all))
	for _, a := range all {
		if wickplugin.NormalizeKind(a.Kind) == wickplugin.KindConnector {
			out = append(out, a)
		}
	}
	return out, nil
}

// ListAll returns all supported kinds for the unified marketplace.
func (c *Catalog) ListAll(ctx context.Context) ([]Available, error) {
	c.mu.Lock()
	if c.cached != nil && time.Since(c.fetchedAt) < c.ttl {
		out := append([]Available(nil), c.cached...)
		c.mu.Unlock()
		return out, nil
	}
	etag := c.etag
	c.mu.Unlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url, nil)
	if err != nil {
		return nil, err
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("catalog fetch: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotModified {
		c.mu.Lock()
		c.fetchedAt = time.Now()
		out := append([]Available(nil), c.cached...)
		c.mu.Unlock()
		return out, nil
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("catalog %s: status %d: %s", c.url, resp.StatusCode, strings.TrimSpace(string(body)))
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20)) // 1 MiB cap
	if err != nil {
		return nil, fmt.Errorf("read catalog: %w", err)
	}
	avail, err := parseCatalogAll(raw)
	if err != nil {
		return nil, err
	}

	c.mu.Lock()
	c.cached = avail
	c.etag = resp.Header.Get("ETag")
	c.fetchedAt = time.Now()
	out := append([]Available(nil), avail...)
	c.mu.Unlock()
	return out, nil
}

// Resolve returns the arch-matching download URL for the named connector. host
// defaults to the current runtime when empty.
func (c *Catalog) Resolve(ctx context.Context, name, host string) (Available, string, error) {
	return c.ResolveKind(ctx, name, host, wickplugin.KindConnector)
}

// ResolveAny includes tools, jobs and services in the unified catalog.
func (c *Catalog) ResolveAny(ctx context.Context, name, host string) (Available, string, error) {
	return c.resolve(ctx, name, host, "")
}

// ResolveKind resolves an exact slug and plugin kind in the official catalog.
func (c *Catalog) ResolveKind(ctx context.Context, name, host, kind string) (Available, string, error) {
	return c.resolve(ctx, name, host, kind)
}

// resolve looks the slug up in the unified catalog; an empty kind matches any kind.
func (c *Catalog) resolve(ctx context.Context, name, host, kind string) (Available, string, error) {
	if host == "" {
		host = runtime.GOOS + "/" + runtime.GOARCH
	}
	list, err := c.ListAll(ctx)
	if err != nil {
		return Available{}, "", err
	}
	for _, a := range list {
		if a.Key != name || (kind != "" && wickplugin.NormalizeKind(a.Kind) != kind) {
			continue
		}
		url := a.AssetFor(host)
		if url == "" {
			return a, "", fmt.Errorf("%q v%s has no build for %s (available: %s)", name, a.Version, host, archList(a))
		}
		return a, url, nil
	}
	if kind == "" {
		return Available{}, "", fmt.Errorf("plugin %q not found in catalog", name)
	}
	return Available{}, "", fmt.Errorf("%s plugin not found in catalog", kind)
}

// parseCatalog parses the plugins.json array, skipping malformed entries and
// sorting by name for a stable render order.
func parseCatalog(raw []byte) ([]Available, error) {
	all, err := parseCatalogAll(raw)
	if err != nil {
		return nil, err
	}
	out := make([]Available, 0, len(all))
	for _, a := range all {
		if wickplugin.NormalizeKind(a.Kind) == wickplugin.KindConnector {
			out = append(out, a)
		}
	}
	return out, nil
}

func parseCatalogAll(raw []byte) ([]Available, error) {
	var entries []Available
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil, fmt.Errorf("parse plugins.json: %w", err)
	}
	out := make([]Available, 0, len(entries))
	for _, a := range entries {
		// Key is the identity. Backfill from Name for older entries that only
		// carried "name"; backfill Name from Key so the UI always has a label.
		if a.Key == "" {
			a.Key = a.Name
		}
		if a.Name == "" {
			a.Name = a.Key
		}
		if a.Key == "" {
			continue // neither → unusable
		}
		if a.Kind != "" && wickplugin.NormalizeKind(a.Kind) != a.Kind {
			continue // unknown kinds must not silently become connectors
		}
		if a.Assets == nil {
			a.Assets = map[string]string{}
		}
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

func archList(a Available) string {
	if len(a.Assets) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(a.Assets))
	for oa := range a.Assets {
		parts = append(parts, oa)
	}
	sort.Strings(parts)
	return strings.Join(parts, ", ")
}
