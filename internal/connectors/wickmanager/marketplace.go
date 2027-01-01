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
	MarketplaceInstall(ctx context.Context, key, kind, sourceID, version string) (any, error)
	MarketplaceUpdate(ctx context.Context, key, kind, version string) (any, error)
	MarketplaceUninstall(ctx context.Context, key, kind string) (any, error)
}

var errMarketplaceUnavailable = errors.New("plugin marketplace unavailable in this run mode")

type marketplaceInstallInput struct {
	Key      string `wick:"required;desc=Exact published package key from plugin_list, not a URL or file path."`
	SourceID string `wick:"desc=Configured Marketplace source_id from source_available. Omit for the official catalog."`
	Version  string `wick:"desc=Optional exact release version. Omit for the newest compatible catalog release."`
	Kind     string `wick:"required;dropdown=connector|tool|job|service;desc=Plugin kind from the marketplace entry."`
}

type marketplacePluginInput struct {
	Key  string `wick:"required;desc=Exact installed plugin key from plugin_list."`
	Kind string `wick:"required;dropdown=connector|tool|job|service;desc=Installed plugin kind."`
}

type marketplaceUpdateInput struct {
	Key     string `wick:"required;desc=Exact installed plugin key from plugin_list."`
	Kind    string `wick:"required;dropdown=connector|tool|job|service;desc=Installed plugin kind."`
	Version string `wick:"desc=Optional exact destination release version, including an intentional rollback. Omit for a newer compatible release."`
}

func marketplaceOps(h *handlers) []connector.Operation {
	return []connector.Operation{
		connector.OpReadOnly("plugin_list", "List Marketplace Plugins",
			"List installed packages and releases of every kind. releases shows installed_version, release_version, status, can_install and can_update across official and configured sources. ADMIN ONLY.",
			emptyInput{}, h.marketplaceList, wickdocs.Docs{}),
		connector.OpDestructive("plugin_install", "Install Marketplace Plugin",
			"Install a released, not-yet-installed plugin by key and kind. Optional version pins an exact release instead of the newest compatible release. Server-wide native code install: obtain explicit admin approval for the target. Does not update an existing plugin, configure credentials or publish a GitHub release. ADMIN ONLY.",
			marketplaceInstallInput{}, h.marketplaceInstall, wickdocs.Docs{}),
		connector.OpDestructive("plugin_update", "Update Marketplace Plugin",
			"Update an installed package from its recorded source. Omit version for a newer compatible release or pass the exact destination version for an explicit change. Obtain explicit admin approval. ADMIN ONLY.",
			marketplaceUpdateInput{}, h.marketplaceUpdate, wickdocs.Docs{}),
		connector.OpDestructive("plugin_uninstall", "Uninstall Marketplace Plugin",
			"Unload and remove the currently installed plugin package by key and kind. Retains configuration and does not uninstall built-ins. Obtain explicit admin approval. ADMIN ONLY.",
			marketplacePluginInput{}, h.marketplaceUninstall, wickdocs.Docs{}),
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
	return src.MarketplaceInstall(c.Context(), strings.TrimSpace(c.Input("key")), strings.TrimSpace(c.Input("kind")), strings.TrimSpace(c.Input("source_id")), strings.TrimSpace(c.Input("version")))
}

func (h *handlers) marketplaceUpdate(c *connector.Ctx) (any, error) {
	src, err := h.marketplaceSource(c.Context())
	if err != nil {
		return nil, err
	}
	return src.MarketplaceUpdate(c.Context(), strings.TrimSpace(c.Input("key")), strings.TrimSpace(c.Input("kind")), strings.TrimSpace(c.Input("version")))
}

func (h *handlers) marketplaceUninstall(c *connector.Ctx) (any, error) {
	src, err := h.marketplaceSource(c.Context())
	if err != nil {
		return nil, err
	}
	return src.MarketplaceUninstall(c.Context(), strings.TrimSpace(c.Input("key")), strings.TrimSpace(c.Input("kind")))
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
