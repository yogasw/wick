package main

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/yogasw/wick/pkg/connector"
	"github.com/yogasw/wick/pkg/entity"
	wickplugin "github.com/yogasw/wick/pkg/plugin"
	"github.com/yogasw/wick/pkg/wickdocs"
	"github.com/yogasw/wick/plugins/tags"
)

const key = "secure_exchange"

// Config describes the public origin published by this binary's web mode.
type Config struct {
	Origin string `wick:"url;desc=HTTPS origin serving /exchange/ (no path). Leave blank for the automatic Wick mount. Set only for standalone --web."`
}

type createInput struct {
	Direction string `wick:"required;desc=to_shell for browser uploads, to_browser for terminal uploads, share for a browser-created recipient link."`
	TTL       string `wick:"desc=10m (default), 1h, 1d, 7d or 30d."`
	Repeat    bool   `wick:"desc=Explicitly allow repeated access until expiry. Default is one read."`
}
type statusInput struct {
	ID string `wick:"required;desc=Receipt ID from create."`
}

// Module exposes only metadata operations. Payloads never pass through
// Wick's connector run history or model tool results.
func Module() connector.Module {
	return connector.Module{
		Meta: connector.Meta{Key: key, Name: "Secure Exchange", Icon: "🔐", Fixed: true,
			Description:         "Transfer files and secrets between a browser and terminal, or share a protected link.",
			DefaultTags:         []entity.DefaultTag{tags.Connector, tags.Platform},
			PreviousDefaultTags: []string{tags.Connector.Name, tags.System.Name}},
		HTTPRoutes: map[string]string{
			"GET /": "session", "POST /browser": "session",
			"GET /open": "public", "POST /public": "public",
			"GET /static/app.js": "public", "GET /static/app.css": "public",
			"POST /cli": "token",
		},
		HTTP:    http.HandlerFunc(mounted),
		Configs: entity.StructToConfigs(Config{}),
		Operations: []connector.Category{
			connector.Cat("Exchange", "Private files and text",
				connector.Op("create", "Create exchange", "Return a private browser link and ID. Never pass file contents or passwords here.",
					createInput{}, createOp, wickdocs.Docs{}),
				connector.Op("status", "Check exchange", "Check a receipt belonging to the current account without reading its payload.",
					statusInput{}, statusOp, wickdocs.Docs{})),
		},
	}
}

func origin(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("expected an HTTPS origin without a path")
	}
	return "https://" + u.Host, nil
}

var local = sync.OnceValues(func() (*Service, error) {
	return openStore(wickplugin.DataDir(key))
})

func execute(c *connector.Ctx, args map[string]any) (any, error) {
	owner := c.CallerUserID()
	if owner == "" || owner == "wick-agent-internal" {
		return nil, errors.New("a signed-in Wick account is required")
	}
	dir := wickplugin.DataDir(key)
	site, err := publishedOrigin(dir, c.Cfg("origin"))
	if err != nil {
		return nil, err
	}
	s, err := local()
	if err != nil {
		return nil, errors.New("cannot open Secure Exchange storage")
	}
	return s.Control(c.Context(), owner, site, args)
}

func createOp(c *connector.Ctx) (any, error) {
	return execute(c, map[string]any{"action": "create", "direction": c.Input("direction"), "ttl": c.Input("ttl"), "repeat": c.InputBool("repeat")})
}

func statusOp(c *connector.Ctx) (any, error) {
	return execute(c, map[string]any{"action": "status", "id": c.Input("id")})
}
