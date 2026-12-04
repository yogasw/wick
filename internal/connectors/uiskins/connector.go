// Package uiskins exposes wick skins as a fixed, single-instance connector,
// so every agent can list, check, install and remove skins for the person it
// acts for with no setup. It calls the skin store directly; the rules are the
// same as /api/skins: personal skins belong to the caller, global skins need
// an admin.
package uiskins

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/login"
	"github.com/yogasw/wick/internal/pkg/skins"
	"github.com/yogasw/wick/internal/tags"
	"github.com/yogasw/wick/pkg/connector"
	"github.com/yogasw/wick/pkg/tool"
	"github.com/yogasw/wick/pkg/wickdocs"
)

// Key is the connector key.
const Key = "skins"

// Meta returns the static metadata block.
func Meta() connector.Meta {
	return connector.Meta{
		Key:  Key,
		Name: "Skins",
		Description: "Manage wick skins (custom stylesheets over a built-in theme) for the person you act for: " +
			"list, read, validate, install, remove. Read the wick-ui-skins skill before making one.",
		Icon:  "🎨",
		Fixed: true,
	}
}

// Module returns the wired connector.
func Module(store *skins.Store) connector.Module {
	m := Meta()
	m.DefaultTags = []tool.DefaultTag{tags.Connector, tags.Platform}
	return connector.Module{Meta: m, Operations: Operations(store)}
}

type emptyInput struct{}

type refInput struct {
	Scope string `wick:"dropdown=user|global;desc=user (your own skin, default) or global (admin only)."`
	Key   string `wick:"required;desc=Skin key, e.g. space."`
}

type filesInput struct {
	Files string `wick:"required;textarea;desc=JSON object mapping relative path to content, e.g. {\"manifest.json\": \"{...}\", \"tokens.css\": \".wick-skin-space{...}\"}. Binary assets as \"base64:<data>\". Allowed: manifest.json, tokens.css, custom.css, README.md, VERSION, assets/<file> (png, jpg, webp, gif, avif, woff, woff2)."`
}

type installInput struct {
	Scope string `wick:"dropdown=user|global;desc=user (your own skin, default) or global (admin only)."`
	Files string `wick:"required;textarea;desc=Same as skin_validate: JSON object of relative path to content, binary assets as \"base64:<data>\"."`
}

// Operations lists the connector's ops.
func Operations(store *skins.Store) []connector.Category {
	h := handlers{store: store}
	return []connector.Category{
		connector.Cat("Skins", "List, read, validate, install and remove skins",
			connector.Op("skin_list", "List Skins",
				"Global skins plus the caller's own, with valid/errors/mine/can_edit/selected, and whether skins are enabled.",
				emptyInput{}, h.list, wickdocs.Docs{}),
			connector.Op("skin_get", "Get Skin",
				"One skin's manifest, status and the stylesheet wick serves for it.",
				refInput{}, h.get, wickdocs.Docs{}),
			connector.Op("skin_validate", "Validate Skin",
				"Check a skin without installing it. Returns valid and every error to fix.",
				filesInput{}, h.validate, wickdocs.Docs{}),
			connector.Op("skin_install", "Install Skin",
				"Install or update a skin (same key replaces it). scope=user installs for the caller; scope=global needs an admin.",
				installInput{}, h.install, wickdocs.Docs{}),
			connector.OpDestructive("skin_remove", "Remove Skin",
				"Delete a skin. People who picked it fall back to its base theme.",
				refInput{}, h.remove, wickdocs.Docs{}),
		),
	}
}

type handlers struct {
	store *skins.Store
}

type skinView struct {
	*skins.Skin
	Mine     bool `json:"mine"`
	CanEdit  bool `json:"can_edit"`
	Selected bool `json:"selected"`
}

