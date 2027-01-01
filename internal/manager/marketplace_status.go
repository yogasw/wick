package manager

import connplugin "github.com/yogasw/wick/internal/connectors/plugin"

type marketplaceRelease struct {
	tree, zipSum     string
	Key              string `json:"key"`
	Kind             string `json:"kind"`
	SourceID         string `json:"source_id"`
	SourceName       string `json:"source_name"`
	InstalledVersion string `json:"installed_version,omitempty"`
	ReleaseVersion   string `json:"release_version"`
	Status           string `json:"status"`
	ArchOK           bool   `json:"arch_ok"`
	CanInstall       bool   `json:"can_install"`
	CanUpdate        bool   `json:"can_update"`
}

func (h *PluginsHandler) marketplaceReleases(c marketplaceCatalog) []marketplaceRelease {
	installed := make(map[string]pluginEntry, len(c.Installed))
	for _, p := range c.Installed {
		installed[p.Key] = p
	}
	rows := make([]marketplaceRelease, 0, len(c.Catalog)+len(c.SourceAvailable))
	for _, p := range c.Catalog {
		rows = append(rows, marketplaceRelease{Key: p.Key, Kind: p.Kind, SourceID: "official",
			tree: p.tree, zipSum: p.zipSum, SourceName: "Official Wick", ReleaseVersion: p.Version, ArchOK: p.ArchOK})
	}
	for _, p := range c.SourceAvailable {
		rows = append(rows, marketplaceRelease{Key: p.Key, Kind: p.Kind, SourceID: p.SourceID,
			tree: p.tree, zipSum: p.zipSum, SourceName: p.SourceName, ReleaseVersion: p.Version, ArchOK: p.ArchOK})
	}
	for i := range rows {
		r := &rows[i]
		p, ok := installed[r.Key]
		if !ok {
			r.Status = "incompatible"
			if r.ArchOK {
				r.Status, r.CanInstall = "available", true
			}
			continue
		}
		if p.Kind != r.Kind {
			r.Status = "kind_conflict"
			continue
		}
		r.InstalledVersion = p.Version
		st, recorded := h.store.Get(r.Key)
		sameSource := recorded && (st.SourceID == r.SourceID ||
			(r.SourceID == "official" && st.SourceID == "" && st.Origin == connplugin.OriginOfficial))
		r.Status = "installed"
		if !sameSource {
			r.Status = "different_source"
		} else if r.ArchOK && (connplugin.VersionStrictlyNewer(r.ReleaseVersion, p.Version) || connplugin.RevisionChanged(r.ReleaseVersion, p.Version, r.zipSum, st.InstalledZipSHA256, r.tree, st.InstalledTree)) {
			r.Status, r.CanUpdate = "update_available", true
		} else if r.ArchOK && r.ReleaseVersion != p.Version && !connplugin.ComparableVersions(r.ReleaseVersion, p.Version) {
			r.Status = "version_unordered"
		}
	}
	return rows
}
