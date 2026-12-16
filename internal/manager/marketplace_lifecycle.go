package manager

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"

	connplugin "github.com/yogasw/wick/internal/connectors/plugin"
	"github.com/yogasw/wick/internal/login"
	wickplugin "github.com/yogasw/wick/pkg/plugin"
)

var (
	errPluginAbsent  = errors.New("plugin not installed")
	errPluginBuiltin = errors.New("built-in, not a plugin: it cannot be uninstalled")
)

func marketplaceTarget(ctx context.Context, key, kind, version string) error {
	if u := login.GetUser(ctx); u == nil || !u.IsAdmin() {
		return fmt.Errorf("marketplace administration requires an admin")
	}
	if err := wickplugin.ValidateKey(key); err != nil {
		return err
	}
	if !slices.Contains(wickplugin.Kinds, kind) {
		return fmt.Errorf("unknown plugin kind %q", kind)
	}
	if version == "" {
		return fmt.Errorf("installed_version is required; list plugins first")
	}
	return nil
}

// MarketplaceUpdate upgrades an installed plugin only from its recorded source.
func (h *PluginsHandler) MarketplaceUpdate(ctx context.Context, key, kind, version string) (any, error) {
	if err := marketplaceTarget(ctx, key, kind, version); err != nil {
		return nil, err
	}
	if h.sources == nil || h.sources.Sources == nil {
		return nil, fmt.Errorf("plugin source manager unavailable")
	}
	h.marketplaceMu.Lock()
	defer h.marketplaceMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	_, found, err := h.findInstalledPlugin(key, kind, version)
	if err != nil {
		return nil, err
	}
	st, ok := h.store.Get(key)
	if !ok || stateKind(st) != kind || (st.SourceID == "" && st.Origin != connplugin.OriginOfficial) {
		return nil, fmt.Errorf("plugin has no recorded Marketplace source")
	}
	in, err := h.sources.Sources.UpdateMarketplace(ctx, h.registry.URL(), st.SourceID, key, kind, found.Manifest.Version, login.GetUser(ctx).Email)
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "updated": in.Key, "kind": in.Kind, "previous_version": version, "version": in.Version}, nil
}

// MarketplaceUninstall removes a named package with a matching installed version,
// stopping its runtime and retaining configuration for a reinstall.
func (h *PluginsHandler) MarketplaceUninstall(ctx context.Context, key, kind, version string) (any, error) {
	if err := marketplaceTarget(ctx, key, kind, version); err != nil {
		return nil, err
	}
	return h.uninstallPlugin(ctx, key, kind, version)
}

func (h *PluginsHandler) findInstalledPlugin(key, want, version string) (string, connplugin.Found, error) {
	for _, kind := range wickplugin.Kinds {
		if want != "" && want != kind {
			continue
		}
		dir := connplugin.KindDir(kind)
		if kind == wickplugin.KindConnector {
			dir = h.dir
		}
		found, err := connplugin.ScanKind(dir, kind)
		if err != nil {
			return "", connplugin.Found{}, err
		}
		for _, f := range found {
			if f.Key != key {
				continue
			}
			if version != "" && f.Manifest.Version != version {
				return "", connplugin.Found{}, fmt.Errorf("installed version changed to %q; list plugins again", f.Manifest.Version)
			}
			return kind, f, nil
		}
	}
	if h.builtin != nil && h.builtin(key) {
		return "", connplugin.Found{}, errPluginBuiltin
	}
	return "", connplugin.Found{}, errPluginAbsent
}

func (h *PluginsHandler) uninstallPlugin(ctx context.Context, key, want, version string) (any, error) {
	h.marketplaceMu.Lock()
	defer h.marketplaceMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	kind, found, err := h.findInstalledPlugin(key, want, version)
	if err != nil {
		return nil, err
	}
	if h.unload != nil {
		h.unload(ctx, kind, key)
	}
	if err := os.RemoveAll(found.Dir); err != nil {
		return nil, err
	}
	err = h.store.ClearInstalled(key)
	h.reload(ctx)
	if err != nil {
		return nil, fmt.Errorf("plugin files removed, but clearing install state failed: %w", err)
	}
	return map[string]any{"ok": true, "removed": key, "kind": kind, "version": found.Manifest.Version}, nil
}
