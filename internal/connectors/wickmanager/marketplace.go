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
}

var errMarketplaceUnavailable = errors.New("plugin marketplace unavailable in this run mode")

type marketplaceInstallInput struct {
	Key      string `wick:"required;desc=Exact published package key from plugin_list, not a URL or file path."`
	SourceID string `wick:"desc=Configured Marketplace source_id from source_available. Omit for the official catalog."`
	Kind     string `wick:"required;dropdown=connector|tool|job|service;desc=Plugin kind from the marketplace entry."`
}

func marketplaceOps(h *handlers) []connector.Operation {
	return []connector.Operation{
		connector.OpReadOnly("plugin_list", "List Marketplace Plugins",
			"List installed packages and official or configured-source Marketplace releases of every kind: connector, tool, job and service. Use available for official packages not installed, or source_available for configured sources. Check arch_ok and installed state before installing. ADMIN ONLY.",
			emptyInput{}, h.marketplaceList, wickdocs.Docs{}),
		connector.OpDestructive("plugin_install", "Install Marketplace Plugin",
			"Install a released, not-yet-installed plugin by exact key and kind from plugin_list. Server-wide native code install: obtain explicit admin approval for the target. Does not update an existing plugin, configure credentials or publish a GitHub release. ADMIN ONLY.",
			marketplaceInstallInput{}, h.marketplaceInstall, wickdocs.Docs{}),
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