func view(sk *skins.Skin, u *entity.User) skinView {
	v := skinView{Skin: sk}
	v.Mine = sk.Scope == skins.ScopeUser && sk.Owner == u.ID
	v.CanEdit = v.Mine || (sk.Scope == skins.ScopeGlobal && u.IsAdmin())
	v.Selected = u.Metadata.Theme == sk.ID
	return v
}

func caller(c *connector.Ctx) (*entity.User, error) {
	u := login.GetUser(c.Context())
	if u == nil {
		return nil, errors.New("not authenticated: skins belong to a signed-in user")
	}
	return u, nil
}

// scopeFor maps the requested scope to (scope, owner). Global needs an admin.
func scopeFor(scope string, u *entity.User) (string, string, error) {
	switch scope {
	case "", skins.ScopeUser:
		return skins.ScopeUser, u.ID, nil
	case skins.ScopeGlobal:
		if !u.IsAdmin() {
			return "", "", errors.New("only an admin can change a global skin; install it with scope=user instead")
		}
		return skins.ScopeGlobal, "", nil
	}
	return "", "", fmt.Errorf("scope must be user or global, got %q", scope)
}

func (h handlers) list(c *connector.Ctx) (any, error) {
	u, err := caller(c)
	if err != nil {
		return nil, err
	}
	out := []skinView{}
	for _, sk := range h.store.List(u.ID) {
		out = append(out, view(sk, u))
	}
	return map[string]any{"enabled": h.store.Enabled(), "skins": out}, nil
}

func (h handlers) get(c *connector.Ctx) (any, error) {
	u, err := caller(c)
	if err != nil {
		return nil, err
	}
	id := skins.UserID(u.ID, c.Input("key"))
	switch c.Input("scope") {
	case "", skins.ScopeUser:
	case skins.ScopeGlobal:
		id = skins.GlobalID(c.Input("key"))
	default:
		return nil, fmt.Errorf("scope must be user or global, got %q", c.Input("scope"))
	}
	sk, err := h.store.Get(id)
	if err != nil {
		return nil, errors.New("skin not found")
	}
	return map[string]any{"skin": view(sk, u), "css": string(sk.CSS())}, nil
}

func decode(raw string) (map[string][]byte, error) {
	var in map[string]string
	if err := json.Unmarshal([]byte(raw), &in); err != nil {
		return nil, fmt.Errorf("files must be a JSON object of path to content: %w", err)
	}
	return skins.DecodeFiles(in)
}

func (h handlers) validate(c *connector.Ctx) (any, error) {
	if _, err := caller(c); err != nil {
		return nil, err
	}
	files, err := decode(c.Input("files"))
	if err != nil {
		return nil, err
	}
	m, _, errs := skins.Validate(files, "")
	if errs == nil {
		errs = []string{}
	}
	return map[string]any{"valid": len(errs) == 0, "errors": errs, "manifest": m}, nil
}

func (h handlers) install(c *connector.Ctx) (any, error) {
	u, err := caller(c)
	if err != nil {
		return nil, err
	}
	scope, owner, err := scopeFor(c.Input("scope"), u)
	if err != nil {
		return nil, err
	}
	files, err := decode(c.Input("files"))
	if err != nil {
		return nil, err
	}
	sk, errs, err := h.store.Install(scope, owner, files)
	if err != nil {
		return nil, fmt.Errorf("install failed: %w", err)
	}
	if len(errs) > 0 {
		return map[string]any{"valid": false, "errors": errs}, nil
	}
	return map[string]any{"valid": true, "skin": view(sk, u)}, nil
}

func (h handlers) remove(c *connector.Ctx) (any, error) {
	u, err := caller(c)
	if err != nil {
		return nil, err
	}
	scope, owner, err := scopeFor(c.Input("scope"), u)
	if err != nil {
		return nil, err
	}
	if err := h.store.Remove(scope, owner, c.Input("key")); err != nil {
		if skins.ErrNotFound(err) {
			return nil, errors.New("skin not found")
		}
		return nil, err
	}
	return map[string]any{"removed": true}, nil
}
