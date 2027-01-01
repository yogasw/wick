package source

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	connplugin "github.com/yogasw/wick/internal/connectors/plugin"
	"github.com/yogasw/wick/internal/entity"
	wickplugin "github.com/yogasw/wick/pkg/plugin"
)

var marketplaceVersion = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,79}$`)

// InstallMarketplaceRelease installs a compatible catalog release or the
// specific requested version. With current set, the default is a strict
// upgrade; an explicit version may intentionally roll back.
func (m *Manager) InstallMarketplaceRelease(ctx context.Context, officialURL, sourceID, key, kind, version, current, actor string) (Installed, error) {
	ctx, release, err := m.LockMutation(ctx)
	if err != nil {
		return Installed{}, err
	}
	defer release()
	if version != "" && !marketplaceVersion.MatchString(version) {
		return Installed{}, fmt.Errorf("invalid release version %q", version)
	}
	entries, src, err := m.marketplaceReleaseEntries(ctx, officialURL, sourceID)
	if err != nil {
		return Installed{}, err
	}
	next, err := m.selectMarketplaceRelease(ctx, entries, src, officialURL, key, kind, version, current)
	if err != nil {
		return Installed{}, err
	}
	previous, err := m.checkInstallKind(&next)
	if err != nil {
		return Installed{}, err
	}
	in, err := m.Client.InstallEntry(ctx, src, next, m.Install)
	if err != nil {
		m.audit(entity.PluginAudit{Actor: actor, Action: "install.fail", SourceID: sourceID, Key: key, FromVersion: previous, ToVersion: next.Version, Detail: err.Error()})
		return Installed{}, err
	}
	if src != nil {
		m.recordInstall(ctx, in, sourceID, previous, actor)
	} else {
		action := "install"
		if previous != "" {
			action = "update"
		}
		m.record(ctx, in, "", connplugin.OriginOfficial, action, previous, actor)
	}
	return in, nil
}

func (m *Manager) marketplaceReleaseEntries(ctx context.Context, officialURL, sourceID string) ([]Entry, *entity.PluginSource, error) {
	if sourceID == "" {
		res, err := m.Client.Fetch(ctx, &entity.PluginSource{Type: TypeURL, URL: officialURL}, "")
		return res.Entries, nil, err
	}
	src, err := m.Get(sourceID)
	if err != nil {
		return nil, nil, err
	}
	if !src.Enabled {
		return nil, nil, fmt.Errorf("plugin source is disabled")
	}
	return Entries(src), src, nil
}

func (m *Manager) selectMarketplaceRelease(ctx context.Context, entries []Entry, src *entity.PluginSource, officialURL, key, kind, version, current string) (Entry, error) {
	var next Entry
	st, _ := connplugin.NewStateStore(m.DB).Get(key)
	var known, exact bool
	for _, e := range entries {
		if e.Key != key || wickplugin.NormalizeKind(e.Kind) != kind {
			continue
		}
		known = true
		if version != "" && !sameReleaseVersion(e.Version, version) {
			continue
		}
		exact = true
		asset := e.Assets[HostOSArch()]
		if asset.URL == "" {
			continue
		}
		if current != "" && sameReleaseVersion(e.Version, current) {
			if !connplugin.RevisionChanged(e.Version, current, asset.ZipSHA256, st.InstalledZipSHA256, e.Tree, st.InstalledTree) {
				continue
			}
		} else if version == "" && current != "" && !connplugin.VersionStrictlyNewer(e.Version, current) {
			continue
		}
		if next.Key == "" || connplugin.VersionStrictlyNewer(e.Version, next.Version) ||
			(connplugin.ComparableVersions(e.Version, e.Version) && !connplugin.ComparableVersions(next.Version, next.Version)) {
			next = e
		}
	}
	if next.Key != "" {
		next.Kind = kind
		return next, nil
	}
	if version != "" {
		if current != "" && sameReleaseVersion(current, version) {
			return Entry{}, fmt.Errorf("%s %q is already at version %s", kind, key, current)
		}
		if exact {
			return Entry{}, fmt.Errorf("%s %q version %s has no build for %s", kind, key, version, HostOSArch())
		}
		historical := src
		// An overridden index is not the Wick repository. Only use the
		// official release history for a package present in the official index.
		if src == nil && known && officialURL == connplugin.DefaultCatalogURL {
			historical = &entity.PluginSource{Type: TypeGitHub, Owner: "yogasw", Repo: "wick"}
		}
		if historical != nil && historical.Type == TypeGitHub {
			return m.Client.fetchMarketplaceVersion(ctx, historical, key, kind, version)
		}
		return Entry{}, fmt.Errorf("%s %q version %s is not available from this source", kind, key, version)
	}
	if !known {
		return Entry{}, fmt.Errorf("%s %q is not offered by this source", kind, key)
	}
	if current != "" {
		return Entry{}, fmt.Errorf("no newer compatible %s release for %q; specify version to select an exact release", kind, key)
	}
	return Entry{}, fmt.Errorf("no compatible %s release for %q on %s", kind, key, HostOSArch())
}

func (c *Client) fetchMarketplaceVersion(ctx context.Context, src *entity.PluginSource, key, kind, version string) (Entry, error) {
	if !keyAllowed(src.KeyFilter, key) {
		return Entry{}, fmt.Errorf("plugin %q is excluded by the source filter", key)
	}
	tag := key + "/v" + strings.TrimPrefix(version, "v")
	u := fmt.Sprintf("%s/repos/%s/%s/releases/tags/%s", c.api(), src.Owner, src.Repo, url.PathEscape(tag))
	body, _, _, err := c.get(ctx, src, u, "", "application/vnd.github+json")
	if err != nil {
		var status *StatusError
		if errors.As(err, &status) && status.Code == http.StatusNotFound {
			return Entry{}, fmt.Errorf("release %s is not available from this GitHub source", tag)
		}
		return Entry{}, err
	}
	var r ghRelease
	if err := json.Unmarshal(body, &r); err != nil {
		return Entry{}, fmt.Errorf("parse release %s: %w", tag, err)
	}
	if r.TagName != tag || r.Draft || (r.Prerelease && !src.AllowPrerelease) {
		return Entry{}, fmt.Errorf("release %s is not permitted by this source", tag)
	}
	e, err := c.releaseEntry(ctx, src, key, strings.TrimPrefix(version, "v"), r)
	if err != nil {
		return Entry{}, err
	}
	if !sameReleaseVersion(e.Version, version) || (e.Kind != "" && wickplugin.NormalizeKind(e.Kind) != kind) {
		return Entry{}, fmt.Errorf("published manifest does not match %s %q version %s", kind, key, version)
	}
	if e.Assets[HostOSArch()].URL == "" {
		return Entry{}, fmt.Errorf("release %s has no build for %s", tag, HostOSArch())
	}
	e.Kind = kind
	return e, nil
}

func sameReleaseVersion(a, b string) bool {
	return a == b || (connplugin.ComparableVersions(a, b) && strings.TrimPrefix(a, "v") == strings.TrimPrefix(b, "v"))
}
