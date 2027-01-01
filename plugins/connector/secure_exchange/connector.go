package main

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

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
	PasswordMode string `wick:"desc=For to_browser, generated (default) or custom. Supply a custom password in the upload body, never in MCP input."`
	Direction    string `wick:"required;desc=to_shell for browser uploads, to_browser for terminal uploads, share for a browser-created recipient link."`
	TTL          string `wick:"desc=10m (default), 1h, 1d, 7d or 30d."`
	Repeat       bool   `wick:"desc=Explicitly allow repeated access until expiry. Default is one read."`
	Mode         string `wick:"desc=standard (default file/private text), template (empty NAME= lines), or form (blank structured fields). Template/form require to_shell."`
	Template     string `wick:"textarea;desc=For template mode: empty NAME= lines, one field per line, no values. The user fills values in the browser."`
	FieldsJSON   string `wick:"textarea;desc=For form mode: JSON array of 1–32 field metadata objects: name, optional label, type (text, secret, textarea), required, optional placeholder/help. Never include actual values or defaults."`
	OutputFormat string `wick:"desc=Structured output: env, txt or json. Default env for template, json for form."`
}
type statusInput struct {
	ID string `wick:"required;desc=Receipt ID from create."`
}

type receiveInput struct {
	ID          string `wick:"required;desc=Receipt ID of the incoming transfer."`
	WaitSeconds int    `wick:"desc=Wait for an upload for 0–45 seconds. Default 0 checks immediately."`
}

// Module exposes only metadata operations. Payloads never pass through
// Wick's connector run history or model tool results.
func Module() connector.Module {
	return connector.Module{
		Meta: connector.Meta{Key: key, Name: "Secure Exchange", Icon: "🔐", Fixed: true,
			Description: "Transfer files and secrets between a browser and terminal, or share a protected link.",
			DefaultTags: []entity.DefaultTag{tags.Connector, tags.Platform}},
		HTTPRoutes: map[string]string{
			"GET /": "session", "POST /browser": "session",
			"GET /open": "public", "POST /public": "public",
			"GET /static/app.js": "session", "GET /static/app.css": "session",
			"GET /open/static/app.js": "public", "GET /open/static/app.css": "public",
		},
		HTTP:    http.HandlerFunc(mounted),
		Configs: entity.StructToConfigs(Config{}),
		Operations: []connector.Category{
			connector.Cat("Exchange", "Private files and text",
				connector.Op("create", "Create exchange", "Return a browser link and a one-transfer terminal key with exact POST URL, required header names, raw-body rules and CLI example. For to_browser use X-Connector-Exchange-ID, -Action, -Key, -Name on the Wick mount; never JSON/form data or secret values in MCP. For to_shell optionally request blank template/form fields.",
					createInput{}, createOp, wickdocs.Docs{}),
				connector.Op("status", "Check exchange", "Check a receipt belonging to the current account without reading its payload.",
					statusInput{}, statusOp, wickdocs.Docs{}),
				connector.Op("grant_receive", "Authorize terminal receive", "Return a temporary read key and exact POST/CLI instructions for an incoming exchange owned by the current account. Do not fetch or print its payload in MCP.",
					statusInput{}, grantReceiveOp, wickdocs.Docs{}),
				connector.Op("receive_file", "Save incoming transfer to a private file", "Save an incoming transfer owned by the current account. Returns only the local file path, original filename, and byte count. Needs no transfer key.",
					receiveInput{}, receiveFileOp, wickdocs.Docs{})),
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

func receiveFileOp(c *connector.Ctx) (any, error) {
	owner := c.CallerUserID()
	if owner == "" || owner == "wick-agent-internal" {
		return nil, errors.New("a signed-in Wick account is required")
	}
	s, err := local()
	if err != nil {
		return nil, errors.New("cannot open Secure Exchange storage")
	}
	seconds := c.InputInt("wait_seconds")
	if seconds < 0 || seconds > 45 {
		return nil, errors.New("wait_seconds must be between 0 and 45")
	}
	id := c.Input("id")
	ready, err := s.waitReady(c.Context(), owner, id, time.Duration(seconds)*time.Second)
	if err != nil {
		return nil, err
	}
	if !ready {
		return map[string]any{"id": id, "ready": false, "wake_on": key + ":" + readyTopic(id)}, nil
	}
	return s.receiveFile(c.Context(), owner, id, wickplugin.DataDir(key))
}

func createOp(c *connector.Ctx) (any, error) {
	return execute(c, map[string]any{
		"action": "create", "direction": c.Input("direction"), "ttl": c.Input("ttl"),
		"repeat": c.InputBool("repeat"), "password_mode": c.Input("password_mode"),
		"mode": c.Input("mode"), "template": c.Input("template"), "fields_json": c.Input("fields_json"),
		"output_format": c.Input("output_format"),
	})
}

func statusOp(c *connector.Ctx) (any, error) {
	return execute(c, map[string]any{"action": "status", "id": c.Input("id")})
}

func grantReceiveOp(c *connector.Ctx) (any, error) {
	return execute(c, map[string]any{"action": "grant_receive", "id": c.Input("id")})
}
