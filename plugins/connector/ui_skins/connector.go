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
	{Method: http.MethodGet, Path: "/api/skins"},
	{Method: http.MethodGet, Path: "/api/skins/*/*"},
	{Method: http.MethodPost, Path: "/api/skins/validate"},
	{Method: http.MethodPost, Path: "/api/skins"},
	{Method: http.MethodDelete, Path: "/api/skins/*/*"},
}}

type emptyInput struct{}

type refInput struct {
	Scope string `wick:"desc=user (your own skin, default) or global (admin only)."`
	Key   string `wick:"required;desc=Skin key, e.g. space."`
}

type filesInput struct {
	Files string `wick:"required;textarea;desc=JSON object mapping relative path to content, e.g. {\"manifest.json\": \"{...}\", \"tokens.css\": \".wick-skin-space{...}\"}. Binary assets as \"base64:<data>\". Allowed: manifest.json, tokens.css, custom.css, README.md, VERSION, assets/<file> (png, jpg, webp, gif, avif, woff, woff2), and for type \"app\" its own screen under app/ (app/index.html required, plus html, js, css, json, svg, images, fonts). A user skin shows only for its owner, right away."`
}

type installInput struct {
	Scope string `wick:"desc=user (your own skin, default) or global (admin only)."`
	Files string `wick:"required;textarea;desc=Same as skin_validate: JSON object of relative path to content, binary assets as \"base64:<data>\"."`
}

// Module is the connector definition.
func Module() connector.Module {
	return connector.Module{
		Meta: connector.Meta{
			Key:         "ui_skins",
			Name:        "Skins",
			Description: "Manage wick skins for the person you act for: css skins restyle wick over a built-in theme, app skins replace the home with their own screen. List, read, validate, install, remove. A personal skin shows for its owner at once; sharing one with everyone (global) needs an admin. Read the wick-ui-skins skill first.",
			Icon:        "🎨",
			// One instance, seeded on install: nothing to set up.
			Fixed: true,
			// Platform tier: every agent gets it by default, like notes.
			DefaultTags: []entity.DefaultTag{tags.Connector, tags.Platform},
		},
		Operations: []connector.Category{
			connector.Cat("Skins", "List, read, validate, install and remove skins",
				connector.Op("skin_list", "List Skins",
					"Global skins plus the caller's own, with valid/errors/mine/can_edit/selected, and whether skins are enabled.",
					emptyInput{}, doList, wickdocs.Docs{}),
				connector.Op("skin_get", "Get Skin",
					"One skin's manifest, status and the stylesheet wick serves for it.",
					refInput{}, doGet, wickdocs.Docs{}),
				connector.Op("skin_validate", "Validate Skin",
					"Check a skin without installing it. Returns valid and every error to fix.",
					filesInput{}, doValidate, wickdocs.Docs{}),
				connector.Op("skin_install", "Install Skin",
					"Install or update a skin (same key replaces it). scope=user installs for the caller; scope=global needs an admin.",
					installInput{}, doInstall, wickdocs.Docs{}),
				connector.OpDestructive("skin_remove", "Remove Skin",
					"Delete a skin. People who picked it fall back to a built-in theme.",
					refInput{}, doRemove, wickdocs.Docs{}),
			),
		},
	}
}

func doList(c *connector.Ctx) (any, error) {
	return call(c, http.MethodGet, "/api/skins", nil)
}

func doGet(c *connector.Ctx) (any, error) {
	p, err := refPath(c)
	if err != nil {
		return nil, err
	}
	return call(c, http.MethodGet, p, nil)
}

func doRemove(c *connector.Ctx) (any, error) {
	p, err := refPath(c)
	if err != nil {
		return nil, err
	}
	return call(c, http.MethodDelete, p, nil)
}

func doValidate(c *connector.Ctx) (any, error) {
	files, err := parseFiles(c.Input("files"))
	if err != nil {
		return nil, err
	}
	return call(c, http.MethodPost, "/api/skins/validate", map[string]any{"files": files})
}

func doInstall(c *connector.Ctx) (any, error) {
	files, err := parseFiles(c.Input("files"))
	if err != nil {
		return nil, err
	}
	scope, err := normScope(c.Input("scope"))
	if err != nil {
		return nil, err
	}
	return call(c, http.MethodPost, "/api/skins", map[string]any{"scope": scope, "files": files})
}

func normScope(s string) (string, error) {
	switch strings.TrimSpace(strings.ToLower(s)) {
	case "", "user":
		return "user", nil
	case "global":
		return "global", nil
	}
	return "", fmt.Errorf("scope must be user or global")
}

func refPath(c *connector.Ctx) (string, error) {
	scope, err := normScope(c.Input("scope"))
	if err != nil {
		return "", err
	}
	key := strings.TrimSpace(c.Input("key"))
	if key == "" || strings.ContainsAny(key, "/?#%\\") {
		return "", fmt.Errorf("key is required and must be a plain skin key")
	}
	return "/api/skins/" + scope + "/" + url.PathEscape(key), nil
}

func parseFiles(raw string) (map[string]string, error) {
	var files map[string]string
	if err := json.Unmarshal([]byte(raw), &files); err != nil {
		return nil, fmt.Errorf("files must be a JSON object of path → content: %w", err)
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("files is empty")
	}
	return files, nil
}

// call runs one wick REST call as the acting user and returns its JSON.
// A 4xx answer with a JSON body (e.g. validation errors) is returned as data,
// not as an error, so the agent sees what to fix.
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
	var out any
	if len(resp.GetBody()) > 0 && json.Unmarshal(resp.GetBody(), &out) == nil {
		if resp.GetStatus() >= 500 {
			return nil, fmt.Errorf("%s %s: status %d: %s", method, path, resp.GetStatus(), resp.GetBody())
		}
		return map[string]any{"status": resp.GetStatus(), "result": out}, nil
	}
	if resp.GetStatus() >= 400 {
		return nil, fmt.Errorf("%s %s: status %d", method, path, resp.GetStatus())
	}
	return map[string]any{"status": resp.GetStatus()}, nil
}
