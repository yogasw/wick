package plugin

import (
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

func printMCPPrompt(w io.Writer) {
	fmt.Fprint(w, "\n[y/n] Decide  [l] Pending  [a] Clients  [config] Settings  [logs] Traffic  [h] Help\nMCP > ")
}

func printMCPMenu(w io.Writer) {
	fmt.Fprintln(w, `MCP terminal menu
  y / n              Approve or deny the only pending request
  l / pending        List pending requests and their codes
  allow / deny CODE Select a request by its code
  later              Leave requests pending
  a / clients        List approved clients
  revoke [CLIENT_ID] Revoke one client or all clients
  config             Show active endpoint and saved settings
  set KEY VALUE      Save port, base-url, path, or auth
  logs [live|off]   Show recent traffic, start live view, or pause it
  h / help           Show this menu`)
}

func runMCPMenu(w io.Writer, endpoint *mcpEndpoint, path string, fields []string) error {
	if len(fields) == 0 {
		return nil
	}
	switch strings.ToLower(fields[0]) {
	case "h", "help", "?":
		printMCPMenu(w)
		return nil
	case "config":
		cfg, err := readStandaloneProfile(path)
		if err != nil {
			return err
		}
		base := cfg.BaseURL
		if base == "" {
			base = cfg.PublicURL
		}
		route := cfg.Path
		if route == "" {
			route = "/mcp"
		}
		auth := cfg.Auth
		if auth == "" {
			auth = "auto"
		}
		fmt.Fprintf(w, "Config file: %s\nActive local URL: http://localhost:%d%s\nSaved port: %d\nSaved base URL: %s\nSaved path: %s\nSaved auth: %s\n", path, endpoint.port, endpoint.route, cfg.Port, base, route, auth)
		return nil
	case "set":
		if len(fields) != 3 {
			return errors.New("use set port|base-url|path|auth VALUE")
		}
		return setMCPProfile(path, fields[1], fields[2])
	case "a":
		fields = []string{"clients"}
	}
	if endpoint.oauth == nil {
		return errors.New("OAuth is inactive; type h for MCP menu")
	}
	return endpoint.oauth.command(fields)
}

func setMCPProfile(path, key, value string) error {
	cfg, err := readStandaloneProfile(path)
	if err != nil {
		return err
	}
	switch key {
	case "port":
		port, err := strconv.Atoi(value)
		if err != nil || port < 1 || port > 65535 {
			return errors.New("port must be between 1 and 65535")
		}
		cfg.Port = port
	case "base-url":
		base, err := parseOAuthHTTPS(value)
		if err != nil || (base.Path != "" && base.Path != "/") || base.RawQuery != "" || base.RawPath != "" {
			return errors.New("use an HTTPS base URL without a path")
		}
		cfg.BaseURL, cfg.PublicURL = value, ""
	case "path":
		if !validMCPPath(value) {
			return errors.New("invalid MCP endpoint path")
		}
		cfg.Path = value
	case "auth":
		if value != "auto" && value != "header" && value != "oauth" {
			return errors.New("auth must be auto, header, or oauth")
		}
		if value == "oauth" && cfg.BaseURL == "" && cfg.PublicURL == "" {
			return errors.New("set a base-url before enabling OAuth")
		}
		cfg.Auth = value
	default:
		return errors.New("use set port|base-url|path|auth VALUE")
	}
	return writeMCPProfileFile(path, cfg)
}
