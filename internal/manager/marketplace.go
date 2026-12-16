package manager

import (
	"context"
	"errors"
	"fmt"
	"slices"

	connplugin "github.com/yogasw/wick/internal/connectors/plugin"
	"github.com/yogasw/wick/internal/login"
	"github.com/yogasw/wick/internal/plugins/source"
	wickplugin "github.com/yogasw/wick/pkg/plugin"
)

type marketplaceCatalog struct {
	pluginsListResponse
	Releases        []marketplaceRelease `json:"releases"`
	SourceAvailable []availableView      `json:"source_available"`
	SourceError     string               `json:"source_error,omitempty"`
}

// MarketplaceCatalog returns the same all-kinds catalog and install state as Admin → Plugins.
func (h *PluginsHandler) MarketplaceCatalog(ctx context.Context) (any, error) {
	if u := login.GetUser(ctx); u == nil || !u.IsAdmin() {
		return nil, fmt.Errorf("marketplace administration requires an admin")
	}
	out := marketplaceCatalog{pluginsListResponse: h.listMarketplace(ctx, true), SourceAvailable: []availableView{}}
	if h.sources != nil && h.sources.Sources != nil {
		available, err := h.sources.listAvailable()
		if err != nil {
			out.SourceError = "could not list configured plugin sources"
		} else {
			out.SourceAvailable = available
		}
	}
	out.Releases = h.marketplaceReleases(out)
	return out, nil
}

// MarketplaceInstall installs an uninstalled release from the official registry
// or an enabled, admin-configured Marketplace source.
// It never accepts an external URL and does not update or republish a plugin.
func (h *PluginsHandler) MarketplaceInstall(ctx context.Context, key, kind, sourceID string) (any, error) {
	u := login.GetUser(ctx)
	if u == nil || !u.IsAdmin() {
		return nil, fmt.Errorf("marketplace administration requires an admin")
	}
	if err := wickplugin.ValidateKey(key); err != nil {
		return nil, err
	}
	if !slices.Contains(wickplugin.Kinds, kind) {
		return nil, fmt.Errorf("unknown plugin kind %q", kind)
	}
	if h.sources == nil || h.sources.Sources == nil {
		return nil, fmt.Errorf("plugin source manager unavailable")
	}
	// Serialize this check and install with the Admin Marketplace install/update.
	h.marketplaceMu.Lock()
	defer h.marketplaceMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := h.checkMarketplaceTarget(key, kind, true); err != nil {
		return nil, err
	}
	installer := h.sources.Sources
	var in source.Installed
	var err error
	if sourceID != "" && sourceID != "official" {
		in, err = installer.InstallMarketplaceSource(ctx, sourceID, key, kind, u.Email)
	} else {
		in, err = installer.InstallFromIndex(ctx, h.registry.URL(), key, kind, u.Email)
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "installed": in.Key, "kind": in.Kind, "version": in.Version}, nil
}

var errMarketplaceKindConflict = errors.New("another plugin kind already uses this key")

func (h *PluginsHandler) checkMarketplaceTarget(key, kind string, onlyNew bool) error {
	if st, ok := h.store.Get(key); ok && st.InstalledVersion != "" && stateKind(st) != kind {
		return errMarketplaceKindConflict
	}
	for _, installedKind := range wickplugin.Kinds {
		if installedKind == kind && !onlyNew {
			continue
		}
		dir := connplugin.KindDir(installedKind)
		if installedKind == wickplugin.KindConnector {
			dir = h.dir
		}
		found, err := connplugin.ScanKind(dir, installedKind)
		if err != nil {
			if onlyNew {
				return fmt.Errorf("check installed %s plugins: %w", installedKind, err)
			}
			continue
		}
		for _, plugin := range found {
			if plugin.Key != key {
				continue
			}
			if installedKind != kind {
				return errMarketplaceKindConflict
			}
			return fmt.Errorf("%s plugin %q is already installed", kind, key)
		}
	}
	return nil
}
