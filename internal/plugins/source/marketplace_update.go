package source

import (
	"context"
	"fmt"

	connplugin "github.com/yogasw/wick/internal/connectors/plugin"
	"github.com/yogasw/wick/internal/entity"
	wickplugin "github.com/yogasw/wick/pkg/plugin"
)

// UpdateMarketplace uses the recorded source and verifies the exact selected
// archive. It never changes origin or installs a same/older release.
func (m *Manager) UpdateMarketplace(ctx context.Context, officialURL, sourceID, key, kind, current, actor string) (Installed, error) {
	ctx, release, err := m.LockMutation(ctx)
	if err != nil {
		return Installed{}, err
	}
	defer release()
	entries, src, err := m.marketplaceUpdateEntries(ctx, officialURL, sourceID)
	if err != nil {
		return Installed{}, err
	}
	var next Entry
	for _, e := range entries {
		if e.Key != key || wickplugin.NormalizeKind(e.Kind) != kind {
			continue
		}
		if e.Assets[HostOSArch()].URL == "" || !connplugin.VersionStrictlyNewer(e.Version, current) {
			continue
		}
		if next.Key == "" || connplugin.VersionStrictlyNewer(e.Version, next.Version) {
			next = e
		}
	}
	if next.Key == "" {
		return Installed{}, fmt.Errorf("no newer compatible %s release for %q", kind, key)
	}
	next.Kind = kind
	if _, err := m.checkInstallKind(&next); err != nil {
		return Installed{}, err
	}
	in, err := m.Client.InstallEntry(ctx, src, next, m.Install)
	if err != nil {
		m.audit(entity.PluginAudit{Actor: actor, Action: "install.fail", SourceID: sourceID, Key: key, FromVersion: current, ToVersion: next.Version, Detail: err.Error()})
		return Installed{}, err
	}
	if src != nil {
		m.recordInstall(ctx, in, sourceID, current, actor)
	} else {
		m.record(ctx, in, "", connplugin.OriginOfficial, "update", current, actor)
	}
	return in, nil
}

func (m *Manager) marketplaceUpdateEntries(ctx context.Context, officialURL, sourceID string) ([]Entry, *entity.PluginSource, error) {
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
