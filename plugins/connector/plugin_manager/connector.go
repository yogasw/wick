package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/yogasw/wick/pkg/connector"
	"github.com/yogasw/wick/pkg/entity"
	wickplugin "github.com/yogasw/wick/pkg/plugin"
	"github.com/yogasw/wick/pkg/plugin/proto/hostpb"
	"github.com/yogasw/wick/pkg/wickdocs"
	"github.com/yogasw/wick/plugins/tags"
)

var hostScopes = []string{wickplugin.ScopeHostRestRead, wickplugin.ScopeHostRestWrite}

var hostResources = &wickplugin.HostResources{Rest: []wickplugin.HostRestResource{
	{Method: http.MethodGet, Path: "/manager/api/user-plugins"},
	{Method: http.MethodPost, Path: "/manager/api/user-plugins/install"},
	{Method: http.MethodPost, Path: "/manager/api/user-plugins/*/remove"},
}}

type emptyInput struct{}

type installInput struct {
	Name string `wick:"required;desc=Catalog name of the tool plugin, for example team_office. plugin_list shows what is available. A URL or file path is refused: an admin installs those."`
}

type removeInput struct {
	Key string `wick:"required;desc=Key of the tool plugin to remove, for example team_office. You can remove only tools you installed yourself."`
}

// Module is the connector definition.
func Module() connector.Module {
	return connector.Module{
		Meta: connector.Meta{
			Key:         "plugin_manager",
			Name:        "Plugins",
			Description: "List, install and remove tool plugins for the person you act for. A new tool is personal to whoever installed it. Non-admins can install only while Plugin auto install is on, and only catalog tool plugins. Read the wick-plugins skill first.",
			Icon:        "🧩",
			// One instance, seeded on install: nothing to set up.
			Fixed: true,
			// Platform tier: every agent gets it by default, like skins.
			DefaultTags: []entity.DefaultTag{tags.Connector, tags.Platform},
		},
		Operations: []connector.Category{
			connector.Cat("Plugins", "List, install and remove tool plugins",
				connector.Op("plugin_list", "List Plugins",
					"Installed tool plugins (mine: you installed it, shared: no personal owner), tool plugins in the catalog you could install, and whether you can install now (can_install, auto_install, is_admin).",
					emptyInput{}, doList, wickdocs.Docs{}),
				connector.Op("plugin_install", "Install Plugin",
					"Install a tool plugin from the marketplace catalog for the person you act for. It becomes personal to them. Refused with 403 while Plugin auto install is off (unless they are an admin), for any plugin that is not a tool, and for a tool somebody else owns.",
					installInput{}, doInstall, wickdocs.Docs{}),
				connector.OpDestructive("plugin_remove", "Remove Plugin",
					"Uninstall a tool plugin you installed yourself (an admin can remove any). Its files go away at once.",
					removeInput{}, doRemove, wickdocs.Docs{}),
			),
		},
	}
}

func doList(c *connector.Ctx) (any, error) {
	return call(c, http.MethodGet, "/manager/api/user-plugins", nil)
}

func doInstall(c *connector.Ctx) (any, error) {
	name := strings.TrimSpace(c.Input("name"))
	if name == "" {
		return nil, fmt.Errorf("name is required")
	}
	return call(c, http.MethodPost, "/manager/api/user-plugins/install", map[string]any{"name": name})
}

func doRemove(c *connector.Ctx) (any, error) {
	key := strings.TrimSpace(c.Input("key"))
	if key == "" || strings.ContainsAny(key, "/?#%\\") {
		return nil, fmt.Errorf("key is required and must be a plain plugin key")
	}
	return call(c, http.MethodPost, "/manager/api/user-plugins/"+url.PathEscape(key)+"/remove", nil)
}

// call runs one wick REST call as the acting user and returns its JSON.
// A 4xx answer is returned as data (status plus the refusal text), not as an
// error, so the agent can tell the person why, for example "auto install is
// off".
func call(c *connector.Ctx, method, path string, body any) (any, error) {
	h, err := wickplugin.Host(c.Context())
	if err != nil {
		return nil, fmt.Errorf("wick host API unavailable: %w", err)
	}
	req := &hostpb.RestRequest{Method: method, Path: path}
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		req.Body = b
		req.Headers = map[string]string{"Content-Type": "application/json"}
	}
	resp, err := h.Rest(c.Context(), req)
	if err != nil {
		return nil, err
	}
	if resp.GetStatus() >= 500 {
		return nil, fmt.Errorf("%s %s: status %d: %s", method, path, resp.GetStatus(), strings.TrimSpace(string(resp.GetBody())))
	}
	var out any
	if len(resp.GetBody()) > 0 && json.Unmarshal(resp.GetBody(), &out) == nil {
		return map[string]any{"status": resp.GetStatus(), "result": out}, nil
	}
	// Error pages from http.Error are plain text: pass the sentence through.
	res := map[string]any{"status": resp.GetStatus()}
	if msg := strings.TrimSpace(string(resp.GetBody())); msg != "" {
		res["message"] = msg
	}
	return res, nil
}
