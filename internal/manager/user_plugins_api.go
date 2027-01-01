package manager

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"sort"
	"strings"

	connplugin "github.com/yogasw/wick/internal/connectors/plugin"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/login"
	"github.com/yogasw/wick/internal/plugins/source"
	wickplugin "github.com/yogasw/wick/pkg/plugin"
)

// This file is the per-person side of plugin install: any signed-in user
// (or an agent acting for them through the Plugins connector) can install
// catalog tool plugins for themselves and remove their own, without being an
// admin. It is narrower than the admin marketplace on purpose:
//
//   - only tool plugins, and only from the marketplace catalog by name (a URL,
//     a file or another plugin kind is native code an admin must vet);
//   - only while the plugin_auto_install setting is on;
//   - the new tool is personal to the installer (source.ClaimTool), and
//     nobody can replace or remove a tool somebody else owns.
//
// An admin may install any kind from the catalog through the same route; the
// admin routes under /manager/api/plugins stay as they are.

type pluginInstalled = source.Installed

// userInstallFn downloads src, hands the plugin's kind and key to check (a
// non-nil error aborts before anything is copied), then installs it.
type userInstallFn func(ctx context.Context, src string, check func(kind, key string) error) (pluginInstalled, error)

// userErr is a refusal with the HTTP status it maps to.
type userErr struct {
	code int
	msg  string
}

func (e *userErr) Error() string { return e.msg }

func (h *PluginsHandler) userResolve(ctx context.Context, name string) (connplugin.Available, string, error) {
	if h.resolve != nil {
		return h.resolve(ctx, name)
	}
	return h.registry.ResolveAny(ctx, name, "")
}

func (h *PluginsHandler) toolRoot() string {
	if h.toolDir != "" {
		return h.toolDir
	}
	return connplugin.KindDir(wickplugin.KindTool)
}

func (h *PluginsHandler) autoInstallOn() bool { return h.autoInstall != nil && h.autoInstall() }

// toolOwners maps "/tools/<key>" to the installer's user id for every tool
// that has one. A missing database reads as no owners.
func (h *PluginsHandler) toolOwners() map[string]string {
	out := map[string]string{}
	if h.db == nil {
		return out
	}
	var perms []entity.ToolPermission
	if err := h.db.Where("owner_user_id <> ''").Find(&perms).Error; err != nil {
		return out
	}
	for _, p := range perms {
		out[p.ToolPath] = p.OwnerUserID
	}
	return out
}

type userPluginEntry struct {
	UpdateAvailable bool   `json:"update_available"`
	LatestVersion   string `json:"latest_version,omitempty"`
	Key             string `json:"key"`
	Version         string `json:"version"`
	// Mine: you installed it. Shared: it has no personal owner (an admin set it
	// up or shared it). Neither: it is personal to somebody else.
	Mine   bool `json:"mine"`
	Shared bool `json:"shared"`
}

