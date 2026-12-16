package wickmanager

import (
	"context"
	"errors"
	"strings"

	"github.com/yogasw/wick/pkg/connector"
	"github.com/yogasw/wick/pkg/wickdocs"
)

// MarketplaceSource is the in-process Admin → Plugins catalog and installer.
type MarketplaceSource interface {
	MarketplaceCatalog(ctx context.Context) (any, error)
	MarketplaceInstall(ctx context.Context, key, kind, sourceID string) (any, error)
	MarketplaceUpdate(ctx context.Context, key, kind, version string) (any, error)
	MarketplaceUninstall(ctx context.Context, key, kind, version string) (any, error)
}

var errMarketplaceUnavailable = errors.New("plugin marketplace unavailable in this run mode")

type marketplaceInstallInput struct {
	Key      string `wick:"required;desc=Exact published package key from plugin_list, not a URL or file path."`
	SourceID string `wick:"desc=Configured Marketplace source_id from source_available. Omit for the official catalog."`
	Kind     string `wick:"required;dropdown=connector|tool|job|service;desc=Plugin kind from the marketplace entry."`
}

type marketplaceInstalledInput struct {
	Key              string `wick:"required;desc=Exact installed plugin key from plugin_list."`
	Kind             string `wick:"required;dropdown=connector|tool|job|service;desc=Installed plugin kind."`
	InstalledVersion string `wick:"required;desc=Exact installed version from plugin_list, not the offered release version."`
}

func marketplaceOps(h *handlers) []connector.Operation {
	return []connector.Operation{
		connector.OpReadOnly("plugin_list", "List Marketplace Plugins",
			"List installed packages and releases of every kind. releases shows installed_version, release_version, status, can_install and can_update across official and configured sources. ADMIN ONLY.",
			emptyInput{}, h.marketplaceList, wickdocs.Docs{}),
		connector.OpDestructive("plugin_install", "Install Marketplace Plugin",
			"Install a released, not-yet-installed plugin by exact key and kind from plugin_list. Server-wide native code install: obtain explicit admin approval for the target. Does not update an existing plugin, configure credentials or publish a GitHub release. ADMIN ONLY.",
			marketplaceInstallInput{}, h.marketplaceInstall, wickdocs.Docs{}),
		connector.OpDestructive("plugin_update", "Update Marketplace Plugin",
			"Update an installed package from its recorded source to a newer compatible Marketplace release. Requires exact key, kind and installed_version from plugin_list. Obtain explicit admin approval. ADMIN ONLY.",
			marketplaceInstalledInput{}, h.marketplaceUpdate, wickdocs.Docs{}),
		connector.OpDestructive("plugin_uninstall", "Uninstall Marketplace Plugin",
			"Unload and remove an installed plugin package by exact key, kind and installed_version. Retains configuration and does not uninstall built-ins. Obtain explicit admin approval. ADMIN ONLY.",
			marketplaceInstalledInput{}, h.marketplaceUninstall, wickdocs.Docs{}),
	}
}

func (h *handlers) marketplaceList(c *connector.Ctx) (any, error) {
	src, err := h.marketplaceSource(c.Context())
	if err != nil {
		return nil, err
	}
	return src.MarketplaceCatalog(c.Context())
}

func (h *handlers) marketplaceInstall(c *connector.Ctx) (any, error) {
	src, err := h.marketplaceSource(c.Context())
	if err != nil {
		return nil, err
	}
	return src.MarketplaceInstall(c.Context(), strings.TrimSpace(c.Input("key")), strings.TrimSpace(c.Input("kind")), strings.TrimSpace(c.Input("source_id")))
}

func (h *handlers) marketplaceUpdate(c *connector.Ctx) (any, error) {
	src, err := h.marketplaceSource(c.Context())
	if err != nil {
		return nil, err
	}
	return src.MarketplaceUpdate(c.Context(), strings.TrimSpace(c.Input("key")), strings.TrimSpace(c.Input("kind")), strings.TrimSpace(c.Input("installed_version")))
}

func (h *handlers) marketplaceUninstall(c *connector.Ctx) (any, error) {
	src, err := h.marketplaceSource(c.Context())
	if err != nil {
		return nil, err
	}
	return src.MarketplaceUninstall(c.Context(), strings.TrimSpace(c.Input("key")), strings.TrimSpace(c.Input("kind")), strings.TrimSpace(c.Input("installed_version")))
}

func (h *handlers) marketplaceSource(ctx context.Context) (MarketplaceSource, error) {
	if _, err := requireAdmin(ctx); err != nil {
		return nil, err
	}
	if h.deps.Marketplace != nil {
		if src := h.deps.Marketplace(); src != nil {
			return src, nil
		}
	}
	return nil, errMarketplaceUnavailable
}