type userPluginAvailable struct {
	Key         string `json:"key"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Version     string `json:"version"`
}

type userPluginsResponse struct {
	AutoInstall bool `json:"auto_install"`
	IsAdmin     bool `json:"is_admin"`
	// CanInstall: this caller may install now (admin, or auto install on).
	CanInstall    bool                  `json:"can_install"`
	Installed     []userPluginEntry     `json:"installed"`
	Available     []userPluginAvailable `json:"available"`
	RegistryError string                `json:"registry_error,omitempty"`
}

func (h *PluginsHandler) apiUserList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := login.GetUser(ctx)
	if user == nil {
		http.Error(w, "sign in required", http.StatusUnauthorized)
		return
	}
	resp := userPluginsResponse{
		AutoInstall: h.autoInstallOn(),
		IsAdmin:     user.IsAdmin(),
		Installed:   []userPluginEntry{},
		Available:   []userPluginAvailable{},
	}
	resp.CanInstall = resp.IsAdmin || resp.AutoInstall

	owners := h.toolOwners()

	found, _ := connplugin.ScanKind(h.toolRoot(), wickplugin.KindTool)
	for _, f := range found {

		owner := owners["/tools/"+f.Key]
		resp.Installed = append(resp.Installed, userPluginEntry{
			Key: f.Key, Version: f.Manifest.Version,
			Mine: owner != "" && owner == user.ID, Shared: owner == "",
		})
	}
	sort.Slice(resp.Installed, func(i, j int) bool { return resp.Installed[i].Key < resp.Installed[j].Key })

	var avail []connplugin.Available
	if h.registry != nil {
		var err error
		if avail, err = h.registry.ListAll(ctx); err != nil {
			resp.RegistryError = err.Error()
		}
	}
	byKey := map[string]*userPluginEntry{}
	for i := range resp.Installed {
		p := &resp.Installed[i]
		byKey[p.Key] = p
	}
	host := source.HostOSArch()
	for _, a := range avail {
		if wickplugin.NormalizeKind(a.Kind) != wickplugin.KindTool {
			continue
		}
		if p := byKey[a.Key]; p != nil {
			st, ok := h.store.Get(a.Key)
			if ok && stateKind(st) == wickplugin.KindTool && resolveOrigin(st) == originOfficial && a.AssetFor(host) != "" {
				p.LatestVersion = a.Version
				p.UpdateAvailable = connplugin.VersionStrictlyNewer(a.Version, p.Version) || connplugin.RevisionChanged(a.Version, p.Version, a.ZipSHA256[host], st.InstalledZipSHA256, a.Tree, st.InstalledTree)
			}
			continue
		}
		resp.Available = append(resp.Available, userPluginAvailable{Key: a.Key, Name: a.Name, Description: a.Description, Version: a.Version})
	}
	sort.Slice(resp.Available, func(i, j int) bool { return resp.Available[i].Key < resp.Available[j].Key })
	writeJSON(w, http.StatusOK, resp)
}

func (h *PluginsHandler) apiUserInstall(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := login.GetUser(ctx)
	if user == nil {
		http.Error(w, "sign in required", http.StatusUnauthorized)
		return
	}
	var req installRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Name) == "" {
		http.Error(w, "name required", http.StatusBadRequest)
		return
	}
	name := strings.TrimSpace(req.Name)
	admin := user.IsAdmin()
	if !admin && !h.autoInstallOn() {
		http.Error(w, "plugin auto install is off: ask an admin to install this plugin, or to turn on Plugin auto install in the app settings", http.StatusForbidden)
		return
	}
	// Catalog names only. A path or URL is native code from outside the
	// catalog, which an admin installs from the marketplace page or the CLI.
	if strings.ContainsAny(name, "/\\:.") {
		http.Error(w, "install by catalog name only (for example team_office), not a path or URL", http.StatusBadRequest)
		return
	}
	ctx, release, err := h.lockMarketplace(ctx)
	if err != nil {
		http.Error(w, err.Error(), http.StatusRequestTimeout)
		return
	}
	defer release()
	avail, url, err := h.userResolve(ctx, name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !admin && wickplugin.NormalizeKind(avail.Kind) != wickplugin.KindTool {
		http.Error(w, "only tool plugins can be installed without an admin", http.StatusForbidden)
		return
	}
	owners := h.toolOwners()
	check := func(kind, key string) error {
		if err := h.checkMarketplaceTarget(key, kind, false); err != nil {
			return &userErr{http.StatusConflict, err.Error()}
		}
		if !admin && kind != wickplugin.KindTool {
			return &userErr{http.StatusForbidden, "only tool plugins can be installed without an admin"}
		}
		if kind == wickplugin.KindTool && !admin {
			// A tool somebody else installed, or one an admin set up, is not
			// replaced from here; your own is updated in place.
			for _, f := range h.scanTools() {
				if f.Key != key {
					continue
				}
				if owner := owners["/tools/"+key]; owner == "" || owner != user.ID {
					return &userErr{http.StatusConflict, "tool " + key + " is already installed and is not yours; ask an admin to update or share it"}
				}
			}
		}
		return nil
	}
	var in pluginInstalled
	if h.install != nil {
		in, err = h.install(ctx, url, check)
	} else if err = check(wickplugin.NormalizeKind(avail.Kind), avail.Key); err == nil {
		// InstallCatalog enforces the checked key and kind against the manifest.
		in, err = source.InstallCatalog(ctx, avail)
	}
	if err != nil {
		var ue *userErr
		if errors.As(err, &ue) {
			http.Error(w, ue.msg, ue.code)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	// Same bookkeeping as an admin catalog install, with the real kind.
	_ = h.store.RecordOfficial(in.Key, in.Kind, in.Version, in.ZipSHA256, in.Tree)
	personal := false
	if in.Kind == wickplugin.KindTool {
		personal, _ = source.ClaimTool(h.db, in.Key, user.ID)
	}
	h.reload(ctx)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "installed": in.Key, "kind": in.Kind, "version": in.Version,
		"personal": personal,
	})
}

func (h *PluginsHandler) scanTools() []connplugin.Found {
	found, _ := connplugin.ScanKind(h.toolRoot(), wickplugin.KindTool)
	return found
}

func (h *PluginsHandler) apiUserRemove(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := login.GetUser(ctx)
	if user == nil {
		http.Error(w, "sign in required", http.StatusUnauthorized)
		return
	}
	key := r.PathValue("key")
	if key == "" || strings.ContainsAny(key, "/\\") {
		http.Error(w, "key required", http.StatusBadRequest)
		return
	}
	ctx, release, err := h.lockMarketplace(ctx)
	if err != nil {
		http.Error(w, err.Error(), http.StatusRequestTimeout)
		return
	}
	defer release()
	owner := h.toolOwners()["/tools/"+key]
	if !user.IsAdmin() && (owner == "" || owner != user.ID) {
		http.Error(w, "you can remove only tool plugins you installed yourself", http.StatusForbidden)
		return
	}
	for _, f := range h.scanTools() {
		if f.Key != key {
			continue
		}
		if h.unload != nil {
			h.unload(ctx, wickplugin.KindTool, key)
		}
		if err := os.RemoveAll(f.Dir); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_ = h.store.ClearInstalled(key)
		// Free the key: a personal row would otherwise keep the next
		// installer from claiming it. A row an admin set up stays.
		if owner != "" && h.db != nil {
			_ = h.db.Where("tool_path = ? AND owner_user_id <> ''", "/tools/"+key).Delete(&entity.ToolPermission{}).Error
		}
		h.reload(ctx)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": key, "kind": wickplugin.KindTool})
		return
	}
	http.Error(w, "tool plugin "+key+" is not installed", http.StatusNotFound)
}
